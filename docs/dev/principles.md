# Principles: no compatibility shims, product principles

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

## No backward-compatibility shims

tasmofleet has no stable external API before 1.0 (maintainer's rule).
Don't add or keep compatibility layers: no redirects for moved routes, no deprecated
config/env aliases, no old CLI command names, no API compat layers. Breaking changes are
fine. Record each one in a changelog fragment (section Breaking, `changes/unreleased/`, then the release).
**The only exception is user data:** migrations stay append-only, and the live database
must upgrade cleanly.

**One dated exception, a route a person has saved (#1457):** `/policy/templates` and everything below it answers
308 to the same path below `/devices/templates`, query kept (`redirectOldTemplates` in `internal/web/gputemplates.go`).
Bookmarks and a form left open in a browser would otherwise end on a 404 page. It is one handler, it is removed in
0.60.0 together with its test (`TestOldPolicyTemplatesAddressesRedirectAndKeepEveryGuard`), and it is no precedent: a
moved route without a saved address (a button, a page nobody bookmarks) still gets no redirect.

## Product principles (details in spec §1.1a)

- **Minimal mandatory configuration**: environment = bootstrap only. Every other setting
  (SSO included) is live in the UI and stored in the database; env values lock their
  field. New settings get a UI/DB setting, not a new environment variable.
- **Proportionate security (home-lab tool)**: keep the basics (CSRF, authz, no secrets in
  logs/HTML, chip-family guard, secrets only to their bound target). Step-up only for
  local account management, auth/SSO settings, settings that decide where a secret goes (the firmware builder
  address `BUILDER_URL`), Reset settings and the snapshot download: the `StepUpAlways` fields in
  `internal/sysconfig/fields.go`, `sysconfig.Service.Reset`, `internal/web/snapshots.go`. Not for restore or import
  (2026-10-20). Reviews: fix High/Medium,
  document Low/Info as residual risk, no review loops.
