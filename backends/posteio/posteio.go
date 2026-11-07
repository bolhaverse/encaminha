// Package posteio is the backend for Poste.io (https://poste.io), through its
// admin API (/admin/api/v1). A forward is a "redirect only" box: a box with
// redirectTo and no password. The owner goes in the box's referenceId.
//
// Settings (environment):
//
//	ENCAMINHA_POSTEIO_URL       https://mail.example.social (no path)
//	ENCAMINHA_POSTEIO_USER      an admin account of Poste.io
//	ENCAMINHA_POSTEIO_PASSWORD  its password (or ENCAMINHA_POSTEIO_PASSWORD_FILE)
//
// The open source edition of Poste.io only gives the API to super admins, so
// the account can reach every domain of the server. The backend refuses any
// address outside the configured domain before calling the API.
package posteio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

func init() {
	backend.Register("posteio", factory)
}

func factory(c backend.Config) (backend.Backend, error) {
	base := strings.TrimRight(c.Getenv("URL"), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return nil, errors.New("ENCAMINHA_POSTEIO_URL must be an https URL with no path, like https://mail.example.social")
	}
	user, pass := c.Getenv("USER"), c.Getenv("PASSWORD")
	if pass == "" {
		if path := c.Getenv("PASSWORD_FILE"); path != "" {
			b, err := os.ReadFile(path) // #nosec G304 -- path set by the operator
			if err != nil {
				return nil, fmt.Errorf("ENCAMINHA_POSTEIO_PASSWORD_FILE: %w", err)
			}
			pass = strings.TrimSpace(string(b))
		}
	}
	if user == "" || pass == "" {
		return nil, errors.New("ENCAMINHA_POSTEIO_USER and ENCAMINHA_POSTEIO_PASSWORD are required")
	}
	return New(base, user, pass, c.Domain, &http.Client{Timeout: 20 * time.Second}), nil
}

// Poste is the Poste.io backend.
type Poste struct {
	api    string // base + /admin/api/v1
	user   string
	pass   string
	domain string
	client *http.Client
}

// New builds the backend. base is the server URL without a path.
func New(base, user, pass, domain string, client *http.Client) *Poste {
	return &Poste{api: strings.TrimRight(base, "/") + "/admin/api/v1", user: user, pass: pass, domain: domain, client: client}
}

// box is the part of Poste.io's Box this backend reads.
type box struct {
	Address      string   `json:"address"`
	Name         string   `json:"name"`
	RedirectOnly bool     `json:"redirect_only"`
	RedirectTo   []string `json:"redirect_to"`
	ReferenceID  *string  `json:"reference_id"`
	Disabled     bool     `json:"disabled"`
}

type statusError struct {
	op     string
	status int
}

func (e *statusError) Error() string { return fmt.Sprintf("poste.io %s: HTTP %d", e.op, e.status) }

func (p *Poste) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.api+path, rd) // #nosec G704 -- p.api is the configured server; addresses are checked and path-escaped
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(p.user, p.pass)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return p.client.Do(req) // #nosec G704 -- only the configured server; the address is checked and path-escaped
}

func (p *Poste) Get(ctx context.Context, address string) (backend.Forward, error) {
	if err := backend.CheckAddress(address, p.domain); err != nil {
		return backend.Forward{}, err
	}
	resp, err := p.do(ctx, http.MethodGet, "/boxes/"+url.PathEscape(address), nil)
	if err != nil {
		return backend.Forward{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		// Poste.io answers a missing box with its HTML "Not Found" page. A
		// 404 can't make Create replace anything: the server refuses a box
		// that exists, and Create checks again after that refusal.
		return backend.Forward{}, backend.ErrNotFound
	default:
		return backend.Forward{}, &statusError{"get box", resp.StatusCode}
	}
	var b box
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&b); err != nil {
		return backend.Forward{}, fmt.Errorf("poste.io get box: %w", err)
	}
	if !strings.EqualFold(b.Address, address) {
		return backend.Forward{}, fmt.Errorf("poste.io returned another box (%q)", b.Address)
	}
	f := backend.Forward{Address: address, Name: b.Name}
	if b.ReferenceID != nil {
		f.Ref = *b.ReferenceID
	}
	// encaminha only makes redirects to exactly one address. Anything else
	// (a mailbox, a redirect to several addresses) is not a forward of ours.
	if b.RedirectOnly && len(b.RedirectTo) == 1 {
		f.ForwardOnly, f.Target = true, b.RedirectTo[0]
	}
	return f, nil
}

// List pages through the boxes of the domain and returns its redirect-only
// boxes to exactly one address (the only kind encaminha makes).
func (p *Poste) List(ctx context.Context) ([]backend.Forward, error) {
	var out []backend.Forward
	for page := 1; page <= 1000; page++ {
		q := url.Values{"query": {"@" + p.domain}, "paging": {"200"}, "page": {strconv.Itoa(page)}}
		resp, err := p.do(ctx, http.MethodGet, "/boxes?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Page     int   `json:"page"`
			LastPage int   `json:"last_page"`
			Results  []box `json:"results"`
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, &statusError{"list boxes", resp.StatusCode}
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&res)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("poste.io list boxes: %w", err)
		}
		for _, b := range res.Results {
			addr := strings.ToLower(b.Address)
			if backend.CheckAddress(addr, p.domain) != nil || !b.RedirectOnly || len(b.RedirectTo) != 1 {
				continue
			}
			f := backend.Forward{Address: addr, Target: b.RedirectTo[0], Name: b.Name, ForwardOnly: true}
			if b.ReferenceID != nil {
				f.Ref = *b.ReferenceID
			}
			out = append(out, f)
		}
		if res.LastPage <= page || len(res.Results) == 0 {
			return out, nil
		}
	}
	return nil, errors.New("poste.io list boxes: too many pages")
}

func (p *Poste) Create(ctx context.Context, f backend.Forward) error {
	if err := backend.CheckForward(f, p.domain); err != nil {
		return err
	}
	if _, err := p.Get(ctx, f.Address); err == nil {
		return backend.ErrExists
	} else if !errors.Is(err, backend.ErrNotFound) {
		return err
	}
	name := f.Name
	if name == "" {
		name = f.Address
	}
	// No password: Poste.io makes it a redirect-only box.
	resp, err := p.do(ctx, http.MethodPost, "/boxes", map[string]any{
		"email": f.Address, "name": name, "redirectTo": []string{f.Target}, "referenceId": f.Ref,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK {
		return nil
	}
	// Refused: if the address exists now, someone else got it first.
	if _, gerr := p.Get(ctx, f.Address); gerr == nil {
		return backend.ErrExists
	}
	return &statusError{"create box", resp.StatusCode}
}

func (p *Poste) Delete(ctx context.Context, address, ref string) error {
	f, err := p.Get(ctx, address)
	if err != nil {
		return err
	}
	if !f.ForwardOnly || ref == "" || f.Ref != ref {
		return backend.ErrNotOurs
	}
	resp, err := p.do(ctx, http.MethodDelete, "/boxes/"+url.PathEscape(address), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return nil
	case http.StatusNotFound:
		return backend.ErrNotFound
	}
	return &statusError{"delete box", resp.StatusCode}
}
