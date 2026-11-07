// Package backendtest holds the contract every backend must pass.
//
//	func TestContract(t *testing.T) {
//		backendtest.Run(t, func(t *testing.T) backendtest.Setup { ... })
//	}
package backendtest

import (
	"context"
	"errors"
	"testing"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

// Setup is a fresh, empty backend for one test.
type Setup struct {
	Backend backend.Backend
	// Domain the backend was configured with.
	Domain string
	// Mailbox creates an ordinary mailbox (not a forward) on the mail server,
	// as an admin would. The contract checks it is never replaced or removed.
	Mailbox func(t *testing.T, address string)
	// Alias creates a forward that encaminha didn't make: to another target
	// and with ref (possibly empty).
	Alias func(t *testing.T, address, target, ref string)
}

// Run runs the contract. newSetup is called once per subtest.
func Run(t *testing.T, newSetup func(t *testing.T) Setup) {
	ctx := context.Background()
	const ref = "encaminha:1001"

	t.Run("get missing", func(t *testing.T) {
		s := newSetup(t)
		if _, err := s.Backend.Get(ctx, "nobody@"+s.Domain); !errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("Get missing = %v, want ErrNotFound", err)
		}
	})

	t.Run("create then get", func(t *testing.T) {
		s := newSetup(t)
		addr := "ana@" + s.Domain
		if err := s.Backend.Create(ctx, backend.Forward{Address: addr, Target: "ana@mail.example", Ref: ref, Name: "@ana"}); err != nil {
			t.Fatalf("Create: %v", err)
		}
		f, err := s.Backend.Get(ctx, addr)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if f.Address != addr || f.Target != "ana@mail.example" || f.Ref != ref || !f.ForwardOnly {
			t.Fatalf("Get = %+v", f)
		}
	})

	t.Run("create never replaces a forward", func(t *testing.T) {
		s := newSetup(t)
		addr := "bia@" + s.Domain
		mustCreate(t, s, addr, "bia@mail.example", ref)
		err := s.Backend.Create(ctx, backend.Forward{Address: addr, Target: "evil@mail.example", Ref: "encaminha:2002"})
		if !errors.Is(err, backend.ErrExists) {
			t.Fatalf("second Create = %v, want ErrExists", err)
		}
		if f, _ := s.Backend.Get(ctx, addr); f.Target != "bia@mail.example" || f.Ref != ref {
			t.Fatalf("forward changed: %+v", f)
		}
	})

	t.Run("create never replaces a mailbox", func(t *testing.T) {
		s := newSetup(t)
		addr := "admin@" + s.Domain
		s.Mailbox(t, addr)
		err := s.Backend.Create(ctx, backend.Forward{Address: addr, Target: "x@mail.example", Ref: ref})
		if !errors.Is(err, backend.ErrExists) {
			t.Fatalf("Create over mailbox = %v, want ErrExists", err)
		}
		f, err := s.Backend.Get(ctx, addr)
		if err != nil || f.ForwardOnly {
			t.Fatalf("mailbox changed: %+v %v", f, err)
		}
	})

	t.Run("delete leaves a mailbox alone", func(t *testing.T) {
		s := newSetup(t)
		addr := "postmaster@" + s.Domain
		s.Mailbox(t, addr)
		if err := s.Backend.Delete(ctx, addr, ref); !errors.Is(err, backend.ErrNotOurs) {
			t.Fatalf("Delete mailbox = %v, want ErrNotOurs", err)
		}
		if _, err := s.Backend.Get(ctx, addr); err != nil {
			t.Fatalf("mailbox gone: %v", err)
		}
	})

	t.Run("delete leaves someone else's forward alone", func(t *testing.T) {
		s := newSetup(t)
		addr := "caio@" + s.Domain
		s.Alias(t, addr, "caio@mail.example", "")
		if err := s.Backend.Delete(ctx, addr, ref); !errors.Is(err, backend.ErrNotOurs) {
			t.Fatalf("Delete unmarked alias = %v, want ErrNotOurs", err)
		}
		addr2 := "duda@" + s.Domain
		mustCreate(t, s, addr2, "duda@mail.example", "encaminha:2002")
		if err := s.Backend.Delete(ctx, addr2, ref); !errors.Is(err, backend.ErrNotOurs) {
			t.Fatalf("Delete with another ref = %v, want ErrNotOurs", err)
		}
		for _, a := range []string{addr, addr2} {
			if _, err := s.Backend.Get(ctx, a); err != nil {
				t.Fatalf("%s gone: %v", a, err)
			}
		}
	})

	t.Run("delete own forward", func(t *testing.T) {
		s := newSetup(t)
		addr := "edu@" + s.Domain
		mustCreate(t, s, addr, "edu@mail.example", ref)
		if err := s.Backend.Delete(ctx, addr, ref); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := s.Backend.Get(ctx, addr); !errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
		}
		if err := s.Backend.Delete(ctx, addr, ref); !errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("second Delete = %v, want ErrNotFound", err)
		}
	})

	t.Run("only the configured domain", func(t *testing.T) {
		s := newSetup(t)
		other := "fe@other-" + s.Domain
		if err := s.Backend.Create(ctx, backend.Forward{Address: other, Target: "fe@mail.example", Ref: ref}); err == nil {
			t.Fatal("Create outside the domain succeeded")
		}
		if _, err := s.Backend.Get(ctx, other); err == nil || errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("Get outside the domain = %v, want a domain error", err)
		}
		if err := s.Backend.Delete(ctx, other, ref); err == nil || errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("Delete outside the domain = %v, want a domain error", err)
		}
	})

	t.Run("bad input", func(t *testing.T) {
		s := newSetup(t)
		bad := []backend.Forward{
			{Address: "gil@" + s.Domain, Target: "gil@mail.example"},                // no ref
			{Address: "gil@" + s.Domain, Ref: ref},                                  // no target
			{Address: "Gil@" + s.Domain, Target: "gil@mail.example", Ref: ref},      // not lower case
			{Address: "g/il@" + s.Domain, Target: "gil@mail.example", Ref: ref},     // bad character
			{Address: "gil@" + s.Domain, Target: "gil@" + s.Domain, Ref: ref},       // loop to itself
			{Address: "gil@" + s.Domain, Target: "a@b@mail.example", Ref: ref},      // bad target
			{Address: "gil@" + s.Domain, Target: "gil@mail.example\r\nx", Ref: ref}, // header injection
		}
		for _, f := range bad {
			if err := s.Backend.Create(ctx, f); err == nil {
				t.Errorf("Create(%+v) succeeded", f)
			}
		}
		if _, err := s.Backend.Get(ctx, "gil@"+s.Domain); !errors.Is(err, backend.ErrNotFound) {
			t.Fatalf("something was created: %v", err)
		}
	})
}

func mustCreate(t *testing.T, s Setup, addr, target, ref string) {
	t.Helper()
	if err := s.Backend.Create(context.Background(), backend.Forward{Address: addr, Target: target, Ref: ref}); err != nil {
		t.Fatalf("Create %s: %v", addr, err)
	}
}
