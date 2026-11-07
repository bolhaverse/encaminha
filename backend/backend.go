// Package backend is the contract between encaminha and a mail server.
//
// A backend creates and removes forward-only addresses in one domain. It never
// replaces anything that already exists, and it only removes addresses that it
// created for the same owner. Write one for another mail server by
// implementing Backend and calling Register in an init function; see README.md
// ("Writing a backend") and the contract tests in backendtest.
package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Forward is an address on the mail server.
type Forward struct {
	// Address is the full address, in lower case, in the configured domain.
	Address string
	// Target is where mail goes. Only set for forward-only addresses.
	Target string
	// Ref marks the owner. encaminha writes "encaminha:<account id>"; anything
	// else (or nothing) means the address isn't encaminha's.
	Ref string
	// Name is a label for admins of the mail server. Optional.
	Name string
	// ForwardOnly is true when the address only forwards: no mailbox, no
	// password, no stored mail. Get sets it; Create ignores it.
	ForwardOnly bool
}

var (
	// ErrNotFound: no mailbox, alias or forward exists with this address.
	ErrNotFound = errors.New("address not found")
	// ErrExists: the address exists in some form, so it wasn't created.
	ErrExists = errors.New("address already exists")
	// ErrNotOurs: the address exists but isn't a forward with this owner, so
	// it wasn't touched.
	ErrNotOurs = errors.New("address belongs to something else")
	// ErrOutsideDomain: the address isn't in the configured domain.
	ErrOutsideDomain = errors.New("address outside the configured domain")
)

// Backend talks to one mail server, for one domain.
type Backend interface {
	// Get returns the address as the mail server has it, or ErrNotFound.
	// Any kind of address counts: a mailbox, an alias or a forward.
	Get(ctx context.Context, address string) (Forward, error)
	// Create makes a forward-only address from f.Address to f.Target, marked
	// with f.Ref. It must never replace or change anything that exists: if
	// the address exists in any form it returns ErrExists.
	Create(ctx context.Context, f Forward) error
	// Delete removes the address only if it is a forward-only address marked
	// with ref. ErrNotFound if it doesn't exist; ErrNotOurs, without touching
	// it, if it exists in another form or with another ref.
	Delete(ctx context.Context, address, ref string) error
}

// Lister is optional. A backend that can list the forward-only addresses of
// its domain lets the reconciliation find forwards that encaminha created but
// lost track of (a timeout after the mail server had already created one, a
// lost database), so they don't outlive their accounts.
type Lister interface {
	// List returns every forward-only address of the domain, with its Ref.
	List(ctx context.Context) ([]Forward, error)
}

// Config is what a backend gets at startup.
type Config struct {
	// Domain is the only domain the backend may touch, in lower case.
	Domain string
	// Getenv reads the backend's own settings: Getenv("URL") reads
	// ENCAMINHA_<NAME>_URL, where NAME is the backend name in upper case.
	Getenv func(key string) string
}

// Factory builds a backend from its configuration.
type Factory func(Config) (Backend, error)

var (
	mu       sync.Mutex
	registry = map[string]Factory{}
)

// Register makes a backend available by name. Call it from an init function.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[name]; dup {
		panic("backend registered twice: " + name)
	}
	registry[name] = f
}

// Names lists the backends compiled in.
func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for n := range registry {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// New builds the named backend.
func New(name string, c Config) (Backend, error) {
	mu.Lock()
	f, ok := registry[name]
	mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown backend %q (compiled in: %s)", name, strings.Join(Names(), ", "))
	}
	if c.Domain == "" {
		return nil, errors.New("backend: empty domain")
	}
	return f(c)
}

// CheckAddress tells whether address is a plain lower-case address in domain.
// Backends call it on every operation, so that a bug elsewhere can't reach
// another domain of the same mail server.
func CheckAddress(address, domain string) error {
	local, d, ok := strings.Cut(address, "@")
	if !ok || local == "" || strings.Contains(d, "@") || address != strings.ToLower(address) {
		return fmt.Errorf("bad address %q", address)
	}
	if d != domain {
		return ErrOutsideDomain
	}
	for _, r := range local {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-') {
			return fmt.Errorf("bad address %q", address)
		}
	}
	return nil
}

// CheckForward validates a forward before Create: the address, a ref, and a
// target that is a plain address outside the domain (no loops).
func CheckForward(f Forward, domain string) error {
	if err := CheckAddress(f.Address, domain); err != nil {
		return err
	}
	if f.Ref == "" {
		return errors.New("empty ref")
	}
	return CheckTarget(f.Target, domain)
}

// CheckTarget accepts a plain address (local@host.tld) outside domain and its
// subdomains. The local part is kept to the characters real addresses use.
func CheckTarget(target, domain string) error {
	if len(target) > 254 {
		return fmt.Errorf("bad target")
	}
	local, d, ok := strings.Cut(target, "@")
	if !ok || local == "" || len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return fmt.Errorf("bad target")
	}
	for _, r := range local {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._+-", r)) {
			return fmt.Errorf("bad target")
		}
	}
	d = strings.ToLower(d)
	labels := strings.Split(d, ".")
	if len(labels) < 2 || len(d) > 253 {
		return fmt.Errorf("bad target")
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return fmt.Errorf("bad target")
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return fmt.Errorf("bad target")
			}
		}
	}
	if d == domain || strings.HasSuffix(d, "."+domain) {
		return fmt.Errorf("target in the forwarding domain")
	}
	return nil
}
