# Changelog fragments

Every user-visible change adds one file `changes/unreleased/<issue>-<slug>.md` instead of editing `CHANGELOG.md` (the issue number
prefix is a convention for ordering, not checked):

```markdown
---
section: Fixed
---
What changed, for users (#N, thanks @handle)
```

- `section` is one of "Upgrade notes: action may be required" (a note the admin must act on: What's new shows it as a
  warning at the top of the release), Upgrade notes (a migration, nothing to do: Details only), Added, Changed, Fixed, Removed, Breaking, Security.
- An optional `user: <one sentence>` line (no asterisk) is what What's new shows for the change: the assembler writes
  the line as `- **<user line>** <text>`. Without it What's new takes the first clause of the text.
- The body is the line exactly as it should read in the changelog; credits stay in the text. It must not start with `- `
  (the assembler adds the bullet). Several fragments per issue are fine. The file name uses lowercase letters, digits and
  dashes only and ends in `.md`; it only orders the lines (leading number first).
- A PR that touches any path outside the docs-only list of the job `changes` in `pr.yml` (the `case` pattern near its
  start) and has no fragment fails the `changelog fragment` check; `docs/*.md` user docs, `docs/security`, `docs/spec` and
  `.github` files count as code there. Nothing user-visible (dependency bump, CI only, docs)? Put
  `changelog: skip - <reason>` on a line of the PR body.
- The release commit runs `make changelog-assemble CL_VERSION=X.Y.Z NAME="Name" DATE=YYYY-MM-DD` (NAME optional for a
  patch, DATE defaults to today), which writes the version section and deletes the fragments.
