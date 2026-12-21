# Test tiers in CI

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

## Test tiers in CI (`.github/workflows/`)

One workflow per trigger. The file a run comes from is its tier; only `pr.yml` looks at the diff (docs-only,
SAFETY package, catalogue, image paths). Every gate runs through the Makefile.

| File                                                        | Trigger                                    | Runs                                                                                                                                                                                                                                  |
| ----------------------------------------------------------- | ------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `pr.yml`                                                    | `pull_request`                             | FAST: `changes`, `checks` (with diff coverage on SAFETY PRs and the revert check), link check, migration and release section guards, changelog fragment (all four always run and gate the merge), image build check (gates the merge), HA app image and firmware builder image (do not), **`required`**                  |
| `main.yml`                                                  | push to `main`                             | lint, unit and integration tests, build (no e2e; saves the Go caches), `:edge` image and (apart from it) HA app image and firmware builder `:edge`, then `ghcr-cleanup` and `cache-prune`                                                                          |
| `release.yml`                                               | tag `v*`                                   | `guards` (incl. green `required` + `main.yml` of the SHA) and `binaries` (native archives, #472), then `publish` (image), `builder-image` (the firmware builder image, after `publish` succeeded; nothing waits for it), `release` (with the archives), `pages`; no checks. Dispatch = dry run (guards and binaries)                 |
| `nightly.yml`                                               | cron 22:37 UTC, `workflow_dispatch`        | FULL: `checks` (e2e all, `-count=1`, catalogue), `race`, `quarantine`, `ha-app`, `ghcr-cleanup`, `cache-prune`                                                                                                                        |
| `weekly.yml`                                                | cron Sunday 21:13 UTC, `workflow_dispatch` | the full `mutation` run (all MUTATION packages) and its gate, the only place mutation runs; then `cache-prune`                                                                                                                        |
| `_checks.yml`, `_mutation.yml`, `_image.yml`, `_ha-app.yml`, `_builder-image.yml` | `workflow_call` only                       | the shared jobs; the caller's `with:` says which (inputs `e2e`, `e2e_shards`, `testflags`, `safety_race`, `base`, `diff_cover`, `revert_check`, `pr_number`, `catalogue`, `scope`, `mode`)                                                                 |
| `_failure-issue.yml`                                        | `workflow_call` only                       | the issue for a failed scheduled run: failed jobs with their failed steps, failed tests, commits since the last green run (the body is built by `tools/failure-issue-body.sh`)                                                                                                                                     |
| `claude-review.yml`                                         | `issue_comment`                            | Claude Code review of a PR (inline comments and a summary), started only by a `/claude review [focus]` comment from the owner, a member or a collaborator (meant for outside PRs; own PRs get no automatic run); review only, not part of `required`. Claude gets no shell: the diff, log and comments are prepared as files in `review-context/`, its file tools stay inside the workspace (not `.git`, `/proc` or the runner's directories), and the workflow posts its summary (a check for the tokens there is defence in depth only). No transcript artifact (artifacts of a public repository are public). Needs the secret `CLAUDE_CODE_OAUTH_TOKEN` |
| `ghcr-cleanup.yml`, `cache-prune.yml`, `pages.yml`          | `workflow_call`, `workflow_dispatch`       | registry pruning and Go cache pruning (manual run: dry-run preview), the website, the demo and the website's screenshots (built from the same demo run)                                                                               |

- **FAST** (`pr.yml`; `required` must be green to merge, target ≤ 5 min):
  lint, unit and integration tests, build, and the `@core` e2e tests in two shards plus the MQTT specs in a job of their own.
  Every e2e spec file the PR adds or changes (`e2e/tests/*.spec.ts`) runs completely on top of that, `@core` tests included, in file order (#820; see
  "Changed e2e specs" below).
  When a PR changes a package listed in `SAFETY` (the Makefile variable, the only list; `pr.yml` reads it), the race tests of the changed ones and diff coverage (`make diff-cover`) run too, and are then
  required. Every PR that changes Go code also runs the revert check (`make revert-check`). There is no mutation testing in the PR path (#555);
  the weekly run shards it in eight (`MUTATION_SHARD`, files dealt out by estimated cost, `tools/mutation-weights.txt`) and gates on their sum
  (`make mutation-sum`). CI restores the Go build/test cache (`.github/actions/go`, keyed on Go
  version and `go.sum`) and sets file mtimes from git (`tools/git-mtimes.sh`), so unchanged packages
  are not retested: their results come from the cache that `main.yml` saves. Only runs on `main` save caches (`main.yml`,
  `nightly.yml`, `weekly.yml`; the Go caches, the npm and Tasmota-source caches alike): a cache saved by a PR or a tag run
  can be restored by nothing else and only evicts main's (#476).
  The key carries the commit, so every saving run on `main` writes a new entry, and a new Go version or `go.sum`
  hash starts a series that the restore keys of the next run cannot reach; the floating `go 1.27` moving from 1.27.3 to
  1.27.4 left a whole dead series next to the live one (#692). `cache-prune.yml` deletes them: a job of its own after the
  jobs that save (`needs`, `if: always()`, in `main.yml`, `nightly.yml` and `weekly.yml`), because `actions/cache` saves in the
  post step of its job and a step inside it would run before the new entry exists. A series is `go-<name>-<os>-` without the
  Go version and the `go.sum` hash (`go-race-0` and `go-race-1` are two); only `refs/heads/main` is looked at, the newest entry
  by `created_at` stays and the rest is deleted by id (`scripts/prune-go-caches.mjs`, with tests). The caller job grants
  `actions: write` itself, because a called workflow cannot hold more than its caller gives it. A Go version change still
  starts the next run cold, once. Buildkit blobs, CodeQL databases and the npm and Tasmota-source caches are not Go caches and
  are not touched. Check the effect with `gh api repos/hellwand/tasmofleet/actions/cache/usage`.
- **Push to `main`** (`main.yml`): lint, unit and integration tests and the build, but no e2e: `main` moves only by a
  fast-forward push of a PR head that was green, so the e2e shards would repeat the PR (#478). The tests run, cacheable, so
  that main's go test cache holds their results for the PRs and tags (the nightly runs `-count=1` and stores none); the
  e2e caches are refreshed by the nightly. The `:edge` image and the HA app image follow.
  A new `:edge` replaces the old one; the old index and its per-platform manifests are then deleted, except every digest a
  tagged index still uses (`scripts/edge-cleanup.mjs` decides, #728; `scripts/edge-cleanup.sh` carries it out), so a re-run of a commit
  cannot leave `:edge` incomplete. The firmware builder image does the same through the same script (#1543).
- **RELEASE** (`release.yml`, tags `vX.Y.Z`): no tests of its own (#554). `main` moves only by a fast-forward push of a
  green PR head, so the tagged commit has already passed the FAST tier on its PR (`required`) and lint, unit and integration
  tests and the build on `main` (`main.yml`); running them again on identical code only delayed the image. Job `guards` fails at once, with the reason, when the
  tag is not on `main`, has no `CHANGELOG.md` section, is a patch tag that changes a migration, edits a migration of the previous tag,
  or when its commit lacks a successful `required` check run of `pr.yml` or a successful `main.yml` run (`tools/release-green.sh`;
  only `ghcr-cleanup`, `cache-prune`, `ha-app` and `builder-image` may fail there). Only the head of a push to `main` gets a `main.yml` run, and a push that changes only
  paths `main.yml` ignores gets none: tag the head of the push that carried the release commit, only after `main.yml` has
  finished on it. The race tests of every `SAFETY` package run in the nightly FULL on the same
  `main`. Next to `guards`, job `binaries` (#472) builds the native archives (`make dist`, `tools/dist.sh`: static
  linux/amd64 and linux/arm64 tar.gz with the systemd unit, plus `SHA256SUMS`; its tests are `scripts/dist.test.mjs` in
  `make scripts-test`), checks that each binary is a static, stripped ELF of its architecture (arm64 is only cross-built,
  never run), installs the amd64 archive under the runner's systemd as `docs/installation.md` describes and waits for
  `/healthz`, the firmware port and the version. Then the image is published (job `publish` calling `_image.yml` with
  `mode: release`, the only way to push a tag image; it waits for `guards` and `binaries`, so no image ships without its
  archives), then the GitHub release is made with the archives attached, then the demo site is deployed, each only after
  the one before succeeded. `workflow_dispatch` with a `sha` is a dry run of the green-commit check and of `binaries` (on
  that commit, version `0.0.0-dryrun.<sha>`): it never publishes, releases or deploys.
- **FULL** (`nightly.yml`: cron on `main`, manual dispatch): additionally every e2e test in three shards plus the MQTT job, every
  unit test with the race detector (two shards: the slowest packages listed in `tools/race.sh`, all others; `make shards-check` fails when a package is in no shard), the command catalogue check, uncached test runs, and the Home Assistant app in a real Supervisor (`tools/ha-app-devcontainer-test.sh`). It blocks no release; when it fails on the schedule, the job `nightly-failure-issue` opens an issue "Nightly FULL failed on main (date)" (labels `ci`, `flaky`) with the failed jobs, the step of each that failed, the tests their logs name (for the Home Assistant app job the phase it stopped in: the script ends a failed run with `ha-app-devcontainer-test: FAILED in phase <name>`, also when the step timeout or a cancel stops it) and the commits on `main` since the last green night, or comments on the one that is still open. `tools/failure-issue-body.sh <run id> <owner/repo>` prints that body for any past run and only reads, so a change to it can be tried without creating an issue. The issue job has five minutes, so the logs are read for 150 seconds in all; a job after that is listed with its name and steps and the note that its log was not read. GitHub starts the scheduled run 5 to 8 hours after its cron time, so the cron is set to land in the early morning. A manual run never opens an issue and only previews the registry cleanup. Layout and visual regressions and race outside the safety packages are caught here, so the nightly FULL is the place to look for them; a
  failure is fixed through an issue, not by holding a release.
- **WEEKLY** (`weekly.yml`: cron on `main`, Sunday night, manual dispatch): the full mutation run of every MUTATION package with its gate (`make mutation`
  in eight shards, `_mutation.yml` with scope all, each about 16 min by the estimate of `make mutation-plan`, inside the 30 min job limit). The nightly does not run it (#480), and no PR waits for it (#555), so this is where a surviving mutant shows up, once a week. It blocks nothing; when it fails on the schedule, the job `weekly-failure-issue` opens an
  issue "Weekly mutation run failed on main (date)" (label `ci`) or comments on the open one. A shard that hits its job timeout ends "cancelled", not "failed": the issue job also runs then (`!cancelled() && needs.mutation.result != 'success'`) and lists that shard with the minutes it ran and the step the timeout stopped; a run that a person or a newer run cancelled as a whole reports nothing. The run also saves the mutation Go cache.
- **Which e2e tests are `@core`**: smoke, sign-in and authorization (header, local, OIDC, standalone,
  operators refused), first-run setup, base path, the device list, the OTA update flow (batch, push upload),
  the chip-family and OTA-exclusion refusals in the UI, device writes (console, settings, restore, make
  compliant). Tag with `test("title", { tag: "@core" }, ...)`. Layout, visual and component checks stay in
  FULL. Add a test to core when it guards a safety rule or the main path; keep the core run short.
- **Changed e2e specs (PR)**: `make e2e-core BASE=<sha>` runs, after the `@core` pass, a second Playwright pass over the
  spec files that differ from the merge base with `BASE` (`tools/changed-files.sh`: committed, staged, unstaged and untracked), in the
  projects of the job: the two chromium shards split them with `--shard`, the `mqtt` job runs a changed MQTT spec. `pr.yml` passes the PR
  base sha through `_checks.yml`, which then checks out the full history; the nightly passes none and runs `make e2e`.
  A file runs in one worker in file order (no `fullyParallel`), which is what makes order dependence between its tests
  show up before the merge (#796); different changed files may run in parallel workers. The pass skips `@quarantine` tests and
  passes when a shard gets none of the files. A deleted spec is not run, a renamed one runs under its new name. Without
  `BASE` (the local default) only `@core` runs. A `BASE` without a merge base fails the target: `tools/changed-files.sh` then
  says "everything changed" and `safety-race` runs everything, but here that would be the whole suite or silence (the #820 hole).
  A changed `visual`, `docs` or `demo` spec runs nothing extra (those projects are not in the PR tier); a change to
  `e2e/support/` or `e2e/playwright.config.ts` selects no spec. One spec locally: `cd e2e && npx playwright test tests/x.spec.ts`.
  The second pass lives in the existing e2e jobs inside `checks`, so it is part of `required`. A job that exceeds its
  `timeout-minutes: 30` fails the PR (split the PR; the limit is not raised). The cost is the changed files' test time on top of
  the `@core` run. From the test durations of the nightly of 2026-11-16 (sums of test times, not wall time): a PR that changes
  `add-devices-list.spec.ts` adds about 5 s, one that changes `live-cell-swaps` and `pinned-overlap` about 3.7 min
  (`pinned-overlap` alone is 203 s and runs in one worker, so a PR that changes it leaves the 5 min target of the tier), one that changes
  the four MQTT specs about 2.3 min in the `mqtt` job. A PR that touches almost every spec approaches the full suite (the nightly:
  528 to 694 s per third), roughly 17 to 21 min in two shards, still inside the 30.
- **Quarantine**: a test that fails without a code cause gets a GitHub issue (label `flaky`, failure evidence)
  and is quarantined: Playwright tag `@quarantine`, or `quarantine.Test(t, "<issue URL>")` from
  `internal/testutil/quarantine` for Go tests. Quarantined tests run only in the `quarantine` job of `nightly.yml`,
  with retries, and never block a PR or a release. Fix or delete each one within about two weeks; the fixing
  change removes the tag and closes the issue.

Docs-only PRs skip the checks; the link check (`tools/check-doc-links.py`), the migration guard (`make migration-append-only`),
the release section guard (`make release-pr-check`) and the changelog fragment check (`make changelog-fragment-gate`) run on every PR and gate the merge.
The docs-only paths are the `case` pattern in the job `changes` of `.github/workflows/pr.yml`; it is narrow, so most of `docs/` (user docs, `docs/security`, `docs/spec`) counts as code. The header of that file lists the docs that a test reads.
Third-party actions are pinned to a full commit SHA with the version in a comment (`uses: owner/repo@<sha> # vX.Y.Z`);
Renovate keeps both current; the repository setting "require actions to be pinned to a full-length commit SHA" (#787)
makes a workflow with an unpinned third-party action fail. Reusable workflows take their secrets by name (`secrets:`), never `secrets: inherit`.
The Docker Hub credentials (`DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`) live only in the `dockerhub` environment (deployment policy: `main` and `v*` tags); repository secrets of that name must not exist, because a value passed by name wins over the environment secret. The callee jobs (`image` in `_image.yml`, `builder-image` in `_builder-image.yml`, `cleanup` in `ghcr-cleanup.yml`) set `environment:` themselves and declare the secrets under `workflow_call.secrets`; the callers (`main.yml`, `nightly.yml`, `release.yml`) still pass both by name, which is what unlocks the environment secret in the callee. On `main` and `v*` tags of `hellwand/tasmofleet` missing credentials fail the job.
The deploy key `HA_APPS_DEPLOY_KEY` (`_ha-publish.yml`) works the same way in the `ha-apps` environment (deployment policy: `v*` tags only).
Base images (`docker.io/library/golang`, `debian`) come through `mirror.gcr.io`, Docker Hub is the fallback: every `docker/setup-buildx-action` step (`_image.yml`, `_ha-app.yml`, `_builder-image.yml`, `nightly.yml`) carries the same `buildkitd-config-inline` with `[registry."docker.io"] mirrors = ["mirror.gcr.io"]`, and a new buildx step needs it too. The Dockerfile keeps the `docker.io` names (Renovate, local builds); pushes ignore the mirror.

The firmware builder image (`Dockerfile.builder`, `_builder-image.yml`, #896) is a workflow of its own, like the Home Assistant app image: a PR that touches its files (the explicit list in the job `changes` of `pr.yml`; a new import of `cmd/tasmofleet-builder` from outside `internal/builder*` needs an entry there) builds it and starts it as a check that is not part of `required`, `main.yml` pushes `:edge` and a release tag pushes `:X.Y.Z` and `:latest` (ghcr and Docker Hub, linux/amd64). Nothing waits for it and `tools/release-green.sh` lets its job fail. Both image workflows get their version and tags from `scripts/image-tags.mjs` (the image name is its argument; a change of it triggers both check builds) and replace their previous `:edge` through `scripts/edge-cleanup.sh`, so the two images cannot drift apart (#1543). `ghcr-cleanup.yml` prunes superseded `X.Y.Z` tags (`scripts/prune-patch-tags.mjs`, the same rule) and untagged versions of both packages, on ghcr and Docker Hub.
