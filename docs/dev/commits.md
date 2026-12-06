# Commits and migrations

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

- Commits are signed; `main` requires signed commits for everyone, admins included (ruleset
  `main: CI must be green (no bypass)`, see [pull-requests](pull-requests.md)). **Never** disable signing
  (`--no-gpg-sign`, `-c commit.gpgsign=false`). If signing fails, stop and report it.
- Write the message with a quoted heredoc, never `-m "..."` with backticks or `$(...)`:

  ```sh
  git commit -F - <<'EOF'
  fwselect: refuse safeboot images in Guard

  Body in English: what and why.

  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  EOF
  ```

- Trailer `Co-Authored-By: Claude <Model> <noreply@anthropic.com>` on AI-authored commits, naming the
  model that actually wrote the change (e.g. `Claude Sonnet 5.5` for a Sonnet subagent).
  No session links or other URLs to chat sessions.
- Commit only your own files. `make check` must pass before each commit (agent builders in the coordinator's build workflow
  run the fast gates instead, see [testing](testing.md)).
- Repository: `https://github.com/hellwand/tasmofleet` (HTTPS remotes).
- No secrets in the repository, not even in tests: use obviously fake values.
- **Migrations are append-only since tag v0.0.1.** Never edit a merged file in
  `internal/store/migrations/`; add `NNNN_name.sql`. `make migration-append-only` (part of `make check`, job
  `migrations` in `pr.yml`, tag job `guards`) fails when a file that exists at the newest `vX.Y.Z` tag in the branch's
  history is modified, renamed or deleted, uncommitted edits included. It needs the tags and fails without them (CI:
  `fetch-depth: 0`; locally `git fetch --tags`). The guard enforces the rule only for files that exist at the newest
  release tag; a file merged after it and not yet released is just as final, but only convention protects it. (0001 was amended before the first tag;
  dev/test databases created before that must be recreated.)
