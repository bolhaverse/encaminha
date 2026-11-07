-- Run once as the database owner, not as the app user. See README.md.
-- The app can't alter its own schema, and can't rewrite the audit log.

-- The addresses this app created. The mail server holds the target; this
-- table holds who owns each address. One active address per account; after
-- a rename, the old address stays as "legacy" until expires_at.
CREATE TABLE IF NOT EXISTS forwards (
  address    text PRIMARY KEY,
  account_id text NOT NULL,
  acct       text NOT NULL,
  status     text NOT NULL CHECK (status IN ('active', 'legacy')),
  expires_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((status = 'legacy') = (expires_at IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS forwards_one_active ON forwards (account_id) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS forwards_account ON forwards (account_id);

-- What happened, and why. Never e-mail addresses of the person or tokens.
CREATE TABLE IF NOT EXISTS audit_log (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at         timestamptz NOT NULL DEFAULT now(),
  account_id text NOT NULL,
  acct       text NOT NULL DEFAULT '',
  address    text NOT NULL DEFAULT '',
  event      text NOT NULL,
  detail     text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_log_account_at ON audit_log (account_id, at DESC);

-- A lease, so that one replica runs the reconciliation at a time. A row lock
-- or an advisory lock wouldn't survive pgbouncer in transaction mode.
CREATE TABLE IF NOT EXISTS jobs (
  name         text PRIMARY KEY,
  locked_until timestamptz NOT NULL DEFAULT 'epoch',
  last_run     timestamptz
);
INSERT INTO jobs (name) VALUES ('reconcile') ON CONFLICT DO NOTHING;

-- Replace encaminha with your app user if it has another name.
GRANT SELECT, INSERT, UPDATE, DELETE ON forwards TO encaminha;
GRANT SELECT, INSERT ON audit_log TO encaminha;
GRANT SELECT, UPDATE ON jobs TO encaminha;
