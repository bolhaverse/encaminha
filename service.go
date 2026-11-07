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

// service is what the app does, apart from HTTP: turn a forward on or off,
// describe an account's situation, and keep the forwards in line with the
// accounts (reconcile.go).
type service struct {
	cfg   config
	api   instance
	be    backend.Backend
	db    *store
	seal  *sealer
	now   func() time.Time
	pause time.Duration // between accounts in the reconciliation
}

func newService(cfg config, api instance, be backend.Backend, db *store) *service {
	seal, err := newSealer(cfg.sessionKey)
	if err != nil {
		log.Fatal(err)
	}
	return &service{cfg: cfg, api: api, be: be, db: db, seal: seal, now: time.Now, pause: 500 * time.Millisecond}
}

// userError is a refusal the person sees; Key picks the message.
type userError struct{ Key string }

func (e userError) Error() string { return "refused: " + e.Key }

func refused(key string) error { return userError{Key: key} }

// fwdView is one address of the account, as shown on the page.
type fwdView struct {
	Address   string
	Target    string
	ExpiresAt *time.Time
	// Stale: the account's e-mail changed; the next reconciliation follows it.
	Stale bool
}

// status is everything the account page shows.
type status struct {
	Account        adminAccount
	Blocked        string // why the account can't have a forward at all
	Checks         []check
	Eligible       bool
	Address        string
	AddressProblem string // reserved, taken, invalid
	TargetProblem  string // bad_target
	Active         *fwdView
	Legacy         []fwdView
	EmailTag       string
}

// CanActivate: the confirmation form is shown.
func (st status) CanActivate() bool {
	return st.Active == nil && st.Blocked == "" && st.Eligible && st.AddressProblem == "" && st.TargetProblem == ""
}

func (s *service) status(ctx context.Context, accountID string) (status, error) {
	var st status
	a, err := s.api.adminAccount(ctx, accountID)
	if err != nil {
		return st, err
	}
	st.Account = a
	st.Blocked = blocked(a)
	st.Checks = s.cfg.criteria.evaluate(a, s.now())
	st.Eligible = allOK(st.Checks)
	st.TargetProblem = s.cfg.targetProblem(a.Email)
	st.EmailTag = s.seal.emailTag(a.ID, a.Email)
	rows, err := s.db.forAccount(ctx, a.ID)
	if err != nil {
		return st, err
	}
	for _, r := range rows {
		f, err := s.be.Get(ctx, r.Address)
		if errors.Is(err, backend.ErrNotFound) {
			continue // removed on the mail server; the reconciliation drops the row
		}
		if err != nil {
			return st, err
		}
		v := fwdView{Address: r.Address, Target: f.Target, ExpiresAt: r.ExpiresAt, Stale: !strings.EqualFold(f.Target, a.Email)}
		if r.Status == "active" {
			st.Active = &v
		} else {
			st.Legacy = append(st.Legacy, v)
		}
	}
	addr, ok := s.cfg.address(a.Username)
	if !ok {
		st.AddressProblem = "invalid"
		return st, nil
	}
	st.Address = addr
	if st.Active == nil {
		st.AddressProblem, _, err = s.availability(ctx, a.ID, addr)
		if err != nil {
			return st, err
		}
	}
	return st, nil
}

// availability says whether addr can be given to the account: "" when free,
// otherwise reserved or taken. adopt is true when the mail server already has
// a forward of this account there (for example, after the database was lost).
func (s *service) availability(ctx context.Context, accountID, addr string) (problem string, adopt bool, err error) {
	if s.cfg.isReserved(addr) {
		return "reserved", false, nil
	}
	row, ok, err := s.db.byAddress(ctx, addr)
	if err != nil {
		return "", false, err
	}
	if ok && row.AccountID != accountID {
		return "taken", false, nil
	}
	f, err := s.be.Get(ctx, addr)
	switch {
	case errors.Is(err, backend.ErrNotFound):
		return "", false, nil
	case err != nil:
		return "", false, err
	case f.ForwardOnly && f.Ref == ref(accountID):
		return "", true, nil
	}
	// A mailbox, an alias or someone else's forward: never touched.
	return "taken", false, nil
}

// activate turns the forward on. tag is the emailTag of the page the person
// confirmed: the forward only goes to the e-mail they saw.
func (s *service) activate(ctx context.Context, accountID, tag string) error {
	a, err := s.api.adminAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if b := blocked(a); b != "" {
		return refused(b)
	}
	rows, err := s.db.forAccount(ctx, a.ID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Status == "active" {
			return nil // already on
		}
	}
	if !equal(tag, s.seal.emailTag(a.ID, a.Email)) {
		return refused("email_changed")
	}
	if !allOK(s.cfg.criteria.evaluate(a, s.now())) {
		return refused("criteria")
	}
	if p := s.cfg.targetProblem(a.Email); p != "" {
		return refused(p)
	}
	addr, ok := s.cfg.address(a.Username)
	if !ok {
		return refused("invalid")
	}
	problem, adopt, err := s.availability(ctx, a.ID, addr)
	if err != nil {
		return err
	}
	if problem != "" {
		s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "refused", Detail: problem})
		return refused(problem)
	}
	// Claim the address in the database first: two requests at once can't both
	// reach the mail server.
	if err := s.db.insertActive(ctx, addr, a.ID, a.Username); errors.Is(err, errTaken) {
		return refused("taken")
	} else if err != nil {
		return err
	}
	if !adopt {
		err := s.be.Create(ctx, backend.Forward{Address: addr, Target: a.Email, Ref: ref(a.ID), Name: "@" + a.Username + " (encaminha)"})
		if err != nil {
			if rerr := s.db.remove(ctx, addr, a.ID); rerr != nil {
				log.Printf("activate %s: undo claim: %v", addr, rerr)
			}
			if errors.Is(err, backend.ErrExists) {
				return refused("taken")
			}
			return fmt.Errorf("create %s: %w", addr, err)
		}
	}
	detail := ""
	if adopt {
		detail = "adopted"
	}
	s.auditLog(ctx, auditEntry{AccountID: a.ID, Acct: a.Username, Address: addr, Event: "on", Detail: detail})
	return nil
}

// deactivate turns off every address of the account, old ones included.
func (s *service) deactivate(ctx context.Context, accountID string) error {
	rows, err := s.db.forAccount(ctx, accountID)
	if err != nil {
		return err
	}
	return s.removeAll(ctx, rows, "off", "")
}

// removeAll deletes the addresses on the mail server and here. An address
// that is gone, or that isn't ours any more, is only forgotten.
func (s *service) removeAll(ctx context.Context, rows []fwdRow, event, detail string) error {
	for _, r := range rows {
		err := s.be.Delete(ctx, r.Address, ref(r.AccountID))
		switch {
		case err == nil, errors.Is(err, backend.ErrNotFound):
		case errors.Is(err, backend.ErrNotOurs):
			log.Printf("%s: %s isn't a forward of account %s any more; left alone", event, r.Address, r.AccountID)
		default:
			return fmt.Errorf("delete %s: %w", r.Address, err)
		}
		if err := s.db.remove(ctx, r.Address, r.AccountID); err != nil {
			return err
		}
		s.auditLog(ctx, auditEntry{AccountID: r.AccountID, Acct: r.Acct, Address: r.Address, Event: event, Detail: detail})
	}
	return nil
}

func (s *service) auditLog(ctx context.Context, e auditEntry) {
	if err := s.db.audit(ctx, e); err != nil {
		log.Printf("audit %s %s %s: %v", e.Event, e.AccountID, e.Address, err)
	}
}
