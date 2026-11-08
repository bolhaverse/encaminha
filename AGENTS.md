# AGENTS.md

Notes for coding agents (and people) changing encaminha. The README says what the app does, how
to configure it and how to write a backend; this file says how to change it without breaking the
promises the README makes.

## What it is

One Go binary, no JavaScript. A person signs in with their Mastodon account (OAuth, scope
`profile`, token revoked at once); if the account meets the configured criteria, the app creates
`username@domain` on a mail server as a **forward-only** address to the account's e-mail. A
reconciliation (every 6h, one replica at a time) keeps forwards in line with the accounts.
State: PostgreSQL (`schema.sql`: who owns which address, audit log, lease). The target e-mail
lives only on the mail server.

## Commands

```sh
gofmt -l .            # must print nothing
go vet ./...
go test ./...         # without ENCAMINHA_TEST_DB_HOST the flow tests skip themselves
```

With a database (what CI runs). The tests **delete every row of `forwards`**, so they refuse a
database whose name does not end in `_test` (`mustBeTestDB` in `harness_test.go`). Use a port of
your own and chain with `&&`; no `psql` is needed on the host:

```sh
P=55621   # any free port
docker run -d --name encaminha-pg-$P -p $P:5432 -e POSTGRES_PASSWORD=admin postgres:17-alpine &&
  until docker exec encaminha-pg-$P pg_isready -U postgres -q; do sleep 1; done &&
  docker exec encaminha-pg-$P psql -q -U postgres -c "CREATE ROLE encaminha LOGIN PASSWORD 'encaminha'" -c "CREATE DATABASE encaminha_test" &&
  docker exec -i encaminha-pg-$P psql -q -U postgres -d encaminha_test -v ON_ERROR_STOP=1 < schema.sql &&
  ENCAMINHA_TEST_DB_HOST=127.0.0.1 ENCAMINHA_TEST_DB_PORT=$P go test -p 1 -race ./...
docker rm -f encaminha-pg-$P
```

The schema is applied as `postgres` and the tests connect as `encaminha` with only the grants at
the end of `schema.sql`, so a query that needs more privilege fails in the tests too.
Test variables: `ENCAMINHA_TEST_DB_HOST`, `_PORT` (5432), `_NAME` (encaminha_test); user and
password are fixed (`encaminha`/`encaminha`). `ENCAMINHA_POSTEIO_LIVE=1` (+ the Poste.io
variables) runs `TestLive` against a real server: it creates and removes one address, so only
on a server you own (see the README).

To look at a page: the flow tests fetch real HTML through `h.page(b, "/?lang=en")`; print `body`
with `t.Log` in the test you are changing and run it with `-v -run TestName`.

## Map

| File | What |
|---|---|
| `main.go` | config from env (`loadConfig`, `defaultReserved`, `_FILE` secrets), HTTP server timeouts, `-reconcile`, `-healthcheck` |
| `server.go` | routes, cookies, sign-in (`handleLogin`, `handleCallback`), `postSession` (origin + CSRF), `allow` (limits), `securityHeaders`/`csp` |
| `service.go` | `status` (the account page), `activate`, `deactivate`, `availability`, `give`/`claim`/`create` |
| `reconcile.go` | `reconcile`, `sweep` (forwards found on the mail server), the brake on mass removals |
| `rules.go` | `criteria.evaluate`, `blocked`, `config.address`, `targetProblem`, `ref` (`encaminha:<id>`) |
| `store.go` | queries; `locked` (per-account advisory lock), `lease`, `audit`/`auditEntry` |
| `mastodon.go` | the instance: OAuth, `verify_credentials`, revoke, admin accounts API (bodies capped) |
| `crypto.go` | `sealer`: AES-GCM cookies bound to the cookie name, `emailTag` (HMAC) |
| `i18n.go` | every text, in `pt-BR` and `en`; `templates/` the pages; `assets/` CSS and fonts |
| `backend/` | the `Backend` contract, `CheckAddress`/`CheckForward`/`CheckTarget`; `backend/backendtest` the shared contract tests |
| `backends/posteio`, `backends/memory` | the Poste.io backend and the in-memory one (dev and tests; left out of the image with `-tags no_memory`); `backends/all` compiles them in |
| `version.go`, `internal/relnotes` | `VERSION` + build → version, `CHANGELOG.md` → `/release-notes` |

Tests: `harness_test.go` (`newHarness`: fake Mastodon `fakeMastodon`, memory backend, real
PostgreSQL, the app over TLS; `eligible()` is an account that meets every criterion),
`flow_test.go` (sign-in, forms, turning on/off, criteria, never touching what isn't ours),
`reconcile_test.go`, `review_test.go` (regressions from the security review),
`unit_test.go` (criteria, addresses, cookies, translations, config, changelog, templates),
`backends/*/..._test.go` (the contract on each backend; `backends/posteio` has a fake Poste.io).

## Rules that must hold

The mail server credential can touch every address of the server. A change that weakens one of
these is a bug, even if a test does not catch it yet.

1. **Never replace, never remove what isn't ours.** `Create` returns `ErrExists` for anything
   that exists (mailbox, alias, forward); `Delete` only removes a forward-only address whose ref
   is `encaminha:<account id>`, else `ErrNotOurs`. Every backend calls `backend.CheckAddress`
   (only the configured domain) before any call. Guarded by `backendtest.Run`,
   `TestNoCallOutsideDomain`, `TestOnlyBoxPaths`, `TestAddressThatExistsIsNeverTouched`,
   `TestSweepLeavesOthersAlone`, `TestStatusHidesAForwardThatIsNoLongerOurs`.
2. **Only to the e-mail the person confirmed.** The form carries `emailTag(id, email)`;
   `activate` refuses when it no longer matches (`TestEmailChangedBeforeConfirming`). Targets
   pass `targetProblem` (no loops to the domain or its subdomains, no blocked domains, plain
   characters): `TestReservedAndBadTargets`, `TestStrictTargets`.
3. **Owner is the account id, never the username.** Reserved addresses (`defaultReserved` +
   `ENCAMINHA_RESERVED`) are never given out; another account's address, even in its rename
   grace period, is `taken` (`TestRenameToATakenAddress`, `TestReconcileFollowsARename`).
4. **One account's changes never interleave.** On, off and the reconciliation of an account run
   inside `store.locked` (transaction-level advisory lock, works behind pgbouncer); one replica
   reconciles at a time (`lease`). Guarded by `TestConcurrentActivation`, `TestOnOffStorm`,
   `TestReconcileLease`. A clear mail-server failure undoes the claim; an unknown outcome keeps
   the row (`TestBackendFailureLeavesNoClaim`, `TestUncertainCreateKeepsTheRow`,
   `TestCreateThatTimedOutButWorked`).
5. **The reconciliation removes only on evidence.** A 5xx, timeout, 429 or a non-Mastodon 404
   changes nothing (`TestReconcileTransientErrorsKeepEverything`); more than
   `max(5, accounts/5)` gone in one run stops it (`TestGoneBrake`). Criteria are never
   re-checked once on (`TestReconcileKeepsForwardWhenCriteriaRegress`); `blocked` is
   (`TestReconcileRemovesInactiveAccounts`).
6. **Sign-in and forms.** PKCE + sealed `state` cookie, the person's token revoked
   (`TestCallbackChecks`, `TestTurnOnAndOff`). State changes are `POST` only, with the
   session's CSRF token, `Sec-Fetch-Site`/`Origin` checks before reading the body, a 16 KiB body
   cap (`TestFormsNeedSessionAndCSRF`). Limits per account: `actionLimit`/`viewLimit` in
   `server.go` (`TestActionLimit`, `TestViewLimit`).
7. **No e-mail in the database.** `forwards` and `audit_log` hold ids, usernames and addresses,
   never the person's e-mail, tokens or IPs (`TestAuditLogHasNoEmail`). Don't add an e-mail column.
8. **No inline script or style.** CSP in `server.go` (`default-src 'none'`, `script-src 'self'`,
   `style-src 'self'`); CSS goes in `assets/encaminha.css` (`TestNoInlineScriptOrStyle`,
   `TestHeaders`). An edge may inject a same-origin script; `'self'` covers it.
9. **Both languages.** Every key in `translations` exists in `pt-BR` and `en` with the same
   placeholders (`TestTranslationsMatch`); pages are checked in both (`TestHomeListsTheCriteria`).
10. **The only outbound calls** go to `ENCAMINHA_INSTANCE` and the backend URL, both from config,
    with client timeouts and capped bodies; ids in paths are `url.PathEscape`d. Don't build a URL
    from anything the person sends.

## The usual change: a new criterion (or a new backend)

0. **Check it is not there already.** The criteria are `age`, `avatar`, `bio`, `fields`,
   `followers`, `posts` (`criteria` in `rules.go`); grep `i18n.go` for the label. For a backend,
   list `backends/`.
1. Field in `criteria`, its env var in `loadConfig` (`intEnv`/`boolEnv` with bounds), a default
   in `TestConfig`, the line in `.env.example` and the README table.
2. The check in `criteria.evaluate`, from what `adminAccount` already has (one admin API call per
   page view; don't add calls).
3. Labels in `server.go` `rules` and `items`, texts in both languages in `i18n.go`.
4. Cases in `TestCriteria` (met, not met, the boundary) and the home page text in
   `TestHomeListsTheCriteria` (both languages).
5. A new backend: follow "Writing a backend" in the README; it must pass `backendtest.Run`
   against a fake of the server, plus a test that it never calls outside the domain.
6. `gofmt`, `go vet`, the tests with a database.

## Releasing

- `VERSION` holds `X.Y.Z`; CI adds the pipeline number (`X.Y.Z-BUILD`), a local build is `X.Y.Z-dev`.
- Every version needs its `CHANGELOG.md` entry (`TestChangelog`); it is also `/release-notes`,
  so write it for the people who use the site.
- A schema change says so in the changelog: installs must re-run `schema.sql` as the owner.
- Code, comments, commits and the README in English. Small commits with a message that says why.

## Security checks

CI runs gofmt, vet, the tests with `-race` against PostgreSQL 17, govulncheck, and the shared
scanners (gitleaks, trivy blocking; semgrep, gosec, hadolint, yamllint, poutine informative).
Before a release that touches the backend calls, `activate`, the reconciliation or the forms,
review the change for what scanners do not see: can it replace or remove an address that isn't
the account's own, or forward to an e-mail the person did not confirm?
