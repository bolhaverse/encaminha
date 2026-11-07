package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

const reconcileLease = 30 * time.Minute

// report counts what one reconciliation did.
type report struct {
	Accounts, Removed, Renamed, Retargeted, Expired, Forgotten, Errors int
	Skipped                                                            bool // another replica held the lease
}

func (r report) String() string {
	if r.Skipped {
		return "reconcile: skipped (another replica is running it)"
	}
	return fmt.Sprintf("reconcile: %d accounts, %d removed, %d renamed, %d new targets, %d expired, %d forgotten, %d errors",
		r.Accounts, r.Removed, r.Renamed, r.Retargeted, r.Expired, r.Forgotten, r.Errors)
}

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
	ids, err := s.db.accounts(ctx)
	if err != nil {
		return rep, err
	}
	for i, id := range ids {
		if i > 0 && s.pause > 0 {
			select {
			case <-ctx.Done():
				return rep, ctx.Err()
			case <-time.After(s.pause):
			}
		}
		rep.Accounts++
		if err := s.syncAccount(ctx, id, &rep); err != nil {
			rep.Errors++
			log.Printf("reconcile %s: %v", id, err)
			if errors.Is(err, errRateLimited) || ctx.Err() != nil {
				return rep, err
			}
		}
	}
	return rep, nil
}

// syncAccount applies, for one account:
//   - account gone, suspended, disabled, limited or otherwise inactive: remove its addresses;
//   - old address past its grace period: remove it;
//   - username changed: the old address becomes legacy, a new one is made;
//   - e-mail changed: the forwards follow it;
//   - address removed or changed on the mail server by someone else: forget it.
func (s *service) syncAccount(ctx context.Context, accountID string, rep *report) error {
	rows, err := s.db.forAccount(ctx, accountID)
	if err != nil || len(rows) == 0 {
		return err
	}
	a, err := s.api.adminAccount(ctx, accountID)
	if errors.Is(err, errNoAccount) {
		rep.Removed += len(rows)
		return s.removeAll(ctx, rows, "removed", "gone")
	}
	if err != nil {
		return err
	}
	if b := blocked(a); b != "" {
		rep.Removed += len(rows)
		return s.removeAll(ctx, rows, "removed", b)
	}
	now := s.now()
	for _, r := range rows {
		switch {
		case r.Status == "legacy" && r.ExpiresAt != nil && now.After(*r.ExpiresAt):
			rep.Expired++
			if err := s.removeAll(ctx, []fwdRow{r}, "expired", ""); err != nil {
				return err
			}
		case r.Status == "active":
			if err := s.followRename(ctx, a, r, rep); err != nil {
				return err
			}
		}
	}
	// What is left, against the mail server and the account's e-mail.
	if rows, err = s.db.forAccount(ctx, accountID); err != nil {
		return err
	}
	for _, r := range rows {
		f, err := s.be.Get(ctx, r.Address)
		switch {
		case errors.Is(err, backend.ErrNotFound):
			rep.Forgotten++
			if err := s.forget(ctx, r, "missing"); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		case !f.ForwardOnly || f.Ref != ref(r.AccountID):
			rep.Forgotten++
			if err := s.forget(ctx, r, "conflict"); err != nil {
				return err
			}
			continue
		}
		if strings.EqualFold(f.Target, a.Email) {
			continue
		}
		if p := s.cfg.targetProblem(a.Email); p != "" {
			rep.Removed++
			if err := s.removeAll(ctx, []fwdRow{r}, "removed", p); err != nil {
				return err
			}
			continue
		}
		// The mail server can't change a target in place everywhere: remove
		// and create again, right away.
		if err := s.be.Delete(ctx, r.Address, ref(r.AccountID)); err != nil && !errors.Is(err, backend.ErrNotFound) {
			return err
		}
		if err := s.be.Create(ctx, backend.Forward{Address: r.Address, Target: a.Email, Ref: ref(r.AccountID), Name: "@" + a.Username + " (encaminha)"}); err != nil {
			s.auditLog(ctx, auditEntry{AccountID: r.AccountID, Acct: a.Username, Address: r.Address, Event: "target", Detail: "failed"})
			return fmt.Errorf("new target for %s: %w", r.Address, err)
		}
		rep.Retargeted++
		s.auditLog(ctx, auditEntry{AccountID: r.AccountID, Acct: a.Username, Address: r.Address, Event: "target"})
	}
	return nil
}

// followRename: the account's address follows its username. The old one keeps
// delivering for the grace period, so mail sent to it isn't lost at once.
func (s *service) followRename(ctx context.Context, a adminAccount, r fwdRow, rep *report) error {
	addr, ok := s.cfg.address(a.Username)
	if !ok || addr == r.Address {
		return nil
	}
	rep.Renamed++
	if s.cfg.renameGrace > 0 {
		if err := s.db.markLegacy(ctx, r.Address, r.AccountID, s.now().Add(s.cfg.renameGrace)); err != nil {
			return err
		}
	} else if err := s.removeAll(ctx, []fwdRow{r}, "expired", "renamed"); err != nil {
		return err
	}
	problem, adopt, err := s.availability(ctx, a.ID, addr)
	if err == nil && problem == "" {
		problem = s.cfg.targetProblem(a.Email)
	}
	if err != nil {
		return err
	}
	if problem != "" {
		s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "new address " + problem})
		return nil
	}
	if err := s.db.insertActive(ctx, addr, a.ID, a.Username); errors.Is(err, errTaken) {
		s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "new address taken"})
		return nil
	} else if err != nil {
		return err
	}
	if !adopt {
		err := s.be.Create(ctx, backend.Forward{Address: addr, Target: a.Email, Ref: ref(a.ID), Name: "@" + a.Username + " (encaminha)"})
		if err != nil {
			if rerr := s.db.remove(ctx, addr, a.ID); rerr != nil {
				log.Printf("rename %s: undo claim: %v", addr, rerr)
			}
			if errors.Is(err, backend.ErrExists) {
				s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "new address taken"})
				return nil
			}
			return err
		}
	}
	s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "renamed", Detail: "from " + r.Address})
	return nil
}

// forget drops the row of an address that the mail server no longer has as
// ours. The mail server is not touched.
func (s *service) forget(ctx context.Context, r fwdRow, why string) error {
	if err := s.db.remove(ctx, r.Address, r.AccountID); err != nil {
		return err
	}
	s.auditLog(ctx, auditEntry{AccountID: r.AccountID, Acct: r.Acct, Address: r.Address, Event: "forgotten", Detail: why})
	return nil
}
