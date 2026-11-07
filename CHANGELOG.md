# Changelog

All notable changes to encaminha. Versions follow [SemVer](https://semver.org/); images are
published as `registry.gutocarvalho.net/images/encaminha:<version>-<build>`.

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
