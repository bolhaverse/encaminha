package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backends/memory"
)

// fakeMastodon is the instance: OAuth with PKCE, verify_credentials, revoke
// and the admin accounts API. Whoever "signs in" is loginAs.
type fakeMastodon struct {
	mu         sync.Mutex
	loginAs    string
	accounts   map[string]map[string]any
	codes      map[string][2]string // code -> challenge, account id
	tokens     map[string]string
	revoked    []string
	adminCalls int
	adminFail  int // status to answer the admin API with, when set
}

const (
	mastoClientID = "masto-id"
	mastoSecret   = "masto-secret"
	adminToken    = "admin-token"
)

// eligible is an account that meets every default criterion.
func eligible(id, username string) map[string]any {
	return map[string]any{
		"id": id, "username": username, "domain": nil, "email": username + "@mail.example",
		"created_at": time.Now().Add(-400 * day).UTC().Format(time.RFC3339),
		"confirmed":  true, "approved": true, "disabled": false, "suspended": false, "silenced": false,
		"account": map[string]any{
			"id": id, "username": username, "display_name": strings.ToUpper(username),
			"url": "https://example.social/@" + username, "avatar": "https://files.example.social/accounts/avatars/1/original/x.png",
			"note": "<p>Hello, I like <a href=\"#\">#cats</a>.</p>", "followers_count": 50, "statuses_count": 300,
			"fields": []any{map[string]any{"name": "Site", "value": "<a href=\"https://x.example\">x.example</a>"}},
		},
	}
}

func newFakeMastodon() *fakeMastodon {
	return &fakeMastodon{accounts: map[string]map[string]any{}, codes: map[string][2]string{}, tokens: map[string]string{}}
}

func (f *fakeMastodon) set(id string, mutate func(a map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mutate(f.accounts[id])
}

func (f *fakeMastodon) profile(id string, mutate func(p map[string]any)) {
	f.set(id, func(a map[string]any) { mutate(a["account"].(map[string]any)) })
}

func (f *fakeMastodon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/oauth/token":
		r.ParseForm()
		c, ok := f.codes[r.PostForm.Get("code")]
		if !ok || r.PostForm.Get("client_secret") != mastoSecret || s256(r.PostForm.Get("code_verifier")) != c[0] {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		delete(f.codes, r.PostForm.Get("code"))
		tok := randomToken()
		f.tokens[tok] = c[1]
		json.NewEncoder(w).Encode(map[string]any{"access_token": tok})
	case r.URL.Path == "/api/v1/accounts/verify_credentials":
		id, ok := f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			http.Error(w, `{"error":"bad token"}`, http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": id})
	case r.URL.Path == "/oauth/revoke":
		r.ParseForm()
		f.revoked = append(f.revoked, r.PostForm.Get("token"))
		delete(f.tokens, r.PostForm.Get("token"))
		w.Write([]byte("{}"))
	case strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/"):
		f.adminCalls++
		if r.Header.Get("Authorization") != "Bearer "+adminToken {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		if f.adminFail != 0 {
			http.Error(w, "<html>oops</html>", f.adminFail)
			return
		}
		a, ok := f.accounts[strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/")]
		if !ok {
			http.Error(w, `{"error":"Record not found"}`, http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(a)
	default:
		http.NotFound(w, r)
	}
}

// authorize is what the instance does when the person allows access: a code
// bound to the PKCE challenge, sent to the redirect URI with the state.
func (f *fakeMastodon) authorize(t *testing.T, authURL string) (code, state string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("scope") != "profile" || q.Get("client_id") != mastoClientID || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("authorize URL: %s", authURL)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	code = randomToken()
	f.codes[code] = [2]string{q.Get("code_challenge"), f.loginAs}
	return code, q.Get("state")
}

type harness struct {
	t     *testing.T
	masto *fakeMastodon
	mem   *memory.Memory
	svc   *service
	app   *httptest.Server
	cfg   config
	now   time.Time
}

func testDB(t *testing.T) *store {
	t.Helper()
	host := os.Getenv("ENCAMINHA_TEST_DB_HOST")
	if host == "" {
		t.Skip("ENCAMINHA_TEST_DB_HOST not set (a PostgreSQL with schema.sql applied, user/password encaminha)")
	}
	name := envOr("ENCAMINHA_TEST_DB_NAME", "encaminha_test")
	mustBeTestDB(t, name)
	c := config{dbHost: host, dbPort: envOr("ENCAMINHA_TEST_DB_PORT", "5432"), dbUser: "encaminha", dbPassword: "encaminha", dbName: name, dbSSLMode: "disable"}
	db, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(context.Background(), `DELETE FROM forwards`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(context.Background(), `UPDATE jobs SET locked_until = 'epoch'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.pool.Close)
	return db
}

// mustBeTestDB: the tests empty the forwards table, so they refuse a database
// whose name doesn't end in _test (a real install's, reached by mistake).
func mustBeTestDB(t *testing.T, name string) {
	t.Helper()
	if !strings.HasSuffix(name, "_test") {
		t.Fatalf("refusing database %q: the tests delete every forward; use a database whose name ends in _test", name)
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func testConfig(instance string) config {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return config{
		baseURL: "https://encaminha.example.social", instance: instance, instanceHost: "example.social", domain: "example.social",
		lang: "en", location: time.UTC, mastodonClientID: mastoClientID, mastodonClientSecret: mastoSecret, adminToken: adminToken,
		sessionKey: key, backend: "memory", reserved: map[string]bool{"admin": true, "postmaster": true},
		blockedTargets: []string{"blocked.example"},
		criteria:       criteria{MinAgeDays: 90, Avatar: true, Bio: true, MinFields: 1, MinFollowers: 10, MinPosts: 37},
		renameGrace:    30 * day,
	}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db := testDB(t)
	masto := newFakeMastodon()
	ms := httptest.NewServer(masto)
	t.Cleanup(ms.Close)
	cfg := testConfig(ms.URL)
	mem := memory.New(cfg.domain)
	api := &mastodon{base: ms.URL, clientID: mastoClientID, clientSecret: mastoSecret, redirect: cfg.baseURL + "/callback",
		adminToken: adminToken, client: ms.Client()}
	svc := newService(cfg, api, mem, db)
	svc.pause = 0
	tmpl, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, masto: masto, mem: mem, svc: svc, cfg: cfg, now: time.Now()}
	srv := newServer(cfg, tmpl, svc)
	h.app = httptest.NewTLSServer(srv.routes())
	t.Cleanup(h.app.Close)
	return h
}

// browser is a cookie jar that doesn't follow redirects.
func (h *harness) browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	// Server.Client returns the same client every time: copy it, or every
	// "browser" would share the last jar.
	c := *h.app.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func (h *harness) add(id, username string) {
	h.masto.mu.Lock()
	defer h.masto.mu.Unlock()
	h.masto.accounts[id] = eligible(id, username)
}

// login signs the browser in as account id.
func (h *harness) login(b *http.Client, id string) {
	h.t.Helper()
	h.masto.mu.Lock()
	h.masto.loginAs = id
	h.masto.mu.Unlock()
	resp, err := b.Get(h.app.URL + "/login")
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		h.t.Fatalf("/login = %d", resp.StatusCode)
	}
	code, state := h.masto.authorize(h.t, resp.Header.Get("Location"))
	resp, err = b.Get(h.app.URL + "/callback?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(state))
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		h.t.Fatalf("/callback = %d", resp.StatusCode)
	}
}

func (h *harness) page(b *http.Client, path string) (int, string) {
	h.t.Helper()
	resp, err := b.Get(h.app.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

var hiddenRe = regexp.MustCompile(`name="(csrf|tag)" value="([^"]*)"`)

// fields reads the hidden form fields of the account page.
func (h *harness) fields(b *http.Client) url.Values {
	h.t.Helper()
	_, body := h.page(b, "/")
	v := url.Values{}
	for _, m := range hiddenRe.FindAllStringSubmatch(body, -1) {
		v.Set(m[1], unescapeHTML(m[2]))
	}
	return v
}

func unescapeHTML(s string) string {
	return strings.NewReplacer("&#43;", "+", "&#61;", "=", "&amp;", "&").Replace(s)
}

// post sends a form like the browser would and returns the redirect target.
func (h *harness) post(b *http.Client, path string, form url.Values) (int, string) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.app.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := b.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

func (h *harness) rows(accountID string) []fwdRow {
	h.t.Helper()
	rows, err := h.svc.db.forAccount(context.Background(), accountID)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *harness) events(accountID string) []string {
	h.t.Helper()
	rows, err := h.svc.db.pool.Query(context.Background(), `SELECT event || ':' || detail FROM audit_log WHERE account_id = $1 ORDER BY id`, accountID)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		var e string
		rows.Scan(&e)
		out = append(out, e)
	}
	return out
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
