package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// store keeps who owns each address and the audit log.
type store struct {
	pool *pgxpool.Pool
}

func openStore(ctx context.Context, c config) (*store, error) {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.dbUser, c.dbPassword),
		Host:     net.JoinHostPort(c.dbHost, c.dbPort),
		Path:     "/" + c.dbName,
		RawQuery: url.Values{"sslmode": {c.dbSSLMode}}.Encode(),
	}
	cfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("database settings: %w", err)
	}
	cfg.MaxConns = 3
	// Simple protocol so it also works behind pgbouncer in transaction mode.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	return &store{pool: pool}, nil
}

// check fails at startup when schema.sql wasn't applied.
func (s *store) check(ctx context.Context) error {
	var n int
	return s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM forwards WHERE false) + (SELECT count(*) FROM audit_log WHERE false)
		+ (SELECT count(*) FROM jobs WHERE name = 'reconcile')`).Scan(&n)
}

type fwdRow struct {
	Address   string
	AccountID string
	Acct      string
	Status    string // active, legacy
	ExpiresAt *time.Time
}

const fwdCols = `address, account_id, acct, status, expires_at`

func scanRows(rows pgx.Rows) ([]fwdRow, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (fwdRow, error) {
		var f fwdRow
		err := r.Scan(&f.Address, &f.AccountID, &f.Acct, &f.Status, &f.ExpiresAt)
		return f, err
	})
}

// forAccount lists the account's addresses, the active one first.
func (s *store) forAccount(ctx context.Context, accountID string) ([]fwdRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+fwdCols+` FROM forwards WHERE account_id = $1 ORDER BY status, address`, accountID)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

func (s *store) byAddress(ctx context.Context, address string) (fwdRow, bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+fwdCols+` FROM forwards WHERE address = $1`, address)
	if err != nil {
		return fwdRow{}, false, err
	}
	list, err := scanRows(rows)
	if err != nil || len(list) == 0 {
		return fwdRow{}, false, err
	}
	return list[0], true, nil
}

// accounts lists every account that has an address.
func (s *store) accounts(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT account_id FROM forwards ORDER BY account_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var errTaken = errors.New("address or account already has a row")

// insertActive claims the address for the account. The primary key and the
// one-active-per-account index make two concurrent claims fail cleanly.
func (s *store) insertActive(ctx context.Context, address, accountID, acct string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO forwards (address, account_id, acct, status) VALUES ($1, $2, $3, 'active')`,
		address, accountID, acct)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return errTaken
	}
	return err
}

func (s *store) markLegacy(ctx context.Context, address, accountID string, until time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE forwards SET status = 'legacy', expires_at = $3, updated_at = now()
		WHERE address = $1 AND account_id = $2 AND status = 'active'`, address, accountID, until)
	return err
}

func (s *store) remove(ctx context.Context, address, accountID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM forwards WHERE address = $1 AND account_id = $2`, address, accountID)
	return err
}

// lease takes the named job for d, if no one else holds it.
func (s *store) lease(ctx context.Context, name string, d time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE jobs SET locked_until = now() + make_interval(secs => $2)
		WHERE name = $1 AND locked_until < now()`, name, d.Seconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// release ends the lease and records the run.
func (s *store) release(ctx context.Context, name string) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET locked_until = 'epoch', last_run = now() WHERE name = $1`, name)
	return err
}

// auditEntry is one line of the log. Never the person's e-mail or tokens.
type auditEntry struct {
	AccountID string
	Acct      string
	Address   string
	Event     string // on, off, refused, removed, renamed, target, expired, conflict, missing
	Detail    string
}

func (s *store) audit(ctx context.Context, e auditEntry) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_log (account_id, acct, address, event, detail) VALUES ($1, $2, $3, $4, $5)`,
		auditText(e.AccountID), auditText(e.Acct), auditText(e.Address), auditText(e.Event), auditText(e.Detail))
	return err
}

const maxAuditField = 200

// auditText drops control characters and bounds the length of a log field.
func auditText(v string) string {
	var b strings.Builder
	n := 0
	for _, r := range v {
		if unicode.IsControl(r) || r == utf8.RuneError {
			continue
		}
		if n == maxAuditField {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
