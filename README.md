# encaminha

An e-mail address for the people of a Mastodon instance. Once an account meets a few criteria, `username@instance-domain` forwards to the e-mail of the account. It runs at `encaminha.bolha.us` for `bolha.us`, where `fulano@bolha.us` forwards to Fulano's e-mail.

*Encaminha* is Portuguese for "forwards".

- Sign in with the instance account (OAuth); the app keeps no token of the person
- The criteria are on the home page, in Portuguese and English, and come from the configuration: account age, a profile picture that isn't the default, a bio, profile metadata, followers and posts
- The account page shows each criterion and what is missing ("36 posts to go", "the account turns 90 days old on 2026-12-14")
- Before turning it on, the person confirms the destination e-mail
- An address that already exists on the mail server, in any form (mailbox, alias, someone else's forward), is never replaced; role addresses (`postmaster`, `abuse`, `admin`…) are never given out
- Turning it off removes the address at once
- A reconciliation keeps forwards in line with accounts: it follows a new e-mail, ends the forward of a suspended, limited, disabled or deleted account, and follows a renamed account while the old address keeps delivering for 30 days
- Mail servers are modules ("backends"). The first is [Poste.io](https://poste.io); writing another is a single Go file plus the shared contract tests

## Contents

- [Testing and security](#testing-and-security)
- [Architecture](#architecture)
- [Criteria and rules](#criteria-and-rules)
- [Configuration](#configuration)
- [Setting up the instance side](#setting-up-the-instance-side)
- [Backends](#backends)
- [Database](#database)
- [Security notes](#security-notes)
- [Versions](#versions)
- [Deploy notes](#deploy-notes)
- [Development](#development)
- [License](#license)
- [Bot account](#bot-account)

## Testing and security

This app creates addresses on a mail server with an admin credential, so it is tested against the cases that would hurt: replacing an address that isn't its own, removing one, or forwarding to an e-mail the person didn't confirm. What is done today (2026-11-07):

**Every pipeline.** GitLab CI ([`.gitlab-ci.yml`](.gitlab-ci.yml), plus the shared security stage from `open/base/ci-templates`, file `security.yml`) runs on every push. The test job runs on every pipeline; the security stage on every merge request and every push to `main`; the image is built and published only from `main`.

- Blocking (the pipeline fails and no image is published):
  - `go vet`, a `gofmt` check, and the full test suite against a real PostgreSQL 17;
  - `govulncheck`: known vulnerabilities in Go code paths this app actually reaches;
  - `gitleaks`: secrets committed to the repository;
  - `trivy`: critical vulnerabilities that have a fix, secrets and misconfigurations in the repository.
- Informative (reported, not blocking): `semgrep`, `gosec`, `hadolint` (Dockerfile), `yamllint`, and `poutine` (security of the CI pipeline itself).

**The test suite.** The flow tests run the real HTTP handlers end to end against a fake Mastodon server, the in-memory backend and PostgreSQL. CI runs them with the race detector (`go test -race`).

- the sign-in: PKCE, a forged or replayed `state`, a callback without a sign-in started in that browser, access denied on the instance, and that the person's token is revoked;
- forms: CSRF token, `Sec-Fetch-Site` and `Origin` checks, no session, sign-out, `GET` changes nothing, a limit on actions per account;
- concurrency and failures: turning on and off at once while the reconciliation runs (the mail server and the database must agree at the end), a create that timed out after the mail server did it, a create whose outcome is unknown (the address stays tracked and can be turned off);
- turning on: the criteria (each one, the boundaries, HTML-only bios and fields), blocked accounts (suspended, disabled, limited, unapproved, unconfirmed, remote), reserved addresses, targets that loop back to the domain or to a refused domain, an e-mail that changed between the page and the click, eight requests at once, and a mail server failure that must not leave the address claimed;
- never touching what isn't ours: an existing mailbox, an unmarked alias, another account's forward, another account's old address in its grace period;
- the reconciliation: new e-mail, inactive and deleted accounts, criteria that regress (the forward stays), a rename and the end of its grace period, a rename to an address that is taken, addresses an admin removed or changed, forwards found on the mail server with no record here (adopted when they are the account's own address, removed otherwise, others' addresses left alone), going back to the old username during the grace period, the brake on mass removals, failures of the instance (nothing is removed on a 5xx or on a 404 that isn't Mastodon's own), and the lease that keeps two replicas from running it at once;
- the backend contract (`backend/backendtest`), run on every backend: missing addresses, creating never replaces a forward or a mailbox, deleting never touches a mailbox or someone else's forward, only the configured domain is reachable, bad input (no owner, header injection, loops, upper case, odd characters) creates nothing. The Poste.io backend also runs it against a fake Poste.io built from the real server's answers, checks that it only calls the box endpoints and nothing outside the domain, and has a live test against a real server (`TestLive`, opt-in), run before the first release;
- configuration validation, cookie encryption (tampering, another key, a value moved to another cookie), the translations (same keys and placeholders in both languages) and the release notes.

**Reviews.** Before the first release, an independent security code review against OWASP ASVS, focused on the mail server credential, the confirmation of the destination e-mail, the forms and races between replicas. It found nothing critical or high; its medium and low findings (forwards that could be left untracked after a timeout or a race, a status page trusting a box it doesn't own, a rename back getting stuck, unlimited page views, no brake on mass removals, loose destination checks, missing headers) were fixed in 0.1.1, each with a regression test (`review_test.go`). These are what we checked; they are not an outside audit and don't certify anything.

**Reporting a vulnerability.** Write to contato@gutocarvalho.net. Please don't open a public issue for it.

## Architecture

**Why it exists.** A community on Mastodon has a domain, and people like having an address in it. Giving everyone a mailbox means storage, passwords, spam and support. A forward is lighter: the address only receives and passes everything to the e-mail the person already reads. Making it a benefit of accounts that are already part of the community (old enough, with a profile, followers and posts) keeps it out of reach of spam accounts made to get an address.

**In plain words.**

1. the person opens `encaminha.bolha.us`, reads the criteria and signs in with the bolha.us account;
2. the app checks the account and shows what is done and what is missing;
3. when everything is done, it shows "mail sent to fulano@bolha.us will go to fulano@gmail.com: is this the right e-mail?";
4. on yes, it creates the forward on the mail server. The person can come back any time and turn it off.

**Components.**

```
             browser
                |
        encaminha.bolha.us  (this app, 2 stateless replicas)
         |        |      \
         |        |       +--> PostgreSQL   which address belongs to which account;
         |        |                         audit log (no e-mails); reconciliation lease
         |        |
         |        +--> mail server (backend, here Poste.io admin API)
         |              forward-only addresses, marked with the owner
         |              "encaminha:<account id>"; the target e-mail lives only here
         |
         +--> bolha.us (Mastodon)
               - OAuth: the person signs in, the app learns the account id
                 (the token is revoked right away)
               - admin API (service token, read-only): e-mail, status
                 and the public profile used by the criteria
```

- The owner of an address is the account **id**, which never changes, not the username.
- The session and the sign-in state live in the browser, in cookies encrypted and authenticated with AES-GCM (`__Host-` prefix, `Secure`, `HttpOnly`, `SameSite=Lax`), so replicas need no shared memory.
- The confirmation form carries a tag of the e-mail shown on the page (an HMAC of the account id and the e-mail). If the account's e-mail changes before the click, nothing is created and the page shows the new one.
- Every change for one account (turning on or off, the reconciliation) runs under a per-account lock in PostgreSQL (a transaction-level advisory lock, which works behind pgbouncer), so replicas never interleave.
- Creating an address: claim it in the database (a unique key per address and one active address per account), check the mail server, create it there. If the mail server clearly failed, the claim is undone; if the outcome is unknown (a timeout), the app asks the mail server and keeps tracking the address.
- At bolha, the app runs in Kubernetes behind the same edge as the other services (nginx, BunkerWeb, Anubis on the pages).

## Criteria and rules

| Criterion | Setting | Default | Checked on |
|---|---|---|---|
| Account age, in days | `ENCAMINHA_MIN_AGE_DAYS` | 90 | `created_at` |
| A profile picture that isn't the instance default | `ENCAMINHA_REQUIRE_AVATAR` | true | `avatar` doesn't end in `/avatars/original/missing.png` |
| A bio | `ENCAMINHA_REQUIRE_BIO` | true | the bio's visible text |
| Profile metadata with a name and a value | `ENCAMINHA_MIN_FIELDS` | 1 | `fields` |
| Followers | `ENCAMINHA_MIN_FOLLOWERS` | 10 | `followers_count` |
| Posts | `ENCAMINHA_MIN_POSTS` | 37 | `statuses_count` |

Set a number to 0, or a requirement to false, to turn it off. The home page lists only what is on.

The criteria are checked **only when the forward is turned on**. Once on, it stays on until the person turns it off or the account stops being active. Turning it off and on again checks them again.

Besides the criteria, the account must be local, approved, with a confirmed e-mail, and not suspended, disabled or limited (silenced). These are checked at every reconciliation: when one stops being true, the forward is removed.

The address is the username in lower case. It is refused when it is reserved (the built-in role addresses plus `ENCAMINHA_RESERVED`), when the mail server already has it in any form, or when another account holds it (for example, during the grace period after a rename). The target is refused when it is in the mail domain itself or in `ENCAMINHA_BLOCKED_TARGET_DOMAINS` (put the other domains of the same mail server there, to avoid loops).

### Reconciliation

Every 6 hours (`ENCAMINHA_RECONCILE_EVERY`; `0` turns it off), one replica (a lease in the database) first lists the forwards on the mail server marked `encaminha:<id>` that have no record here (backends that can list), and records them; then it goes through the accounts that have an address, one admin API call each, half a second apart, each under the account's lock:

| Situation | What happens |
|---|---|
| The account's e-mail changed | The forward is removed and created again with the new e-mail |
| The account is suspended, disabled, limited, unapproved, or deleted | Its addresses are removed |
| The username changed | The old address keeps delivering for `ENCAMINHA_RENAME_GRACE` (30 days), and a new one is created if it is free |
| An old address is past its grace period | It is removed |
| An admin removed the address on the mail server, or turned it into something else | The app forgets it and doesn't touch the mail server |
| The instance fails (5xx, timeout, 429, a 404 that isn't Mastodon's own) | Nothing changes for that account; on a 429 the run stops |
| A forward marked as ours has no record here (a lost database, a timeout) | It is adopted if it is the account's own address, removed otherwise |
| The account went back to its old username during the grace period | The old address is active again |
| More than 5 accounts (or a fifth of them) look deleted in one run | The run stops without removing more: more likely a proxy answering for the instance |
| The account no longer meets a criterion | Nothing: criteria only apply when turning on |

`encaminha -reconcile` runs it once and prints the report.

## Configuration

All configuration is in environment variables. See `.env.example`.

| Variable | Required | Default | What |
|---|---|---|---|
| `ENCAMINHA_URL` | yes | | `https://encaminha.bolha.us`. https, no path |
| `ENCAMINHA_INSTANCE` | yes | | `https://bolha.us` |
| `ENCAMINHA_DOMAIN` | no | the instance's host | Mail domain of the addresses |
| `ENCAMINHA_MASTODON_CLIENT_ID`, `ENCAMINHA_MASTODON_CLIENT_SECRET` | yes | | The OAuth app on the instance |
| `ENCAMINHA_MASTODON_ADMIN_TOKEN` | yes | | Service account token with only `admin:read:accounts` |
| `ENCAMINHA_SESSION_KEY` | yes | | At least 32 random bytes in base64 (`openssl rand -base64 32`). Changing it signs everyone out |
| `ENCAMINHA_BACKEND` | yes | | `posteio` (or another compiled-in backend) |
| `ENCAMINHA_<BACKEND>_*` | | | The backend's own settings, see [Backends](#backends) |
| `ENCAMINHA_DB_HOST`, `ENCAMINHA_DB_PASSWORD` | yes | | PostgreSQL |
| `ENCAMINHA_DB_PORT`, `ENCAMINHA_DB_USER`, `ENCAMINHA_DB_NAME`, `ENCAMINHA_DB_SSLMODE` | no | `5432`, `encaminha`, `encaminha`, `require` | Set `disable` only on a trusted local network |
| Criteria | no | see above | `ENCAMINHA_MIN_AGE_DAYS`, `ENCAMINHA_REQUIRE_AVATAR`, `ENCAMINHA_REQUIRE_BIO`, `ENCAMINHA_MIN_FIELDS`, `ENCAMINHA_MIN_FOLLOWERS`, `ENCAMINHA_MIN_POSTS` |
| `ENCAMINHA_RESERVED` | no | | More addresses never given out, comma separated |
| `ENCAMINHA_BLOCKED_TARGET_DOMAINS` | no | | Target domains refused, comma separated |
| `ENCAMINHA_RECONCILE_EVERY` | no | `6h` | `0` turns it off; at least `10m` |
| `ENCAMINHA_RENAME_GRACE` | no | `720h` | How long an old address keeps delivering after a rename; `0` removes it at once |
| `ENCAMINHA_LISTEN` | no | `:8080` | |
| `ENCAMINHA_METRICS_LISTEN` | no | off | Where `/metrics` (Prometheus) listens, like `:9090`: a port of its own, with no sign-in. Never publish it. |
| `ENCAMINHA_LANG` | no | `pt-BR` | Page language when the browser doesn't say (`pt-BR` or `en`) |
| `ENCAMINHA_TIMEZONE` | no | `America/Sao_Paulo` | For the dates shown on the pages |

Secrets also accept a `_FILE` suffix (`ENCAMINHA_MASTODON_ADMIN_TOKEN_FILE`, …) with the path of a file that holds them.

## Setting up the instance side

### OAuth application

The app the person signs in through. Its only scope is `profile`: it reads who the person is and nothing else.

```sh
curl -F client_name=encaminha.bolha.us \
  -F scopes=profile \
  -F redirect_uris=https://encaminha.bolha.us/callback \
  -F website=https://encaminha.bolha.us \
  https://bolha.us/api/v1/apps
```

Put `client_id` and `client_secret` in `ENCAMINHA_MASTODON_CLIENT_ID` and `ENCAMINHA_MASTODON_CLIENT_SECRET`. The `profile` scope with `verify_credentials` needs Mastodon 4.3 or later.

### Service account

The app reads the e-mail, the status and the profile with the admin API. Create a dedicated account (at bolha, `encaminha`, marked as a bot), give it a role whose only permission is **Manage Users** (needed for `admin:read:accounts`), and create a token with only the `admin:read:accounts` scope: in Preferences, Development, New application, scope `admin:read:accounts`, then copy "Your access token". Put it in `ENCAMINHA_MASTODON_ADMIN_TOKEN`.

The token can read the e-mail of every account of the instance: keep it in a Secret, and don't give it any write scope. The app never writes to the instance.

## Backends

### Poste.io (`posteio`)

| Variable | What |
|---|---|
| `ENCAMINHA_POSTEIO_URL` | `https://mail.example.social`, no path |
| `ENCAMINHA_POSTEIO_USER` | An admin of Poste.io |
| `ENCAMINHA_POSTEIO_PASSWORD` | Its password (or `ENCAMINHA_POSTEIO_PASSWORD_FILE`) |

A forward is a "redirect only" box: `POST /admin/api/v1/boxes` with `redirectTo` and no password, with `referenceId` set to `encaminha:<account id>`. The backend only calls `GET`/`DELETE /admin/api/v1/boxes/{address}`, `POST /admin/api/v1/boxes` and, for the reconciliation, `GET /admin/api/v1/boxes?query=@<domain>` (paged).

The open source edition of Poste.io gives the API only to **super admins** (a domain admin gets 403), so this credential can reach every domain of the server. The backend refuses any address outside `ENCAMINHA_DOMAIN` before calling the API, and the contract tests check it. Keep the password in a Secret.

Poste.io can't change the target of a box (`PATCH` doesn't edit `redirectTo`), so a new e-mail is a delete and a create, a moment apart.

### Writing a backend

A backend is a Go package under `backends/` that implements `backend.Backend` and registers itself in `init`:

```go
package mymail

import "gitlab.gutocarvalho.net/open/bolha/encaminha/backend"

func init() {
	backend.Register("mymail", func(c backend.Config) (backend.Backend, error) {
		// c.Domain is the only domain you may touch.
		// c.Getenv("URL") reads ENCAMINHA_MYMAIL_URL.
		return &MyMail{...}, nil
	})
}

// Get(ctx, address) (backend.Forward, error)   ErrNotFound when nothing has that address
// Create(ctx, backend.Forward) error           ErrExists if the address exists in any form; never replace
// Delete(ctx, address, ref) error              only a forward-only address with that ref; ErrNotOurs otherwise
// List(ctx) ([]backend.Forward, error)         optional (backend.Lister): every forward-only address of the domain
```

Then:

1. Add `backends/all/mymail.go` with `//go:build !no_mymail` and a blank import of your package.
2. Call `backend.CheckAddress` (and `backend.CheckForward` in Create) before every call to the mail server.
3. Run the contract in your tests, with a fake of your mail server: `backendtest.Run(t, func(t *testing.T) backendtest.Setup {...})`. `Setup` asks for two helpers that plant a mailbox and an alias the app didn't make, so the contract can check they are never touched.
4. If the mail server can list addresses, implement `backend.Lister` too: the reconciliation then finds forwards the app lost track of.
5. If you can, add an opt-in test against a real server, like `TestLive` in `backends/posteio`.

Keep the mail server as the place that holds the target e-mail: the app's database doesn't store e-mails.

## Database

PostgreSQL holds which address belongs to which account (`forwards`), the audit log and the reconciliation lease. Apply the schema as the database owner; the app user can't change the schema and can only add to the audit log:

```sh
psql -U postgres -c "CREATE ROLE encaminha LOGIN PASSWORD 'change-me'" -c "CREATE DATABASE encaminha"
psql -U postgres -d encaminha -f schema.sql
```

It works behind pgbouncer in transaction mode (simple protocol, 4 connections per replica). The reconciliation lease is a row; the per-account lock is a transaction-level advisory lock, held while one account's change runs, which pgbouncer keeps on one server connection for that transaction.

If the database is lost, the forwards keep working on the mail server. When a person turns theirs on again, the app finds its own forward (same owner mark) and adopts it instead of refusing it.

### Audit log

`audit_log` has one row per event, with the account id, username, address and time: `on` (`adopted` when an existing forward of the account was taken over), `off`, `refused` (`reserved`, `taken`), `removed` (with the reason: `suspended`, `silenced`, `disabled`, `unapproved`, `gone`, `bad_target`…), `renamed`, `target` (the e-mail changed; the e-mails themselves are not logged), `expired`, `forgotten` (`missing`, `conflict`) and `found` (a forward marked as ours with no record, see the reconciliation). Never e-mail addresses of the person, tokens or IPs.

## Security notes

- The mail server credential is the sensitive part: every backend call checks the domain first, Create never replaces, Delete only removes forward-only addresses with the account's owner mark.
- The forward only goes to the e-mail the person saw and confirmed (the e-mail tag in the form).
- Forms are `POST` only, with the session's CSRF token; requests with `Sec-Fetch-Site` other than `same-origin` or an `Origin` other than `ENCAMINHA_URL` are refused before reading the body. Bodies are capped at 16 KiB.
- At most 10 on/off actions per account in 10 minutes and 30 views of the account page per minute, per replica, so a session can't churn the mail server or use up the service token's rate limit at the instance. Rate limiting by IP is expected at the edge.
- The reconciliation stops when too many accounts look deleted at once, and treats only Mastodon's own JSON 404 as "deleted".
- Destination e-mails: a plain address, outside the forwarding domain and its subdomains, with the usual characters only. Mastodon confirms e-mail changes, and unconfirmed accounts are refused.
- Strict CSP (`default-src 'none'`, no inline script or style), `frame-ancestors 'none'`, HSTS, `Permissions-Policy`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`.
- `ENCAMINHA_DB_SSLMODE=require` encrypts but doesn't check the server's certificate; use `verify-full` when the database has a certificate you can check (at bolha, pgbouncer is reached on the internal mesh without TLS).
- The session lasts an hour. Signing out removes the cookie; a copied cookie stays valid until it expires (there is no server-side session to revoke), and the CSRF token is still needed to act with it.

## Versions

Versions look like `X.Y.Z-BUILD`. `X.Y.Z` is in the `VERSION` file and follows SemVer, and `BUILD` is the GitLab pipeline number. A local build shows `X.Y.Z-dev`. The page footer shows the version.

What changed in each version is in [CHANGELOG.md](CHANGELOG.md), served as `/release-notes` and `/release-notes.json`. Add an entry when you bump `VERSION`: a test fails without it.

| Image tag | Moves? |
|---|---|
| `registry.gutocarvalho.net/images/encaminha:X.Y.Z-BUILD` | Never. Pin this one in production. |
| `X.Y.Z` | On each build of that version. |
| `latest` | On each build. |

## Deploy notes

- Run 2 or more replicas: there is no in-memory state besides the per-replica action limit.
- Put the Mastodon secrets, the admin token, the session key, the backend password and the database password in Secrets.
- PostgreSQL over TLS (`ENCAMINHA_DB_SSLMODE=require`, the default).
- The container listens on `:8080`, runs as nonroot on distroless, and has `/encaminha -healthcheck` for Docker. In k8s, probe `GET /healthz` (database only: a mail server outage doesn't restart the app).
- The image is built with `-tags no_memory`: the in-memory backend only exists in development builds.
- Serve it over HTTPS at `ENCAMINHA_URL`. The cookies are `Secure` with the `__Host-` prefix.

## Development

Changing the code, by hand or with a coding agent? Read [AGENTS.md](AGENTS.md) first: the
commands (with a throwaway test database), a map of the files and tests, and the rules a change
must keep (never replace or remove an address that isn't the account's own, only forward to the
confirmed e-mail, no e-mail in the database, no inline script, both languages), each with the
test that guards it. `CLAUDE.md` only points to it.

```sh
go vet ./... && gofmt -l .
go test ./...    # unit and backend tests; the flow tests skip without a database
```

The flow tests run against a fake Mastodon, the in-memory backend and a real PostgreSQL. They empty the `forwards` table, so they refuse a database whose name doesn't end in `_test` (`ENCAMINHA_TEST_DB_NAME`, default `encaminha_test`):

```sh
docker run -d --rm --name encaminha-pg -p 55433:5432 -e POSTGRES_PASSWORD=admin postgres:17-alpine
docker exec encaminha-pg psql -U postgres -c "CREATE ROLE encaminha LOGIN PASSWORD 'encaminha'" -c "CREATE DATABASE encaminha_test"
docker exec -i encaminha-pg psql -U postgres -d encaminha_test < schema.sql
ENCAMINHA_TEST_DB_HOST=127.0.0.1 ENCAMINHA_TEST_DB_PORT=55433 go test -p 1 -race ./...
docker rm -f encaminha-pg
```

Against a real Poste.io (creates and removes one random address):

```sh
ENCAMINHA_POSTEIO_LIVE=1 ENCAMINHA_POSTEIO_URL=https://mail.example.social \
ENCAMINHA_POSTEIO_USER=admin@example.social ENCAMINHA_POSTEIO_PASSWORD=... \
ENCAMINHA_DOMAIN=example.social go test ./backends/posteio -run Live -v
```

## License

MIT, see [LICENSE](LICENSE).

## Bot account

The app's account on bolha.us, @encaminha, is marked as a bot and uses [`docs/bot-avatar.png`](docs/bot-avatar.png) as its avatar, in the style of the other bolha.us bots.
