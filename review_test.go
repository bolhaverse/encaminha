package main

// Tests for the findings of the pre-release security review (2026-11-07).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
	"gitlab.gutocarvalho.net/open/bolha/encaminha/backends/memory"
)

// consistent checks that every forward on the mail server marked as the
// account's has a row here, and the other way round.
func (h *harness) consistent(id string) {
	h.t.Helper()
	rows := h.rows(id)
	list, _ := h.mem.List(context.Background())
	var boxes []string
	for _, f := range list {
		if f.Ref == ref(id) {
			boxes = append(boxes, f.Address)
		}
	}
	if len(rows) != len(boxes) {
		h.t.Fatalf("account %s: %d rows %+v, %d forwards %v", id, len(rows), rows, len(boxes), boxes)
	}
}

func TestCreateThatTimedOutButWorked(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("ana")
	b := h.browser()
	h.login(b, id)
	h.mem.CreateThenFail = errors.New("timeout")
	if _, loc := h.post(b, "/on", h.fields(b)); loc != "/?msg=on" {
		t.Fatalf("POST /on = %s", loc)
	}
	h.mem.CreateThenFail = nil
	h.consistent(id)
	if _, loc := h.post(b, "/off", h.fields(b)); loc != "/?msg=off" || h.mem.Len() != 0 {
		t.Fatalf("off = %s, %d forwards", loc, h.mem.Len())
	}
	h.consistent(id)
}

// unsure creates the address and then fails, and can't answer Get either.
type unsure struct {
	*memory.Memory
	on, broken bool
}

func (u *unsure) Create(ctx context.Context, f backend.Forward) error {
	err := u.Memory.Create(ctx, f)
	if u.on && err == nil {
		u.broken = true
		return errors.New("connection reset")
	}
	return err
}

func (u *unsure) Get(ctx context.Context, a string) (backend.Forward, error) {
	if u.broken {
		return backend.Forward{}, errors.New("connection reset")
	}
	return u.Memory.Get(ctx, a)
}

func TestUncertainCreateKeepsTheRow(t *testing.T) {
	h := newHarness(t)
	u := &unsure{Memory: h.mem}
	h.svc.be = u
	id := h.newAccount("bia")
	b := h.browser()
	h.login(b, id)
	form := h.fields(b)
	u.on = true
	if _, loc := h.post(b, "/on", form); loc != "/?msg=unavailable" {
		t.Fatalf("POST /on = %s", loc)
	}
	u.on, u.broken = false, false
	// The address exists on the mail server and is still tracked.
	h.consistent(id)
	if len(h.rows(id)) != 1 {
		t.Fatal("row dropped on an uncertain create")
	}
	// And the person can turn it off.
	if _, loc := h.post(b, "/off", h.fields(b)); loc != "/?msg=off" || h.mem.Len() != 0 {
		t.Fatalf("off = %s, %d forwards", loc, h.mem.Len())
	}
}

func TestSweepAdoptsAnUntrackedForward(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("caio")
	h.mem.Alias("caio@example.social", "caio@mail.example", ref(id)) // made by us, row lost
	rep := h.reconcile()
	if rep.Found != 1 {
		t.Fatalf("report: %s", rep)
	}
	rows := h.rows(id)
	if len(rows) != 1 || rows[0].Status != "active" {
		t.Fatalf("rows = %+v", rows)
	}
	// Suspending the account now removes it.
	h.masto.set(id, func(a map[string]any) { a["suspended"] = true })
	h.reconcile()
	if h.mem.Len() != 0 {
		t.Fatal("untracked forward outlived the account")
	}
}

func TestSweepRemovesStrayForwards(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("duda")
	h.activate(id)
	h.mem.Alias("duda.old@example.social", "duda@mail.example", ref(id))
	h.reconcile()
	if _, err := h.mem.Get(context.Background(), "duda.old@example.social"); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("stray forward = %v", err)
	}
	if _, err := h.mem.Get(context.Background(), "duda@example.social"); err != nil {
		t.Fatalf("active forward = %v", err)
	}
	h.consistent(id)
	// A deleted account's untracked forward goes too.
	gone := "999000111"
	h.mem.Alias("ghost@example.social", "ghost@mail.example", ref(gone))
	h.reconcile()
	if _, err := h.mem.Get(context.Background(), "ghost@example.social"); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("forward of a deleted account = %v", err)
	}
}

func TestSweepLeavesOthersAlone(t *testing.T) {
	h := newHarness(t)
	h.mem.Alias("team@example.social", "a@mail.example", "")
	h.mem.Alias("odd@example.social", "a@mail.example", "encaminha:not-an-id")
	h.mem.Alias("other@example.social", "a@mail.example", "someapp:123")
	h.mem.Mailbox("box@example.social")
	if rep := h.reconcile(); rep.Found != 0 {
		t.Fatalf("report: %s", rep)
	}
	if h.mem.Len() != 4 {
		t.Fatalf("%d addresses left of 4", h.mem.Len())
	}
}

func TestStatusHidesAForwardThatIsNoLongerOurs(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("eva")
	h.activate(id)
	h.mem.Remove("eva@example.social")
	h.mem.Alias("eva@example.social", "someone.else@mail.example", "")
	b := h.browser()
	h.login(b, id)
	_, body := h.page(b, "/?lang=en")
	if strings.Contains(body, "someone.else@mail.example") || strings.Contains(body, "Your forward is on") {
		t.Fatalf("page shows a forward that isn't ours:\n%s", body)
	}
}

func TestRenameBackDuringGrace(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("fabio")
	h.activate(id)
	h.masto.set(id, func(a map[string]any) { a["username"] = "fabio2" })
	h.reconcile()
	h.masto.set(id, func(a map[string]any) { a["username"] = "fabio" })
	h.reconcile()
	rows := h.rows(id)
	var active []string
	for _, r := range rows {
		if r.Status == "active" {
			active = append(active, r.Address)
		}
	}
	if len(active) != 1 || active[0] != "fabio@example.social" {
		t.Fatalf("rows = %+v", rows)
	}
	h.consistent(id)
}

func TestGoneBrake(t *testing.T) {
	h := newHarness(t)
	var ids []string
	for range 7 {
		id := h.newAccount("g")
		h.masto.set(id, func(a map[string]any) {
			a["username"] = "g" + id[len(id)-4:]
		})
		h.activate(id)
		ids = append(ids, id)
	}
	h.masto.mu.Lock()
	for _, id := range ids {
		delete(h.masto.accounts, id)
	}
	h.masto.mu.Unlock()
	rep, err := h.svc.reconcile(context.Background())
	if !errors.Is(err, errTooManyGone) || rep.Removed != 5 || h.mem.Len() != 2 {
		t.Fatalf("err %v, report %s, %d forwards left", err, rep, h.mem.Len())
	}
}

func TestViewLimit(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("hugo")
	b := h.browser()
	h.login(b, id)
	code := 0
	for range viewLimit + 1 {
		code, _ = h.page(b, "/")
	}
	if code != http.StatusTooManyRequests {
		t.Fatalf("view %d = %d", viewLimit+1, code)
	}
}

func TestOnOffStorm(t *testing.T) {
	// Turning on and off at once, with the reconciliation running: whatever
	// order they end in, the mail server and the rows agree.
	h := newHarness(t)
	id := h.newAccount("iris")
	tag := h.svc.seal.emailTag(id, "iris@mail.example")
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 3 {
			case 0:
				h.svc.activate(context.Background(), id, tag)
			case 1:
				h.svc.deactivate(context.Background(), id)
			default:
				h.masto.set(id, func(a map[string]any) { a["email"] = "iris@mail.example" })
				h.svc.db.release(context.Background(), "reconcile")
				h.svc.reconcile(context.Background())
			}
		}()
	}
	wg.Wait()
	h.consistent(id)
}

func TestStrictTargets(t *testing.T) {
	c := testConfig("https://example.social")
	for _, bad := range []string{"a@sub.example.social", "a@x.example.social", "a%b@x.example", "a!b@x.example", "a/b@x.example",
		"a@-x.example", "a@x_y.example", ".a@x.example", "a.@x.example", "a@x", "a@1.2.3.4.5_"} {
		if c.targetProblem(bad) == "" {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, good := range []string{"a.b+c@mail.example", "A_B-1@Sub.Mail.Example", "x@gmail.com"} {
		if p := c.targetProblem(good); p != "" {
			t.Errorf("%q refused: %s", good, p)
		}
	}
}

func TestHeaders(t *testing.T) {
	h := newHarness(t)
	resp, err := h.browser().Get(h.app.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, k := range []string{"Content-Security-Policy", "Strict-Transport-Security", "Permissions-Policy", "X-Content-Type-Options", "Referrer-Policy"} {
		if resp.Header.Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}
}

// TestAuditLogHasNoEmail: the audit log names accounts and addresses, never
// the person's e-mail (the target lives only on the mail server).
func TestAuditLogHasNoEmail(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("lia")
	h.activate(id)
	h.masto.set(id, func(a map[string]any) { a["email"] = "lia.new@mail.example" })
	h.reconcile()
	if err := h.svc.deactivate(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	rows, err := h.svc.db.pool.Query(context.Background(),
		`SELECT account_id || ' ' || acct || ' ' || address || ' ' || event || ' ' || detail FROM audit_log WHERE account_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		n++
		if strings.Contains(line, "mail.example") {
			t.Errorf("audit log holds an e-mail: %q", line)
		}
	}
	if n < 3 { // on, target, off
		t.Fatalf("expected the on, target and off events, got %d rows", n)
	}
}
