package posteio

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend/backendtest"
)

// fakePoste mimics the parts of the Poste.io admin API the backend uses, as
// observed on a real server: a missing box is an HTML 404, POST answers 201,
// and a box that exists is refused.
type fakePoste struct {
	mu    sync.Mutex
	boxes map[string]map[string]any
	calls []string
}

func newFake(t *testing.T) (*fakePoste, *httptest.Server) {
	f := &fakePoste{boxes: map[string]map[string]any{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePoste) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.EscapedPath())
	if u, p, ok := r.BasicAuth(); !ok || u != "admin@example.social" || p != "secret" {
		http.Error(w, "denied", http.StatusForbidden)
		return
	}
	notFound := func() {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("<!DOCTYPE html><title>An Error Occurred: Not Found</title>"))
	}
	const prefix = "/admin/api/v1/boxes"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == prefix:
		// Search by substring, paged, sorted by address.
		q := r.URL.Query()
		paging, _ := strconv.Atoi(q.Get("paging"))
		page, _ := strconv.Atoi(q.Get("page"))
		if paging <= 0 || page <= 0 {
			http.Error(w, "bad paging", http.StatusBadRequest)
			return
		}
		var keys []string
		for k := range f.boxes {
			if strings.Contains(k, q.Get("query")) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		last := max(1, (len(keys)+paging-1)/paging)
		var res []map[string]any
		for i := (page - 1) * paging; i < len(keys) && i < page*paging; i++ {
			res = append(res, f.boxes[keys[i]])
		}
		json.NewEncoder(w).Encode(map[string]any{"page": page, "paging": paging, "last_page": last, "results_count": len(keys), "results": res})
	case r.Method == http.MethodPost && r.URL.Path == prefix:
		var in struct {
			Email       string   `json:"email"`
			Name        string   `json:"name"`
			Password    string   `json:"passwordPlaintext"`
			RedirectTo  []string `json:"redirectTo"`
			ReferenceID string   `json:"referenceId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if _, ok := f.boxes[strings.ToLower(in.Email)]; ok {
			http.Error(w, `{"errors":{"email":"already exists"}}`, http.StatusBadRequest)
			return
		}
		f.boxes[strings.ToLower(in.Email)] = map[string]any{
			"address": in.Email, "name": in.Name, "redirect_only": in.Password == "" && len(in.RedirectTo) > 0,
			"redirect_to": in.RedirectTo, "reference_id": in.ReferenceID,
		}
		w.WriteHeader(http.StatusCreated)
	case strings.HasPrefix(r.URL.Path, prefix+"/"):
		addr, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), prefix+"/"))
		b, ok := f.boxes[strings.ToLower(addr)]
		if !ok {
			notFound()
			return
		}
		switch r.Method {
		case http.MethodGet:
			json.NewEncoder(w).Encode(b)
		case http.MethodDelete:
			delete(f.boxes, strings.ToLower(addr))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	default:
		notFound()
	}
}

func (f *fakePoste) put(address string, b map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b["address"] = address
	f.boxes[address] = b
}

func TestContract(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Setup {
		f, srv := newFake(t)
		p := New(srv.URL, "admin@example.social", "secret", "example.social", srv.Client())
		return backendtest.Setup{
			Backend: p, Domain: "example.social",
			Mailbox: func(_ *testing.T, a string) {
				f.put(a, map[string]any{"redirect_only": false, "redirect_to": []string{}})
			},
			Alias: func(_ *testing.T, a, target, ref string) {
				b := map[string]any{"redirect_only": true, "redirect_to": []string{target}}
				if ref != "" {
					b["reference_id"] = ref
				}
				f.put(a, b)
			},
		}
	})
}

func TestList(t *testing.T) {
	f, srv := newFake(t)
	p := New(srv.URL, "admin@example.social", "secret", "example.social", srv.Client())
	ctx := context.Background()
	for i := range 450 { // three pages of 200
		p.Create(ctx, backend.Forward{Address: fmt.Sprintf("u%03d@example.social", i), Target: "x@mail.example", Ref: "encaminha:1"})
	}
	f.put("box@example.social", map[string]any{"redirect_only": false, "redirect_to": []string{}})
	f.put("team@example.social", map[string]any{"redirect_only": true, "redirect_to": []string{"a@x.example", "b@x.example"}})
	f.put("x@other-example.social", map[string]any{"redirect_only": true, "redirect_to": []string{"a@x.example"}})
	list, err := p.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 450 {
		t.Fatalf("List = %d forwards, want 450", len(list))
	}
	for _, fw := range list {
		if !fw.ForwardOnly || fw.Ref != "encaminha:1" || !strings.HasSuffix(fw.Address, "@example.social") {
			t.Fatalf("bad entry %+v", fw)
		}
	}
}

func TestMultiTargetRedirectIsNotOurs(t *testing.T) {
	f, srv := newFake(t)
	p := New(srv.URL, "admin@example.social", "secret", "example.social", srv.Client())
	f.put("team@example.social", map[string]any{"redirect_only": true, "redirect_to": []string{"a@x.example", "b@x.example"}, "reference_id": "encaminha:1"})
	if err := p.Delete(context.Background(), "team@example.social", "encaminha:1"); !errors.Is(err, backend.ErrNotOurs) {
		t.Fatalf("Delete = %v, want ErrNotOurs", err)
	}
}

func TestNoCallOutsideDomain(t *testing.T) {
	f, srv := newFake(t)
	p := New(srv.URL, "admin@example.social", "secret", "example.social", srv.Client())
	ctx := context.Background()
	p.Get(ctx, "x@other.example")
	p.Create(ctx, backend.Forward{Address: "x@other.example", Target: "x@mail.example", Ref: "encaminha:1"})
	p.Delete(ctx, "x@other.example", "encaminha:1")
	p.Get(ctx, "x@example.social/../../domains")
	if len(f.calls) != 0 {
		t.Fatalf("calls reached the server: %v", f.calls)
	}
}

func TestOnlyBoxPaths(t *testing.T) {
	f, srv := newFake(t)
	p := New(srv.URL, "admin@example.social", "secret", "example.social", srv.Client())
	ctx := context.Background()
	p.Create(ctx, backend.Forward{Address: "ana@example.social", Target: "ana@mail.example", Ref: "encaminha:1"})
	p.Get(ctx, "ana@example.social")
	p.Delete(ctx, "ana@example.social", "encaminha:1")
	for _, c := range f.calls {
		method, path, _ := strings.Cut(c, " ")
		ok := (method == "GET" || method == "DELETE") && path == "/admin/api/v1/boxes/ana@example.social" ||
			method == "POST" && path == "/admin/api/v1/boxes"
		if !ok {
			t.Errorf("unexpected call %s", c)
		}
	}
}

func TestWrongPasswordIsAnError(t *testing.T) {
	_, srv := newFake(t)
	p := New(srv.URL, "admin@example.social", "wrong", "example.social", srv.Client())
	_, err := p.Get(context.Background(), "ana@example.social")
	if err == nil || errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Get with a bad password = %v, want an error that isn't ErrNotFound", err)
	}
	// And a failure never looks like "free to create".
	err = p.Create(context.Background(), backend.Forward{Address: "ana@example.social", Target: "ana@mail.example", Ref: "encaminha:1"})
	if err == nil {
		t.Fatal("Create with a bad password succeeded")
	}
}

func TestFactory(t *testing.T) {
	env := map[string]string{"URL": "http://mail.example.social", "USER": "u", "PASSWORD": "p"}
	get := func(k string) string { return env[k] }
	if _, err := backend.New("posteio", backend.Config{Domain: "example.social", Getenv: get}); err == nil {
		t.Fatal("plain http accepted")
	}
	env["URL"] = "https://mail.example.social/admin"
	if _, err := backend.New("posteio", backend.Config{Domain: "example.social", Getenv: get}); err == nil {
		t.Fatal("URL with a path accepted")
	}
	env["URL"] = "https://mail.example.social"
	env["PASSWORD"] = ""
	if _, err := backend.New("posteio", backend.Config{Domain: "example.social", Getenv: get}); err == nil {
		t.Fatal("empty password accepted")
	}
	env["PASSWORD"] = "p"
	if _, err := backend.New("posteio", backend.Config{Domain: "example.social", Getenv: get}); err != nil {
		t.Fatal(err)
	}
}

// TestLive runs the contract's main steps against a real Poste.io, on a
// random address that is removed at the end. Only when asked:
//
//	ENCAMINHA_POSTEIO_LIVE=1 ENCAMINHA_POSTEIO_URL=... ENCAMINHA_POSTEIO_USER=... \
//	ENCAMINHA_POSTEIO_PASSWORD=... ENCAMINHA_DOMAIN=... go test ./backends/posteio -run Live -v
func TestLive(t *testing.T) {
	if os.Getenv("ENCAMINHA_POSTEIO_LIVE") != "1" {
		t.Skip("set ENCAMINHA_POSTEIO_LIVE=1 to run against a real server")
	}
	domain := os.Getenv("ENCAMINHA_DOMAIN")
	p := New(os.Getenv("ENCAMINHA_POSTEIO_URL"), os.Getenv("ENCAMINHA_POSTEIO_USER"), os.Getenv("ENCAMINHA_POSTEIO_PASSWORD"),
		domain, &http.Client{Timeout: 20 * time.Second})
	ctx := context.Background()
	rnd := make([]byte, 4)
	rand.Read(rnd)
	addr := "encaminha-livetest-" + hex.EncodeToString(rnd) + "@" + domain
	ref := "encaminha:livetest"
	t.Cleanup(func() { p.Delete(context.Background(), addr, ref) })

	if _, err := p.Get(ctx, addr); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Get before = %v", err)
	}
	if err := p.Create(ctx, backend.Forward{Address: addr, Target: "encaminha-livetest@example.com", Ref: ref, Name: "encaminha live test"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	f, err := p.Get(ctx, addr)
	if err != nil || !f.ForwardOnly || f.Ref != ref || f.Target != "encaminha-livetest@example.com" {
		t.Fatalf("Get after = %+v %v", f, err)
	}
	list, err := p.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, fw := range list {
		found = found || (fw.Address == addr && fw.Ref == ref)
	}
	if !found {
		t.Fatalf("List (%d forwards) lacks %s", len(list), addr)
	}
	if err := p.Create(ctx, backend.Forward{Address: addr, Target: "other@example.com", Ref: "encaminha:other"}); !errors.Is(err, backend.ErrExists) {
		t.Fatalf("second Create = %v", err)
	}
	if err := p.Delete(ctx, addr, "encaminha:other"); !errors.Is(err, backend.ErrNotOurs) {
		t.Fatalf("Delete other ref = %v", err)
	}
	if err := p.Delete(ctx, addr, ref); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := p.Get(ctx, addr); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("Get after delete = %v", err)
	}
}
