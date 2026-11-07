package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

var idSeq atomic.Int64

// newAccount adds an eligible account with a fresh id (the audit log is
// append-only, so tests don't reuse ids).
func (h *harness) newAccount(username string) string {
	id := fmt.Sprintf("%d%04d", time.Now().UnixNano(), idSeq.Add(1))
	h.add(id, username)
	return id
}

func TestHomeListsTheCriteria(t *testing.T) {
	h := newHarness(t)
	code, body := h.page(h.browser(), "/?lang=en")
	if code != 200 {
		t.Fatalf("home = %d", code)
	}
	for _, want := range []string{"Account older than 90 days", "A profile picture that isn&#39;t the default", "A bio",
		"At least 1 profile metadata field", "At least 10 followers", "At least 37 posts", "Sign in with example.social", "@example.social"} {
		if !strings.Contains(body, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
	_, body = h.page(h.browser(), "/?lang=pt")
	for _, want := range []string{"Conta com mais de 90 dias", "Pelo menos 37 posts", "Pelo menos 10 seguidores", "Entrar com example.social"} {
		if !strings.Contains(body, want) {
			t.Errorf("Portuguese home page lacks %q", want)
		}
	}
}

func TestTurnOnAndOff(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("Ana_Silva")
	b := h.browser()
	h.login(b, id)

	if len(h.masto.revoked) != 1 {
		t.Fatalf("the person's token wasn't revoked: %v", h.masto.revoked)
	}
	_, body := h.page(b, "/?lang=en")
	if !strings.Contains(body, "Mail sent to ana_silva@example.social will go to Ana_Silva@mail.example.") || !strings.Contains(body, "Is this the right e-mail?") {
		t.Fatalf("confirmation page:\n%s", body)
	}
	code, loc := h.post(b, "/on", h.fields(b))
	if code != http.StatusSeeOther || loc != "/?msg=on" {
		t.Fatalf("POST /on = %d %s", code, loc)
	}
	f, err := h.mem.Get(context.Background(), "ana_silva@example.social")
	if err != nil || f.Target != "Ana_Silva@mail.example" || f.Ref != "encaminha:"+id || !f.ForwardOnly {
		t.Fatalf("forward = %+v %v", f, err)
	}
	if rows := h.rows(id); len(rows) != 1 || rows[0].Status != "active" {
		t.Fatalf("rows = %+v", rows)
	}
	_, body = h.page(b, "/?lang=en&msg=on")
	if !strings.Contains(body, "Your forward is on") || !strings.Contains(body, "Done: the forward is on.") {
		t.Fatalf("active page:\n%s", body)
	}
	// Turning it on twice is harmless.
	if code, loc := h.post(b, "/on", h.fields(b)); loc != "/?msg=on" {
		t.Fatalf("second POST /on = %d %s", code, loc)
	}

	code, loc = h.post(b, "/off", h.fields(b))
	if code != http.StatusSeeOther || loc != "/?msg=off" {
		t.Fatalf("POST /off = %d %s", code, loc)
	}
	if h.mem.Len() != 0 || len(h.rows(id)) != 0 {
		t.Fatalf("still there after off: %d boxes, %d rows", h.mem.Len(), len(h.rows(id)))
	}
	ev := h.events(id)
	if len(ev) != 2 || ev[0] != "on:" || ev[1] != "off:" {
		t.Fatalf("audit = %v", ev)
	}
}

func TestCriteriaNotMet(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("bia")
	h.masto.set(id, func(a map[string]any) { a["created_at"] = time.Now().Add(-10 * day).UTC().Format(time.RFC3339) })
	h.masto.profile(id, func(p map[string]any) {
		p["avatar"] = "https://example.social/avatars/original/missing.png"
		p["note"] = "<p></p>"
		p["fields"] = []any{map[string]any{"name": "Site", "value": " "}}
		p["followers_count"] = 9
		p["statuses_count"] = 1
	})
	b := h.browser()
	h.login(b, id)
	_, body := h.page(b, "/?lang=en")
	for _, want := range []string{"the account turns 90 days old on", "change the default picture", "write something about you",
		"1 to go", "36 to go", "It can&#39;t be turned on yet"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `action="/on"`) {
		t.Fatal("the confirmation form is shown to an account that doesn't meet the criteria")
	}
	// Forcing the form anyway.
	form := h.fields(b)
	form.Set("tag", h.svc.seal.emailTag(id, "bia@mail.example"))
	if _, loc := h.post(b, "/on", form); loc != "/?msg=criteria" {
		t.Fatalf("POST /on = %s, want criteria", loc)
	}
	if h.mem.Len() != 0 {
		t.Fatal("forward created")
	}
}

func TestAddressThatExistsIsNeverTouched(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("caio")
	h.mem.Mailbox("caio@example.social")
	b := h.browser()
	h.login(b, id)
	_, body := h.page(b, "/?lang=en")
	if !strings.Contains(body, "The address caio@example.social already exists on the mail server") || strings.Contains(body, `action="/on"`) {
		t.Fatalf("page:\n%s", body)
	}
	form := h.fields(b)
	form.Set("tag", h.svc.seal.emailTag(id, "caio@mail.example"))
	if _, loc := h.post(b, "/on", form); loc != "/?msg=taken" {
		t.Fatalf("POST /on = %s, want taken", loc)
	}
	f, err := h.mem.Get(context.Background(), "caio@example.social")
	if err != nil || f.ForwardOnly {
		t.Fatalf("mailbox changed: %+v %v", f, err)
	}
	if len(h.rows(id)) != 0 {
		t.Fatal("row left behind")
	}
	// Someone else's forward too.
	id2 := h.newAccount("duda")
	h.mem.Alias("duda@example.social", "other@mail.example", "")
	b2 := h.browser()
	h.login(b2, id2)
	form = h.fields(b2)
	form.Set("tag", h.svc.seal.emailTag(id2, "duda@mail.example"))
	if _, loc := h.post(b2, "/on", form); loc != "/?msg=taken" {
		t.Fatalf("POST /on over an alias = %s", loc)
	}
	if f, _ := h.mem.Get(context.Background(), "duda@example.social"); f.Target != "other@mail.example" {
		t.Fatalf("alias changed: %+v", f)
	}
}

func TestReservedAndBadTargets(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("admin")
	b := h.browser()
	h.login(b, id)
	if _, body := h.page(b, "/?lang=en"); !strings.Contains(body, "The address admin@example.social is reserved") {
		t.Fatalf("reserved address offered:\n%s", body)
	}
	form := h.fields(b)
	form.Set("tag", h.svc.seal.emailTag(id, "admin@mail.example"))
	if _, loc := h.post(b, "/on", form); loc != "/?msg=reserved" {
		t.Fatalf("POST /on = %s", loc)
	}
	for _, email := range []string{"loop@example.social", "x@blocked.example", "LOOP@EXAMPLE.SOCIAL"} {
		id := h.newAccount("eva")
		h.masto.set(id, func(a map[string]any) { a["email"] = email })
		b := h.browser()
		h.login(b, id)
		if _, body := h.page(b, "/?lang=en"); !strings.Contains(body, "can&#39;t receive the forward") {
			t.Fatalf("%s accepted as a target:\n%s", email, body)
		}
		form := h.fields(b)
		form.Set("tag", h.svc.seal.emailTag(id, email))
		if _, loc := h.post(b, "/on", form); loc != "/?msg=bad_target" {
			t.Fatalf("POST /on with %s = %s", email, loc)
		}
	}
	if h.mem.Len() != 0 {
		t.Fatal("forward created")
	}
}

func TestEmailChangedBeforeConfirming(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("fe")
	b := h.browser()
	h.login(b, id)
	form := h.fields(b) // shows fe@mail.example
	h.masto.set(id, func(a map[string]any) { a["email"] = "new@mail.example" })
	if _, loc := h.post(b, "/on", form); loc != "/?msg=email_changed" {
		t.Fatalf("POST /on = %s, want email_changed", loc)
	}
	if h.mem.Len() != 0 {
		t.Fatal("forward created to an e-mail the person didn't see")
	}
}

func TestBlockedAccounts(t *testing.T) {
	h := newHarness(t)
	for _, flag := range []string{"silenced", "suspended", "disabled"} {
		id := h.newAccount("gil")
		h.masto.set(id, func(a map[string]any) { a[flag] = true })
		b := h.browser()
		h.login(b, id)
		_, body := h.page(b, "/?lang=en")
		if strings.Contains(body, `action="/on"`) {
			t.Fatalf("%s: confirmation shown", flag)
		}
		form := h.fields(b)
		form.Set("tag", h.svc.seal.emailTag(id, "gil@mail.example"))
		if _, loc := h.post(b, "/on", form); loc != "/?msg=blocked" {
			t.Fatalf("%s: POST /on = %s", flag, loc)
		}
	}
	if h.mem.Len() != 0 {
		t.Fatal("forward created")
	}
}

func TestFormsNeedSessionAndCSRF(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("hugo")
	b := h.browser()
	h.login(b, id)
	good := h.fields(b)

	bad := url.Values{"csrf": {"wrong"}, "tag": {good.Get("tag")}}
	if _, loc := h.post(b, "/on", bad); loc != "/?msg=expired" {
		t.Fatalf("wrong CSRF = %s", loc)
	}
	// Another browser without a session.
	if _, loc := h.post(h.browser(), "/on", good); loc != "/?msg=expired" {
		t.Fatalf("no session = %s", loc)
	}
	// Cross-site.
	for _, hdr := range [][2]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example"}} {
		req, _ := http.NewRequest(http.MethodPost, h.app.URL+"/on", strings.NewReader(good.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(hdr[0], hdr[1])
		resp, err := b.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: %s = %d", hdr[0], hdr[1], resp.StatusCode)
		}
	}
	// GET doesn't change anything.
	if code, _ := h.page(b, "/on"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /on = %d", code)
	}
	if h.mem.Len() != 0 {
		t.Fatal("forward created")
	}
	// Logout ends the session.
	if _, loc := h.post(b, "/logout", good); loc != "/?msg=logged_out" {
		t.Fatalf("logout = %s", loc)
	}
	if _, loc := h.post(b, "/on", good); loc != "/?msg=expired" {
		t.Fatalf("after logout = %s", loc)
	}
}

func TestCallbackChecks(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("iris")
	h.masto.loginAs = id
	b := h.browser()
	resp, _ := b.Get(h.app.URL + "/login")
	resp.Body.Close()
	code, _ := h.masto.authorize(t, resp.Header.Get("Location"))
	// Wrong state.
	if c, _ := h.page(b, "/callback?code="+url.QueryEscape(code)+"&state=forged"); c != http.StatusBadRequest {
		t.Fatalf("forged state = %d", c)
	}
	// The state cookie was consumed: the real state no longer works either.
	if c, _ := h.page(b, "/callback?code="+url.QueryEscape(code)+"&state=x"); c != http.StatusBadRequest {
		t.Fatalf("replay = %d", c)
	}
	// A callback in a browser that never started the sign-in.
	if c, _ := h.page(h.browser(), "/callback?code=x&state=y"); c != http.StatusBadRequest {
		t.Fatalf("no state cookie = %d", c)
	}
	// Denied on the instance.
	resp, _ = b.Get(h.app.URL + "/login")
	resp.Body.Close()
	_, state := h.masto.authorize(t, resp.Header.Get("Location"))
	if c, body := h.page(b, "/callback?error=access_denied&state="+url.QueryEscape(state)); c != http.StatusForbidden || !strings.Contains(body, "didn&#39;t allow") {
		t.Fatalf("denied = %d", c)
	}
}

func TestConcurrentActivation(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("joao")
	b := h.browser()
	h.login(b, id)
	form := h.fields(b)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.post(b, "/on", form)
		}()
	}
	wg.Wait()
	if h.mem.Len() != 1 || len(h.rows(id)) != 1 {
		t.Fatalf("%d boxes, %d rows", h.mem.Len(), len(h.rows(id)))
	}
}

func TestBackendFailureLeavesNoClaim(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("kim")
	b := h.browser()
	h.login(b, id)
	form := h.fields(b)
	h.mem.Fail = errors.New("mail server down")
	if _, loc := h.post(b, "/on", form); loc != "/?msg=unavailable" {
		t.Fatalf("POST /on = %s", loc)
	}
	h.mem.Fail = nil
	if len(h.rows(id)) != 0 {
		t.Fatal("the address stayed claimed after the mail server failed")
	}
	if _, loc := h.post(b, "/on", form); loc != "/?msg=on" {
		t.Fatalf("retry = %s", loc)
	}
}

func TestInstanceDownShowsError(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("lia")
	b := h.browser()
	h.login(b, id)
	h.masto.adminFail = http.StatusBadGateway
	if c, body := h.page(b, "/?lang=en"); c != http.StatusBadGateway || !strings.Contains(body, "didn&#39;t answer") {
		t.Fatalf("page = %d", c)
	}
}

func TestActionLimit(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("mia")
	b := h.browser()
	h.login(b, id)
	form := h.fields(b)
	var last string
	for i := 0; i < actionLimit+1; i++ {
		path := "/on"
		if i%2 == 1 {
			path = "/off"
		}
		_, last = h.post(b, path, form)
	}
	if last != "/?msg=unavailable" {
		t.Fatalf("after %d actions = %s", actionLimit+1, last)
	}
}

// activate turns the forward on for account id through the service.
func (h *harness) activate(id string) {
	h.t.Helper()
	h.masto.mu.Lock()
	email := h.masto.accounts[id]["email"].(string)
	h.masto.mu.Unlock()
	if err := h.svc.activate(context.Background(), id, h.svc.seal.emailTag(id, email)); err != nil {
		h.t.Fatalf("activate %s: %v", id, err)
	}
}

func TestAdoptsItsOwnForward(t *testing.T) {
	// The database was lost but the mail server still has the forward.
	h := newHarness(t)
	id := h.newAccount("nina")
	h.mem.Alias("nina@example.social", "nina@mail.example", "encaminha:"+id)
	h.activate(id)
	if rows := h.rows(id); len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if ev := h.events(id); len(ev) != 1 || ev[0] != "on:adopted" {
		t.Fatalf("audit = %v", ev)
	}
}

func TestStatusIgnoresAnotherAccountsAddress(t *testing.T) {
	// A legacy address of another account is not free.
	h := newHarness(t)
	old := h.newAccount("otto")
	h.activate(old)
	h.masto.set(old, func(a map[string]any) { a["username"] = "otto2" })
	if _, err := h.svc.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The address otto@ is still delivering for the old owner. Remove the
	// box so only the database says it is taken.
	h.mem.Remove("otto@example.social")
	h.mem.Alias("otto@example.social", "otto@mail.example", "encaminha:"+old)
	id := h.newAccount("otto")
	err := h.svc.activate(context.Background(), id, h.svc.seal.emailTag(id, "otto@mail.example"))
	var ue userError
	if !errors.As(err, &ue) || ue.Key != "taken" {
		t.Fatalf("activate = %v, want taken", err)
	}
	if f, _ := h.mem.Get(context.Background(), "otto@example.social"); f.Ref != "encaminha:"+old {
		t.Fatalf("legacy address changed hands: %+v", f)
	}
}

var _ = backend.ErrNotFound
