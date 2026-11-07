// Package memory is a backend that keeps addresses in memory. It is for tests
// and local development: nothing is delivered and everything is lost on
// restart.
package memory

import (
	"context"
	"sync"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

func init() {
	backend.Register("memory", func(c backend.Config) (backend.Backend, error) { return New(c.Domain), nil })
}

// Memory is the in-memory mail server.
type Memory struct {
	domain string
	mu     sync.Mutex
	boxes  map[string]backend.Forward
	// Fail, when set, is returned by every call (to test failures).
	Fail error
	// CreateThenFail, when set, is returned by Create after it created the
	// address, like a timeout after the mail server already did the work.
	CreateThenFail error
}

func New(domain string) *Memory {
	return &Memory{domain: domain, boxes: map[string]backend.Forward{}}
}

func (m *Memory) Get(_ context.Context, address string) (backend.Forward, error) {
	if err := backend.CheckAddress(address, m.domain); err != nil {
		return backend.Forward{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return backend.Forward{}, m.Fail
	}
	f, ok := m.boxes[address]
	if !ok {
		return backend.Forward{}, backend.ErrNotFound
	}
	return f, nil
}

func (m *Memory) Create(_ context.Context, f backend.Forward) error {
	if err := backend.CheckForward(f, m.domain); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if _, ok := m.boxes[f.Address]; ok {
		return backend.ErrExists
	}
	f.ForwardOnly = true
	m.boxes[f.Address] = f
	return m.CreateThenFail
}

func (m *Memory) List(_ context.Context) ([]backend.Forward, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, m.Fail
	}
	var out []backend.Forward
	for _, f := range m.boxes {
		if f.ForwardOnly {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *Memory) Delete(_ context.Context, address, ref string) error {
	if err := backend.CheckAddress(address, m.domain); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	f, ok := m.boxes[address]
	if !ok {
		return backend.ErrNotFound
	}
	if !f.ForwardOnly || ref == "" || f.Ref != ref {
		return backend.ErrNotOurs
	}
	delete(m.boxes, address)
	return nil
}

// Mailbox adds an ordinary mailbox, as an admin of the mail server would.
func (m *Memory) Mailbox(address string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boxes[address] = backend.Forward{Address: address}
}

// Alias adds a forward that encaminha didn't create.
func (m *Memory) Alias(address, target, ref string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boxes[address] = backend.Forward{Address: address, Target: target, Ref: ref, ForwardOnly: true}
}

// Remove deletes any address, as an admin of the mail server would.
func (m *Memory) Remove(address string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.boxes, address)
}

// Len is the number of addresses.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.boxes)
}
