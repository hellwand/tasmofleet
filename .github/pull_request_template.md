Fixes #

## What and why

<!-- One topic per PR. What changes, and why it matters. -->

## Tests

<!-- Which tests cover this, and why they fail without the change (the CI "revert check" proves it). Docs-only: write "docs only".
     A pure refactor or a feature where nothing should fail without the change: a line "revert-check: skip - <reason>" opts out. -->

## Checklist

- [ ] `make check` passes locally, or `required` is green in CI (UI changes: `make e2e-core BASE=origin/main` plus the specs that cover the changed pages)
- [ ] changelog fragment `changes/unreleased/<issue>-<slug>.md` (outside contributors: `(#N, thanks @handle)`), or `changelog: skip - <reason>` for no user-visible change
- [ ] UI changes are listed below, with the reason

## UI changes

<!-- Visible differences and why, or "none". -->
