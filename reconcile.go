package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

const reconcileLease = 30 * time.Minute

// report counts what one reconciliation did.
type report struct {
	Accounts, Removed, Renamed, Retargeted, Expired, Forgotten, Found, Errors int
	Skipped                                                                   bool // another replica held the lease

	gone, goneLimit int
}

func (r report) String() string {
	if r.Skipped {
		return "reconcile: skipped (another replica is running it)"
	}
	return fmt.Sprintf("reconcile: %d accounts, %d removed, %d renamed, %d new targets, %d expired, %d forgotten, %d found untracked, %d errors",
		r.Accounts, r.Removed, r.Renamed, r.Retargeted, r.Expired, r.Forgotten, r.Found, r.Errors)
}

// errTooManyGone stops a run in which too many accounts look deleted at once:
// more likely a proxy answering for the instance than a wave of deletions.
var errTooManyGone = errors.New("too many accounts look deleted in one run; stopped without removing more (check the instance and the admin token)")

func (s *service) reconcileLoop(ctx context.Context, every time.Duration) {
	// A first run soon after start, then on the interval.
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rep, err := s.reconcile(ctx)
		if err != nil {
			log.Printf("reconcile: %v", err)
		}
		if !rep.Skipped {
			log.Print(rep)
		}
		t.Reset(every)
	}
}

// reconcile keeps every forward in line with its account. It never checks the
// criteria again: those only apply when a forward is turned on.
func (s *service) reconcile(ctx context.Context) (report, error) {
	var rep report
	ok, err := s.db.lease(ctx, "reconcile", reconcileLease)
	if err != nil {
		return rep, err
	}
	if !ok {
		rep.Skipped = true
		return rep, nil
	}
	defer func() {
		if err := s.db.release(context.WithoutCancel(ctx), "reconcile"); err != nil {
			log.Printf("reconcile: release: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, reconcileLease-time.Minute)
	defer cancel()
	if err := s.sweep(ctx, &rep); err != nil {
		rep.Errors++
		log.Printf("reconcile: sweep: %v", err)
	}
	ids, err := s.db.accounts(ctx)
	if err != nil {
		return rep, err
	}
	rep.goneLimit = max(5, len(ids)/5)
	for i, id := range ids {
		if i > 0 && s.pause > 0 {
			select {
			case <-ctx.Done():
				return rep, ctx.Err()
			case <-time.After(s.pause):
			}
		}
		rep.Accounts++
		err := s.db.locked(ctx, id, func(db *store) error { return s.syncAccount(ctx, db, id, &rep) })
		if err != nil {
			rep.Errors++
			log.Printf("reconcile %s: %v", id, err)
			if errors.Is(err, errRateLimited) || errors.Is(err, errTooManyGone) || ctx.Err() != nil {
				return rep, err
			}
		}
	}
	return rep, nil
}

var accountIDRe = regexp.MustCompile(`^[0-9]{1,24}$`)

// sweep looks on the mail server for forwards marked as ours that have no
// row here, and records them, so the rules below apply to them too (they get
// adopted, follow the account, or are removed with it). Only backends that
// can list (backend.Lister) are swept.
func (s *service) sweep(ctx context.Context, rep *report) error {
	l, ok := s.be.(backend.Lister)
	if !ok {
		return nil
	}
	list, err := l.List(ctx)
	if err != nil {
		return err
	}
	for _, f := range list {
		id, ours := strings.CutPrefix(f.Ref, "encaminha:")
		if !ours || !f.ForwardOnly {
			continue
		}
		if !accountIDRe.MatchString(id) {
			log.Printf("sweep: %s has a malformed owner mark %q; left alone", f.Address, f.Ref)
			continue
		}
		err := s.db.locked(ctx, id, func(db *store) error {
			if _, known, err := db.byAddress(ctx, f.Address); err != nil || known {
				return err
			}
			// Recorded as an old address that has already expired: the account's
			// sync then removes it, unless it is the account's own address, which
			// is adopted back as active.
			if err := db.insertLegacy(ctx, f.Address, id, s.now().Add(-time.Second)); err != nil {
				return err
			}
			rep.Found++
			s.auditLog(ctx, db, auditEntry{AccountID: id, Address: f.Address, Event: "found"})
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// syncAccount applies, for one account (holding its lock):
//   - account gone, suspended, disabled, limited or otherwise inactive: remove its addresses;
//   - an untracked forward of the account at its own address: adopt it as active;
//   - old address past its grace period: remove it;
//   - username changed: the old address becomes legacy, a new one is made;
//   - e-mail changed: the forwards follow it;
//   - address removed or changed on the mail server by someone else: forget it.
func (s *service) syncAccount(ctx context.Context, db *store, accountID string, rep *report) error {
	rows, err := db.forAccount(ctx, accountID)
	if err != nil || len(rows) == 0 {
		return err
	}
	a, err := s.api.adminAccount(ctx, accountID)
	if errors.Is(err, errNoAccount) {
		if rep.goneLimit > 0 && rep.gone >= rep.goneLimit {
			return errTooManyGone
		}
		rep.gone++
		rep.Removed += len(rows)
		return s.removeAll(ctx, db, rows, "removed", "gone")
	}
	if err != nil {
		return err
	}
	if b := blocked(a); b != "" {
		rep.Removed += len(rows)
		return s.removeAll(ctx, db, rows, "removed", b)
	}
	now := s.now()
	own, _ := s.cfg.address(a.Username)
	hasActive := false
	for _, r := range rows {
		hasActive = hasActive || r.Status == "active"
	}
	for _, r := range rows {
		switch {
		case r.Status == "legacy" && !hasActive && r.Address == own:
			// The account's own address, untracked or renamed back: active again.
			if err := db.promote(ctx, r.Address, a.ID, a.Username); err != nil {
				return err
			}
			hasActive = true
			s.auditLog(ctx, db, auditEntry{AccountID: a.ID, Acct: a.Username, Address: r.Address, Event: "on", Detail: "adopted"})
		case r.Status == "legacy" && r.ExpiresAt != nil && now.After(*r.ExpiresAt):
			rep.Expired++
			if err := s.removeAll(ctx, db, []fwdRow{r}, "expired", ""); err != nil {
				return err
			}
		case r.Status == "active":
			if err := s.followRename(ctx, db, a, r, rep); err != nil {
				return err
			}
		}
	}
	// What is left, against the mail server and the account's e-mail.
	if rows, err = db.forAccount(ctx, accountID); err != nil {
		return err
	}
	for _, r := range rows {
		f, err := s.be.Get(ctx, r.Address)
		switch {
		case errors.Is(err, backend.ErrNotFound):
			rep.Forgotten++
			if err := s.forget(ctx, db, r, "missing"); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		case !f.ForwardOnly || f.Ref != ref(r.AccountID):
			rep.Forgotten++
			if err := s.forget(ctx, db, r, "conflict"); err != nil {
				return err
			}
			continue
		}
		if strings.EqualFold(f.Target, a.Email) {
			continue
		}
		if p := s.cfg.targetProblem(a.Email); p != "" {
			rep.Removed++
			if err := s.removeAll(ctx, db, []fwdRow{r}, "removed", p); err != nil {
				return err
			}
			continue
		}
		// The mail server can't change a target in place everywhere: remove
		// and create again, right away.
		if err := s.be.Delete(ctx, r.Address, ref(r.AccountID)); err != nil && !errors.Is(err, backend.ErrNotFound) {
			return err
		}
		if err := s.create(ctx, backend.Forward{Address: r.Address, Target: a.Email, Ref: ref(r.AccountID), Name: "@" + a.Username + " (encaminha)"}); err != nil {
			// The row stays: the next run finds the address missing (and forgets
			// it) or there (and checks it again).
			s.auditLog(ctx, db, auditEntry{AccountID: r.AccountID, Acct: a.Username, Address: r.Address, Event: "target", Detail: "failed"})
			return fmt.Errorf("new target for %s: %w", r.Address, err)
		}
		rep.Retargeted++
		s.auditLog(ctx, db, auditEntry{AccountID: r.AccountID, Acct: a.Username, Address: r.Address, Event: "target"})
	}
	return nil
}

// followRename: the account's address follows its username. The old one keeps
// delivering for the grace period, so mail sent to it isn't lost at once.
func (s *service) followRename(ctx context.Context, db *store, a adminAccount, r fwdRow, rep *report) error {
	addr, ok := s.cfg.address(a.Username)
	if !ok || addr == r.Address {
		return nil
	}
	rep.Renamed++
	if s.cfg.renameGrace > 0 {
		if err := db.markLegacy(ctx, r.Address, r.AccountID, s.now().Add(s.cfg.renameGrace)); err != nil {
			return err
		}
	} else if err := s.removeAll(ctx, db, []fwdRow{r}, "expired", "renamed"); err != nil {
		return err
	}
	problem, adopt, err := s.availability(ctx, db, a.ID, addr)
	if err != nil {
		return err
	}
	if problem == "" {
		problem = s.cfg.targetProblem(a.Email)
	}
	if problem == "" {
		err = s.give(ctx, db, a, addr, adopt)
		switch {
		case errors.Is(err, errTaken), errors.Is(err, backend.ErrExists):
			problem = "taken"
		case err != nil:
			return err
		}
	}
	if problem != "" {
		s.auditLog(ctx, db, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "new address " + problem})
		return nil
	}
	s.auditLog(ctx, db, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "from " + r.Address})
	return nil
}

// forget drops the row of an address that the mail server no longer has as
// ours. The mail server is not touched.
func (s *service) forget(ctx context.Context, db *store, r fwdRow, why string) error {
	if err := db.remove(ctx, r.Address, r.AccountID); err != nil {
		return err
	}
	s.auditLog(ctx, db, auditEntry{AccountID: r.AccountID, Acct: r.Acct, Address: r.Address, Event: "forgotten", Detail: why})
	return nil
}
