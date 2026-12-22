# Changelog

All notable changes to encaminha. Versions follow [SemVer](https://semver.org/); images are
published as `registry.gutocarvalho.net/images/encaminha:<version>-<build>`.

## 0.3.0 — 2026-12-22

- `/livez` and `/readyz`, for Kubernetes: the first says the process answers, the second that it can take requests (its database answers and it is not stopping).
- On a stop or an update, the app first says it is leaving, so no new request reaches it.
- `/metrics` for Prometheus, on a port of its own: `ENCAMINHA_METRICS_LISTEN` (e.g. `:9090`), off by default.
- The log is one JSON object per line, plain text on a terminal.

## 0.2.0 — 2026-11-08

- **The bolha.io look**, from `open/gcn/ui` (`assets/style.css`, a synced copy, and `VISUAL.md`), like numeros, atualiza and id: light and dark from the system, system fonts, a header with the bubble, "Your e-mail **@bolha.us**" as the heading, rules and steps in cards, the activation in a highlighted card, the criteria with ✓/✗ in the shared colours, pill buttons and the footer "version · source code · part of bolha.io". The IBM Plex webfonts and the artefatos stylesheet are gone; nothing changes in how the forward works.

## 0.1.2 — 2026-11-08

- The container health check now works when `ENCAMINHA_LISTEN` names a host, such as `0.0.0.0:8080` or `[::]:8080`; before, only the `:8080` form passed.

## 0.1.1 — 2026-11-07

Fixes from the security review before the first release.

- Turning on, turning off and the reconciliation now take a per-account lock in the database, so they never interleave for one account on any replica.
- When the mail server fails in a way that doesn't say whether the address was created (a timeout), the app asks it what happened and keeps tracking the address instead of losing it.
- The reconciliation also looks on the mail server for forwards it created but lost track of: it adopts the account's own address back and removes the rest, so no forward outlives its account.
- Going back to the old username during the grace period makes the old address active again.
- The account page no longer shows an address that someone else changed on the mail server as yours.
- A limit on account page views per account, so reloading in a loop can't use up the service token's rate limit.
- The reconciliation stops if too many accounts look deleted in one run (more likely a proxy answering for the instance than real deletions).
- Stricter destination e-mails: subdomains of the forwarding domain and unusual characters are refused.
- `Strict-Transport-Security` and `Permissions-Policy` headers; tests run with the race detector in CI.

## 0.1.0 — 2026-11-07

First version.

- An e-mail address `username@domain` for the accounts of a Mastodon instance, forwarding to the account's e-mail.
- Sign-in with the instance's OAuth; the person's token is revoked as soon as the account is known.
- The criteria are on the home page and come from the configuration: account age, a profile picture that isn't the default, a bio, profile metadata, followers and posts. They are checked only when the forward is turned on.
- The page shows each criterion and what is missing, then asks to confirm the destination e-mail before turning the forward on.
- An address that already exists on the mail server, in any form, is never replaced; reserved role addresses are never given out.
- Turning the forward off removes the address at once.
- A reconciliation every 6 hours: the forward follows the account's e-mail, ends when the account is suspended, limited, disabled or deleted, and follows a new username while the old address keeps delivering for 30 days.
- Mail servers are modules ("backends"); the first is Poste.io. Each backend passes the same contract tests.
- Pages in Portuguese and English; release notes at `/release-notes`.
