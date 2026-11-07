package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (h *harness) reconcile() report {
	h.t.Helper()
	rep, err := h.svc.reconcile(context.Background())
	if err != nil {
		h.t.Fatalf("reconcile: %v (%s)", err, rep)
	}
	return rep
}

func TestReconcileFollowsTheEmail(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("ana")
	h.activate(id)
	h.masto.set(id, func(a map[string]any) { a["email"] = "ana.new@mail.example" })
	if rep := h.reconcile(); rep.Retargeted != 1 {
		t.Fatalf("report: %s", rep)
	}
	f, err := h.mem.Get(context.Background(), "ana@example.social")
	if err != nil || f.Target != "ana.new@mail.example" || f.Ref != "encaminha:"+id {
		t.Fatalf("forward = %+v %v", f, err)
	}
	// Nothing more to do on the next run.
	if rep := h.reconcile(); rep.Retargeted != 0 || rep.Removed != 0 {
		t.Fatalf("second run: %s", rep)
	}
}

func TestReconcileRemovesInactiveAccounts(t *testing.T) {
	h := newHarness(t)
	cases := map[string]func(a map[string]any){
		"suspended": func(a map[string]any) { a["suspended"] = true },
		"silenced":  func(a map[string]any) { a["silenced"] = true },
		"disabled":  func(a map[string]any) { a["disabled"] = true },
	}
	ids := map[string]string{}
	for name, mutate := range cases {
		id := h.newAccount("u" + name)
		h.activate(id)
		h.masto.set(id, mutate)
		ids[name] = id
	}
	gone := h.newAccount("gone")
	h.activate(gone)
	h.masto.mu.Lock()
	delete(h.masto.accounts, gone)
	h.masto.mu.Unlock()

	if rep := h.reconcile(); rep.Removed != 4 {
		t.Fatalf("report: %s", rep)
	}
	if h.mem.Len() != 0 {
		t.Fatalf("%d forwards left", h.mem.Len())
	}
	for name, id := range ids {
		if ev := h.events(id); ev[len(ev)-1] != "removed:"+name {
			t.Errorf("%s: audit = %v", name, ev)
		}
	}
}

func TestReconcileKeepsForwardWhenCriteriaRegress(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("bia")
	h.activate(id)
	h.masto.profile(id, func(p map[string]any) {
		p["statuses_count"], p["followers_count"], p["note"] = 0, 0, ""
		p["avatar"] = "https://example.social/avatars/original/missing.png"
	})
	h.reconcile()
	if _, err := h.mem.Get(context.Background(), "bia@example.social"); err != nil {
		t.Fatalf("forward removed: %v", err)
	}
}

func TestReconcileFollowsARename(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("caio")
	h.activate(id)
	h.masto.set(id, func(a map[string]any) { a["username"] = "caio_novo" })
	if rep := h.reconcile(); rep.Renamed != 1 {
		t.Fatalf("report: %s", rep)
	}
	rows := h.rows(id)
	if len(rows) != 2 || rows[0].Status != "active" || rows[0].Address != "caio_novo@example.social" ||
		rows[1].Status != "legacy" || rows[1].Address != "caio@example.social" || rows[1].ExpiresAt == nil {
		t.Fatalf("rows = %+v", rows)
	}
	for _, a := range []string{"caio@example.social", "caio_novo@example.social"} {
		if f, err := h.mem.Get(context.Background(), a); err != nil || f.Target != "caio@mail.example" {
			t.Fatalf("%s = %+v %v", a, f, err)
		}
	}
	// The account page shows both.
	b := h.browser()
	h.login(b, id)
	_, body := h.page(b, "/?lang=en")
	if !strings.Contains(body, "Mail sent to caio_novo@example.social") || !strings.Contains(body, "The old address caio@example.social keeps delivering until") {
		t.Fatalf("page:\n%s", body)
	}
	// After the grace period the old one goes.
	h.svc.now = func() time.Time { return time.Now().Add(31 * day) }
	if rep := h.reconcile(); rep.Expired != 1 {
		t.Fatalf("report: %s", rep)
	}
	if _, err := h.mem.Get(context.Background(), "caio@example.social"); err == nil {
		t.Fatal("old address still there")
	}
	if len(h.rows(id)) != 1 {
		t.Fatalf("rows = %+v", h.rows(id))
	}
}

func TestRenameToATakenAddress(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("duda")
	h.activate(id)
	h.mem.Mailbox("postmaster2@example.social")
	h.masto.set(id, func(a map[string]any) { a["username"] = "postmaster2" })
	h.reconcile()
	rows := h.rows(id)
	if len(rows) != 1 || rows[0].Status != "legacy" {
		t.Fatalf("rows = %+v", rows)
	}
	if f, _ := h.mem.Get(context.Background(), "postmaster2@example.social"); f.ForwardOnly {
		t.Fatal("mailbox replaced")
	}
	if ev := h.events(id); ev[len(ev)-1] != "renamed:new address taken" {
		t.Fatalf("audit = %v", ev)
	}
}

func TestReconcileForgetsWhatAdminsChanged(t *testing.T) {
	h := newHarness(t)
	a := h.newAccount("eva")
	h.activate(a)
	h.mem.Remove("eva@example.social") // an admin deleted it
	b := h.newAccount("fabio")
	h.activate(b)
	h.mem.Remove("fabio@example.social")
	h.mem.Mailbox("fabio@example.social") // and turned it into a mailbox
	if rep := h.reconcile(); rep.Forgotten != 2 {
		t.Fatalf("report: %s", rep)
	}
	if f, err := h.mem.Get(context.Background(), "fabio@example.social"); err != nil || f.ForwardOnly {
		t.Fatalf("mailbox touched: %+v %v", f, err)
	}
	if len(h.rows(a))+len(h.rows(b)) != 0 {
		t.Fatal("rows left")
	}
}

func TestReconcileTransientErrorsKeepEverything(t *testing.T) {
	h := newHarness(t)
	id := h.newAccount("gil")
	h.activate(id)
	h.masto.adminFail = 503
	rep, _ := h.svc.reconcile(context.Background())
	if rep.Errors != 1 || h.mem.Len() != 1 || len(h.rows(id)) != 1 {
		t.Fatalf("report %s, %d forwards, %d rows", rep, h.mem.Len(), len(h.rows(id)))
	}
	h.masto.adminFail = 404 // a 404 that isn't Mastodon's JSON "not found"
	h.svc.reconcile(context.Background())
	if h.mem.Len() != 1 {
		t.Fatal("removed on a proxy 404")
	}
}

func TestReconcileLease(t *testing.T) {
	h := newHarness(t)
	ok, err := h.svc.db.lease(context.Background(), "reconcile", time.Minute)
	if err != nil || !ok {
		t.Fatalf("lease = %v %v", ok, err)
	}
	rep, err := h.svc.reconcile(context.Background())
	if err != nil || !rep.Skipped {
		t.Fatalf("second runner = %s %v", rep, err)
	}
	h.svc.db.release(context.Background(), "reconcile")
	if rep := h.reconcile(); rep.Skipped {
		t.Fatal("skipped after release")
	}
}
