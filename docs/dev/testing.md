# Running the gates

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

| Gate                                                                      | Command                                                                       |
| ------------------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| FAST tier, everything but e2e (run before every commit)                   | `make check`                                                                  |
| inner loop between two edits (not a gate)                                 | `make quick`                                                                  |
| FAST tier, the `@core` e2e tests                                          | `make e2e-core`                                                               |
| same, plus every e2e spec file you changed, in full (as a PR runs it)     | `make e2e-core BASE=origin/main`                                              |
| FAST tier, a safety package changed (race + diff coverage + revert check) | `make safety BASE=origin/main`                                                |
| every changed SAFETY line is executed by a test                           | `make diff-cover BASE=origin/main`                                            |
| the tests you changed fail without your production change                 | `make revert-check BASE=origin/main`                                          |
| FULL tier, everything CI runs nightly and weekly                          | `make ci TESTFLAGS=-count=1`                                                  |
| format                                                                    | `make fmt` / `make fmt-check`                                                 |
| go vet                                                                    | `make vet`                                                                    |
| staticcheck (also inside `make lint`)                                     | `make staticcheck`                                                            |
| golangci-lint (incl. depguard boundaries)                                 | `make lint`                                                                   |
| unreachable functions (deadcode, allow-list in `tools/`)                  | `make deadcode`                                                               |
| unit tests                                                                | `make test`                                                                   |
| integration tests                                                         | `make integration`                                                            |
| race detector                                                             | `make race`                                                                   |
| mutation tests (MUTATION in the Makefile), optional                       | `make mutation` / `make mutation-changed BASE=<ref>`                          |
| e2e (Playwright), all but quarantined                                     | `make e2e-deps` once, `npx playwright install chromium` once, then `make e2e` |
| quarantined tests (nightly only)                                          | `make test-quarantine` / `make e2e-quarantine`                                |
| vulnerabilities                                                           | `make vuln`                                                                   |
| the broker ACL guide, file and Dynamic Security, against a real Mosquitto 2.1 (with `mosquitto_ctrl` and the dynsec plugin installed) | `make mqtt-acl-check` |

Tools are pinned in `tools/go.mod` and run via `go tool -modfile=tools/go.mod <tool>`.
`make deadcode` (also in `make check` and the CI lint job) runs `deadcode -generated ./...` (golang.org/x/tools; generated code such as the templ components is included) and fails for every exported or
unexported function that no main package reaches, which golangci-lint's `unused` does not see for exported names. A helper that only a test
needs lives in a `_test.go` file; a test kit or seam is listed in `tools/deadcode-allow.txt` as `<regexp> # <reason>` (the regexp is matched
against `<import path> <function>`, anchored with `^` and `$`). An entry that matches nothing fails too, so the list cannot go stale. The call
graph starts at the mains of `./...` (server, firmware builder and its probe, catalogue generator, dev environment, revert helper): code only the dev environment,
the revert helper or the builder reaches counts as live.
Run a single package's tests with `go test ./internal/fwselect/ -run TestGuard -v`.
`make quick` runs fmt-check, vet, golangci-lint and the tests (the integration tests only when their package is affected) on the packages
changed since `origin/main`, uncommitted and untracked files included, and on every package that imports them; a changed file outside every package
(docs, assets, deploy, tools, a `testdata/`) makes it run everything, because tests read such files. It skips everything else of `make check` (deadcode, agent-refs,
changelog-fragments-check, templ-check, scripts-test, shards-check, migration-append-only, vuln and build): `make check` stays the gate before every commit.
Parallelism follows the machine: `JOBS` defaults to `nproc` (`GOFLAGS=-p=$(JOBS)`),
mutation workers to `nproc/2`, Playwright workers to `E2E_WORKERS` (default 6). Locally the Makefile runs tools under `nice -n 15`; CI sets `NICE=` (empty). Override
with e.g. `make check JOBS=4`. The Makefile exports `GOFLAGS` with `-trimpath` as well (#1573): the package directory is then not part of the go build
cache key, so worktrees of the same commit share cache entries instead of each caching every unchanged package again. A `GOFLAGS`
from your shell is kept. So a test must not locate files through `runtime.Caller` (a module-relative path under `-trimpath`): go test runs in the
package directory, use `os.Getwd()` and relative paths. `make test` and `make integration` use the go test cache
(unchanged packages report `(cached)`); `TESTFLAGS=-count=1` forces a fresh run. `make integration` runs only
the packages that have `//go:build integration` test files (found at run time, anywhere in the module); only `_test.go` files may carry the tag.
`make check` runs `shards-check` only after a change to the Makefile, `tools/`, a `go.mod` or the package list (CI runs it every time).
**Before you push** (builders): `make check`; when you changed a package listed in `SAFETY` (Makefile), also `make safety BASE=origin/main`; for every change to Go code (fix or feature)
`make revert-check BASE=origin/main` (it takes seconds and is what the PR's `revert check` job runs; a pure refactor opts out, see below).
Agent builders in the coordinator's build workflow run only the fast gates locally (`make templ-check vet quick CHANGED_BASE=<base>`): the PR's
`required` run is their gate, and `make safety`, the e2e layout guards (`tablet-guards`, `ui-pages`, `pinned-overlap`) and the final screenshots run once after the merge or in the
train nightly. Everyone else keeps `make check` before each commit.
`make diff-cover` runs the tests of the changed SAFETY packages once with a coverprofile (integration-tagged tests included) and fails
for every line you added or changed in a non-test Go file of a SAFETY package that no test of that package executes; comments,
declarations and braces carry no code and are not checked. `make revert-check` copies the tree to a scratch directory, puts the production
`.go` files you changed back to the merge base (files you added are removed, deleted ones restored), keeps the tests, and runs the tests you added or
changed (the whole package when you changed a helper, a table or an import). At least one of them must fail on behaviour; a package that does not build
is never a pass (#681). When the tests use new API (a feature) the full revert does not build, so the package is run again in a second variant,
"revert behaviour, keep the API" (`cmd/tasmofleet-revertapi`, built from the checkout, rewrites the scratch copy only): the PR's declarations (types, fields,
signatures, new constants) stay so the tests compile, every function, method, variable and constant that exists in the base gets its base body or value
back, a new function returns zero values, head's `init` functions are replaced by the base's, imports become the union (an unused one turns blank) and
declarations only the base has come back unless a test file declares them. The output says which variant each result came from. If even that variant does not build
(a signature the base body cannot satisfy) the result is **INCONCLUSIVE**: it is not a pass, it does not fail the PR, it shows as a `::warning::` and in the job summary with the
file that blocks it, and a reviewer has to check by hand (or the PR opts out). Known limits: head's types stay, so behaviour that lives in a type (a struct tag, a new method
set that satisfies an interface) and head-only variables or constants (a new table) keep the head's behaviour in the second variant, and a test that only checks such things is
reported as passing either way (opt out for those); a changed `iota` group keeps head's positions; a test that crashes on the zero value a new constructor returns counts as failing;
a package that panics or times out at run time without a failing test (no build error) still counts as failing, as before; a declaration of the base that a test helper also declares is
dropped, so the base body then calls the test's version. A selected test that never ran or skipped (no decoder, a quarantine) is an error. The output lists every test that fails and every one that passes
either way. A PR that changes production code without any test is not stopped by it (diff coverage covers the SAFETY packages). **Opt-out** for a pure
refactor or a feature where nothing should fail: a line `revert-check: skip - <reason>` in the PR body, or the label `no-revert-check`;
the job reads both from the API when it runs, so after adding it re-run the job. The gate prints "SKIPPED" and the reason; locally
`REVERT_CHECK_SKIP="<reason>"`. Both gates diff against the merge base with `BASE` (default `origin/main`), uncommitted and untracked files included.
Mutation testing is not part of any PR (#555, the maintainer finds it makes PRs wait and rarely catches anything):
`make mutation-changed BASE=<ref>` mutates only the lines this branch changed since the merge base in the MUTATION packages it touched, and
`make mutation` every package whole (the weekly full run with its gate; a failing week opens an issue, see [ci-tiers](ci-tiers.md)).
Any changed test or data file of a package (or an untracked source file in it) mutates that package whole, so weakened tests
cannot hide behind a small code change. On the changed lines a mutant no test reaches counts as lived. Fewer than 10 decided mutants
on the changed lines (`MUTATION_DIFF_MIN`) are too few for a percentage: such a diff passes with at most one lived mutant but needs a
kill, and one without any decided mutant (a comment, a declaration) passes and says so. Details and the
gremlins `--diff` traps they work around: header of `tools/mutation-gate.sh`. A sharded run leaves `mutation-report.json` and a job
summary (lived, timed-out and not-covered mutants per package) next to the counts (`tools/mutation-report.sh`).
The CI shards (eight, `MUTATION_CI_SHARDS`; `make shards-check` fails when `_mutation.yml` runs or sums another number) are dealt by estimated cost (`tools/mutation-weights.txt`: runnable mutants per file, seconds per mutant per package, and the `setup` line, the fixed seconds a shard pays for each package it mutates, so a package keeps its files together; `make mutation-plan` shows the estimate per shard). A file without an entry is estimated by its size, so a new file does not skew the plan, but its count is a guess: after adding files to a MUTATION package, or when a weekly shard comes close to the 30 minute job limit, run `tools/mutation-weights.sh` and set the `cost` lines from the shard durations of the last weekly run (measured over estimated seconds per package; the job timeout stays at 30 minutes, #886).
gremlins builds every mutant, and each build is garbage afterwards (+261 MB per `internal/cmdpolicy` run), so the gate runs it with a throwaway `GOCACHE`
next to your Go cache that it removes when it ends (#546): neither your Go cache nor the one CI saves ever holds a mutant build (`MUTATION_GOCACHE_SEED` warms it, header of `tools/mutation-gate.sh`).
