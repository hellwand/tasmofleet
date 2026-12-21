# Every quality gate has a target (tiers: docs/dev/ci-tiers.md, gates: docs/dev/testing.md); CI runs these
# targets, and the links job of pr.yml runs the same script as make doc-links.
#   make check     FAST tier, run before every commit: the prerequisites of the check target below (templ,
#                  fmt, vet, lint with staticcheck, deadcode, unit, Node and integration tests from the go
#                  test cache, doc links, agent refs, shards, migrations, changelog fragments, vuln, build)
#   make quick     inner loop between two edits: fmt, vet, lint and the tests of the packages changed since
#                  CHANGED_BASE and their importers; make check stays the gate before a commit
#   make e2e-core  FAST tier: the Playwright tests tagged @core
#   make safety    FAST tier when a safety-critical package changed (race, diff coverage, revert check)
#   make ci        FULL tier locally: the gates of nightly.yml and weekly.yml together (check + race + mutation
#                  + all e2e + catalogue and docs-anchors checks; the quarantine runs are separate; tags run no tests)
#
# Tools are pinned in tools/go.mod and run with `go tool -modfile=tools/go.mod`,
# so no global installs are needed (first run builds them, then they are cached).

GO        ?= go
# Absolute: tools/mutation-gate.sh runs gremlins from inside the package directory.
TOOL      := $(GO) tool -modfile=$(CURDIR)/tools/go.mod
# Parallelism follows the machine; override with JOBS=n. A CI runner that
# runs several jobs at once sets JOB_SIZE_DIVISOR: each job then gets
# nproc/JOB_SIZE_DIVISOR (at least 2), and GOMAXPROCS of test binaries and the
# mutation workers follow JOBS. NICE keeps a desktop
# responsive; CI sets NICE= (empty).
JOBS      ?= $(shell n=$$(nproc 2>/dev/null || echo 4); j=$$(( n / $${JOB_SIZE_DIVISOR:-1} )); [ $$j -lt 2 ] && j=2; echo $$j)
export JOBS
ifdef JOB_SIZE_DIVISOR
export GOMAXPROCS := $(JOBS)
endif
NICE      ?= nice -n 15
# -trimpath for every go call of the gates (#1573): without it the package directory is part of the build
# cache key, so each worktree caches the same unchanged packages again; with it a second worktree on the same
# commit reuses the first one's entries. A GOFLAGS from the environment stays, after ours (its -p wins).
# BUILDFLAGS below keeps its own -trimpath for the release binaries, whatever GOFLAGS holds.
export GOFLAGS := $(strip -p=$(JOBS) -trimpath $(GOFLAGS))
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X main.version=$(VERSION)
# go build flags shared by build and dist (the native release archives).
BUILDFLAGS := -trimpath
BIN       := bin

# Packages under mutation testing as <package>:<minimum efficacy %> (share of
# covered mutants a test kills). Each owning work package raises its own entry
# (targets: fwselect 90, ota 85) as the code lands. A package without tests
# fails the gate, so add the entry together with the tests.
MUTATION := ./internal/fwselect:90 ./internal/ota:85 ./internal/policy:85 ./internal/cmdpolicy:90 ./internal/mqttcmd:85 ./internal/transport:90 ./internal/tasmota:85 ./internal/restore:80 ./internal/tasmotaver:90

# Safety-critical packages (docs/dev/safety-rules.md: guard, OTA engine, device client and
# credentials, accounts, trusted proxies, per-device operation lock; firmware builder client, #895,
# #896) plus the mutation packages. A
# pull request that changes one of them runs their race tests and the diff coverage gate
# (make safety BASE=<ref>) in the FAST tier; pr.yml reads this list.
SAFETY := ./internal/fwselect ./internal/ota ./internal/tasmota ./internal/secretbox ./internal/auth ./internal/httpx ./internal/policy ./internal/cmdpolicy ./internal/mqttcmd ./internal/transport ./internal/restore ./internal/devlock ./internal/tasmotaver ./internal/builder ./internal/hassupervisor

# go test flags for test and integration. Empty locally and on PRs, so unchanged packages come
# from the go test cache; the FULL tier passes TESTFLAGS=-count=1.
TESTFLAGS ?=
# Extra Playwright arguments, e.g. E2E_ARGS=--shard=1/2 (CI).
E2E_ARGS  ?=
# What "changed" means for quick and for the shards-check skip in check: the diff against the merge base
# with this ref (tools/changed-files.sh), uncommitted and untracked files included.
CHANGED_BASE ?= origin/main
export CHANGED_BASE

.PHONY: agent-refs quick integration-guard shards-check-changed catalogue catalogue-src catalogue-check docs-anchors docs-anchors-check demo pages demo-media check ci templ templ-check fmt fmt-check vet staticcheck lint deadcode test scripts-test shards-check race integration mutation mutation-changed mutation-sum mutation-plan safety safety-race diff-cover revert-check mqtt-acl-check test-quarantine e2e e2e-core e2e-quarantine e2e-deps visual visual-parity smoke-shots styleguide-docs vuln build dist image changelog-check changelog-assemble changelog-fragments-check changelog-fragment-gate release-pr-check changelog-title migration-guard migration-append-only changelog-notes clean doc-links

# golangci-lint runs staticcheck with its defaults (.golangci.yml), so check does not run it a second time;
# the staticcheck target stays for single runs; CI does not run it. go vet stays: golangci-lint skips generated files,
# and go vet is the only check left for the *_templ.go files.
check: templ-check fmt-check vet lint deadcode test scripts-test doc-links agent-refs shards-check-changed migration-append-only changelog-fragments-check integration vuln build

# Node tests of the repository tooling (scripts/*.test.mjs, no network): the tools/ and scripts/ helpers, release and gate
# targets of this Makefile, workflow guards and the pure parts of internal/web/static JS. The glob is
# expanded by the shell: since Node 21 `node --test scripts/` no longer takes a directory (#477).
# The tests run with a TMPDIR of their own, and the target fails when they leave anything in it (#552): the
# temp dirs of an agent's afternoon of runs filled a tmpfs /tmp.
scripts-test:
	@d=$$(mktemp -d) || exit 1; \
	TMPDIR=$$d node --test scripts/*.test.mjs; rc=$$?; \
	left=$$(ls -A "$$d"); rm -rf "$$d"; \
	if [ -n "$$left" ]; then echo "scripts-test left temp files behind: $$left" >&2; exit 1; fi; \
	exit $$rc

# CLAUDE.md and docs/dev name files, make targets and docs; fails when one of them does not exist (#526). The CI link job runs it too.
agent-refs:
	python3 -I tools/check-agent-refs.py .

# Relative links in every Markdown file point to files that exist. The required links job of pr.yml runs the same script.
doc-links:
	python3 -I tools/check-doc-links.py .

# CI splits the FULL tier's race run (tools/race.sh, RACE_SHARD=i/2) and mutation run
# (MUTATION_SHARD=i/MUTATION_CI_SHARDS, tools/mutation-shard.sh) into shards. Fails when a package
# is in no race shard, or a file of a MUTATION package is dealt to no (or two) mutation shards.
# "make mutation-plan" prints the plan with the estimated load per shard.
MUTATION_CI_SHARDS := 8
MUTATION_PKGS := $(foreach e,$(MUTATION),$(firstword $(subst :, ,$(e))))
export MUTATION_PKGS
shards-check:
	@tools/race.sh --check
	@for p in $(MUTATION_PKGS); do \
	  want=$$(go list -f '{{range .GoFiles}}{{.}}{{"\n"}}{{end}}' "$$p" | sort); got=""; \
	  i=1; while [ $$i -le $(MUTATION_CI_SHARDS) ]; do got="$$got$$(tools/mutation-shard.sh $$i/$(MUTATION_CI_SHARDS) "$${p#./}" | awk '{print $$2}')\n"; i=$$((i+1)); done; \
	  got=$$(printf "$$got" | grep . | sort); \
	  [ "$$want" = "$$got" ] || { echo "shards-check: $$p files are not in exactly one of $(MUTATION_CI_SHARDS) mutation shards" >&2; exit 1; }; \
	done; echo "shards-check: every MUTATION package file is in exactly one of $(MUTATION_CI_SHARDS) mutation shards"
	@want=$$(i=1; while [ $$i -le $(MUTATION_CI_SHARDS) ]; do echo "$$i/$(MUTATION_CI_SHARDS)"; i=$$((i+1)); done); \
	got=$$(grep -o '"[0-9]*/[0-9]*"' .github/workflows/_mutation.yml | tr -d '"'); \
	[ "$$want" = "$$got" ] || { echo "shards-check: the matrix of _mutation.yml is not the shards 1/$(MUTATION_CI_SHARDS) to $(MUTATION_CI_SHARDS)/$(MUTATION_CI_SHARDS): files of a missing shard would never be mutated" >&2; exit 1; }; \
	grep -q 'MUTATION_SHARDS=$(MUTATION_CI_SHARDS) ' .github/workflows/_mutation.yml || { echo "shards-check: _mutation.yml does not gate on MUTATION_SHARDS=$(MUTATION_CI_SHARDS)" >&2; exit 1; }; \
	echo "shards-check: _mutation.yml runs and sums exactly the $(MUTATION_CI_SHARDS) mutation shards"

# make check runs shards-check only when it can have changed (#492): after a change to the Makefile, tools/,
# a go.mod or the package list (tools/shards-check-needed.sh). CI's lint job runs it unconditionally.
shards-check-changed:
	@if tools/shards-check-needed.sh; then $(MAKE) --no-print-directory shards-check; \
	else echo "shards-check: skipped, no change to the Makefile, tools/, go.mod or the package list since $(CHANGED_BASE) (make shards-check runs it)"; fi

mutation-plan:
	@tools/mutation-shard.sh plan $(MUTATION_CI_SHARDS)

ci: check race mutation e2e catalogue-check docs-anchors-check

# templ components (internal/web/ui, internal/web) are committed together with their generated
# *_templ.go, so go build and the Dockerfile need no generator. `make templ` regenerates them;
# `make templ-check` (part of check, so of CI) regenerates and fails when that changed a file, i.e.
# when a .templ was edited without regenerating.
templ:
	$(NICE) $(TOOL) templ generate -path internal

templ-check:
	@sum() { find internal -name '*_templ.go' | LC_ALL=C sort | xargs -r sha256sum; }; \
	before="$$(sum)"; $(NICE) $(TOOL) templ generate -path internal >/dev/null || exit 1; \
	if [ "$$before" != "$$(sum)" ]; then echo "templ-check: generated files were stale and are regenerated now; commit them" >&2; exit 1; fi; \
	for t in $$(find internal -name '*.templ'); do [ -f "$${t%.templ}_templ.go" ] || { echo "templ-check: $$t has no generated file" >&2; exit 1; }; done

fmt:
	gofmt -w cmd internal changelog.go

fmt-check:
	@out="$$(gofmt -l cmd internal changelog.go)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(NICE) $(GO) vet ./...

staticcheck:
	$(NICE) $(TOOL) staticcheck ./...

lint:
	$(NICE) $(TOOL) golangci-lint run ./...

# Unreachable functions (#1057): golangci-lint's unused skips exported names, so a function only its own
# test calls passes every other check. tools/deadcode-allow.txt lists the test kits and seams on purpose.
deadcode:
	TOOL="$(TOOL)" NICE="$(NICE)" tools/deadcode-check.sh

# Unit tests: no network except loopback listeners started by the test itself.
test:
	$(NICE) $(GO) test $(TESTFLAGS) ./...

# Every unit test with the race detector (FULL tier); CI runs it in two shards (tools/race.sh, RACE_SHARD).
race:
	$(NICE) tools/race.sh

# Race tests of the SAFETY packages changed since BASE (all of them without a usable BASE).
# "Changed" is what this branch changed since it left BASE (tools/changed-files.sh: merge base, working tree and
# untracked files included), like CI's three-dot diff, not a two-dot diff against BASE's moving tip (#481).
safety-race:
	@if [ -n "$(BASE)" ] && changed=$$(CHANGED_BASE="$(BASE)" tools/changed-files.sh); then \
	  pkgs=""; \
	  for p in $(SAFETY); do d=$${p#./}; if echo "$$changed" | grep -q "^$$d/"; then pkgs="$$pkgs $$p"; fi; done; \
	else echo "safety-race: no usable BASE ($(BASE)), running all packages"; pkgs="$(SAFETY)"; fi; \
	if [ -z "$$pkgs" ]; then echo "safety-race: no safety package changed"; exit 0; fi; \
	echo "== race$$pkgs"; $(NICE) tools/race.sh $$pkgs

# Diff coverage (#555): every line this branch changed in a non-test Go file of a SAFETY package is executed by a
# test of that package (tools/diff-cover.sh). Seconds. BASE defaults to CHANGED_BASE.
diff-cover:
	@GO="$(GO)" NICE="$(NICE)" SAFETY="$(SAFETY)" BASE="$(or $(BASE),$(CHANGED_BASE))" tools/diff-cover.sh

# Revert check (#555): the tests this branch adds or changes fail with its production Go changes reverted
# (tools/revert-check.sh, scratch copy; any Go package). A package that does not build without the change is run
# again with the API kept and only the behaviour reverted (#681, cmd/tasmofleet-revertapi); never a pass on a build failure. A pure refactor or feature opts out in CI with the
# label no-revert-check or a "revert-check: skip - <reason>" line in the PR body; locally REVERT_CHECK_SKIP="<reason>".
revert-check:
	@GO="$(GO)" NICE="$(NICE)" BASE="$(or $(BASE),$(CHANGED_BASE))" tools/revert-check.sh

# The ACL blocks of docs/mqtt-broker-acl.md against a real, throwaway Mosquitto (#840). Needs mosquitto installed, so it
# is not part of check; run it after a change to the page's ACL.
mqtt-acl-check:
	@tools/mqtt-acl-check.sh docs/mqtt-broker-acl.md

# What a PR that changes a SAFETY package runs (CI too). The mutation gate is no longer part of it (#555):
# "make mutation-changed BASE=<ref>" stays for a local, optional look at the changed lines.
safety: safety-race diff-cover revert-check

# Quarantined Go tests (internal/testutil/quarantine) of every package that has one, with up to
# three attempts. Nightly only; never part of check or ci.
test-quarantine:
	@pkgs=$$(grep -rl --include='*_test.go' 'quarantine\.Test(t' cmd internal | xargs -r -n1 dirname | sort -u | sed 's|^|./|'); \
	if [ -z "$$pkgs" ]; then echo "test-quarantine: no quarantined Go test"; exit 0; fi; \
	for i in 1 2 3; do \
	  TASMOFLEET_QUARANTINE=1 $(NICE) env CGO_ENABLED=1 $(GO) test -race -count=1 $$pkgs && exit 0; \
	  echo "test-quarantine: attempt $$i failed"; \
	done; exit 1

# Integration tests (build tag "integration"): simulator fleet, embedded MQTT
# broker, mock OIDC provider, real SQLite files. Still loopback only.
# Only the packages with tagged test files run, found at run time anywhere in the module so a new one is not
# missed (#490): the tag changes the build, so ./... ran the unit tests of every package a second time.
# IT_PARALLEL raises go test -parallel above GOMAXPROCS: the ota scenarios mostly sleep (#487).
INTEGRATION_PKGS = $(shell tools/integration-packages.sh)
IT_PARALLEL ?= 16
integration: integration-guard
	@test -n "$(INTEGRATION_PKGS)" || { echo "integration: no package has integration-tagged tests" >&2; exit 1; }
	$(NICE) $(GO) test $(TESTFLAGS) -parallel $(IT_PARALLEL) -tags=integration $(INTEGRATION_PKGS)

# Only _test.go files may carry the integration tag. A tagged non-test file would change the build of its
# package's unit tests, and make integration, which finds packages by their tagged test files, would miss it.
integration-guard:
	@tools/integration-packages.sh --guard

# make quick (#491): the inner loop between two edits. fmt-check, go vet, golangci-lint and go test run on the
# packages changed since CHANGED_BASE (uncommitted and untracked files included) and on every package that
# imports them (tools/affected-packages.sh); the integration tests run only when one of their packages is
# among them. Not run: templ-check, deadcode, scripts-test, doc-links, agent-refs, shards-check, migration-append-only,
# changelog-fragments-check, vuln, build. make check is the gate before a commit.
quick:
	@pkgs=$$(tools/affected-packages.sh) || exit 1; \
	[ -n "$$pkgs" ] || { echo "quick: no Go package affected since $(CHANGED_BASE)"; exit 0; }; \
	echo "quick: $$(echo "$$pkgs" | wc -l) package(s) affected since $(CHANGED_BASE)"; \
	$(MAKE) --no-print-directory fmt-check || exit 1; \
	$(NICE) $(GO) vet $$pkgs || exit 1; \
	$(NICE) $(TOOL) golangci-lint run $$pkgs || exit 1; \
	$(NICE) $(GO) test $(TESTFLAGS) $$pkgs || exit 1; \
	ints=""; for p in $(INTEGRATION_PKGS); do \
	  if [ "$$pkgs" = ./... ] || echo "$$pkgs" | grep -qxF "$$p"; then ints="$$ints $$p"; fi; \
	done; \
	if [ -z "$$ints" ]; then echo "quick: integration skipped, no integration package affected"; \
	else $(MAKE) --no-print-directory integration INTEGRATION_PKGS="$$ints"; fi

# Sharding (CI, the weekly run): with MUTATION_SHARD=i/n and MUTATION_COUNTS=<dir>, mutation
# mutates only shard i of every package's files and write the counts to <dir>/<package name>;
# "make mutation-sum MUTATION_COUNTS=<dir> MUTATION_SHARDS=n" then gates each package on the sum
# of its n shards (tools/mutation-gate.sh --sum), exactly as an unsharded run would.
MUTATION_SHARD  ?=
MUTATION_SHARDS ?=
MUTATION_COUNTS ?=
mutation_gate = GO="$(GO)" TOOL="$(TOOL)" NICE="$(NICE)" $(if $(MUTATION_SHARD),MUTATION_SHARD=$(MUTATION_SHARD) MUTATION_COUNTS_OUT="$(MUTATION_COUNTS)/$$(basename $$p)") tools/mutation-gate.sh

mutation:
	@$(if $(MUTATION_SHARD),mkdir -p "$(MUTATION_COUNTS)";) for e in $(MUTATION); do \
	  p=$${e%%:*}; $(mutation_gate) "$$p" "$${e##*:}" || exit 1; \
	done

# Mutation gate only for the MUTATION packages with changes since BASE (a git
# ref), and in those only the mutants on the changed lines (tools/mutation-gate.sh, "Diff scope", #475).
# Optional and local: no PR waits for it any more (#555); the weekly run is the full "mutation".
# Without a usable BASE every package runs, whole. Not sharded.
mutation-changed:
	@if [ -z "$(BASE)" ] || ! changed=$$(CHANGED_BASE="$(BASE)" tools/changed-files.sh); then \
	  echo "mutation-changed: no usable BASE ($(BASE)), running all packages"; $(MAKE) --no-print-directory mutation; exit $$?; \
	fi; \
	ran=0; \
	for e in $(MUTATION); do \
	  p=$${e%%:*}; d=$${p#./}; \
	  if echo "$$changed" | grep -q "^$$d/"; then ran=1; MUTATION_DIFF="$(BASE)" $(mutation_gate) "$$p" "$${e##*:}" || exit 1; \
	  else echo "== mutation $$p: unchanged since $(BASE), skipped"; fi; \
	done; [ $$ran = 1 ] || echo "mutation-changed: no mutation package changed"

# Gate of a sharded run: MUTATION_COUNTS holds one directory per shard (CI artifacts). First the report
# (tools/mutation-report.sh: job summary and MUTATION_COUNTS/mutation-report.json, written whatever the
# gate decides). Every package must have counts from all MUTATION_SHARDS shards; one with fewer, or none, fails.
mutation-sum:
	@test -n "$(MUTATION_COUNTS)" && test -n "$(MUTATION_SHARDS)" || { echo "usage: make mutation-sum MUTATION_COUNTS=<dir> MUTATION_SHARDS=n" >&2; exit 2; }; \
	tools/mutation-report.sh "$(MUTATION_COUNTS)" $(MUTATION) || echo "::warning::mutation-report failed; the gate below still decides" >&2; \
	for e in $(MUTATION); do \
	  p=$${e%%:*}; files=$$(ls "$(MUTATION_COUNTS)"/*/"$$(basename $$p)" 2>/dev/null || true); n=$$(echo "$$files" | grep -c . || true); \
	  [ "$$n" = "$(MUTATION_SHARDS)" ] || { echo "mutation-sum: $$p has counts from $$n of $(MUTATION_SHARDS) shards" >&2; exit 1; }; \
	  tools/mutation-gate.sh --sum "$$p" "$${e##*:}" $$files || exit 1; \
	done

e2e-deps:
	cd e2e && npm ci

# Playwright against the real binary + tasmofleet-devenv (simulators, broker, mock IdP).
# e2e is the whole behaviour suite (FULL tier), e2e-core the tests tagged @core (FAST tier, every
# PR), e2e-quarantine the tests tagged @quarantine with retries (nightly only). Tag a test with
# test("title", { tag: "@core" }, ...); see docs/dev/ci-tiers.md for what belongs in core.
# Two Playwright runs, always both, and the target fails if either failed: the "chromium" project
# (E2E_ARGS, e.g. --shard) and the "mqtt" project (one worker, never sharded; E2E_MQTT_ARGS). CI runs them
# in separate jobs (#474): the chromium shards set E2E_MQTT=0, the "mqtt" job E2E_CHROMIUM=0.
E2E_MQTT ?= 1
E2E_CHROMIUM ?= 1
# playwright-both takes the arguments of the main pass ($(1)) and, optionally, a shell fragment ($(2)) that runs
# first and may set $$specs: spec files (relative to e2e/) to run completely in a second pass over the same
# projects. That pass keeps @quarantine out and passes with no tests: a changed file can belong to another
# project (visual, docs, demo), and a shard can get none of the files. Both passes run, the target fails if any failed.
define playwright-both
	@rc=0; specs=; $(2) \
	if [ "$(E2E_CHROMIUM)" = 1 ]; then (cd e2e && npx playwright test --project=chromium $(1) $(E2E_ARGS)) || rc=1; fi; \
	if [ "$(E2E_MQTT)" = 1 ]; then (cd e2e && npx playwright test --project=mqtt $(1) $(E2E_MQTT_ARGS)) || rc=1; fi; \
	if [ -n "$$specs" ]; then \
	  echo "e2e: changed specs, run completely:$$specs"; \
	  if [ "$(E2E_CHROMIUM)" = 1 ]; then (cd e2e && npx playwright test --project=chromium --grep-invert @quarantine --pass-with-no-tests $$specs $(E2E_ARGS)) || rc=1; fi; \
	  if [ "$(E2E_MQTT)" = 1 ]; then (cd e2e && npx playwright test --project=mqtt --grep-invert @quarantine --pass-with-no-tests $$specs $(E2E_MQTT_ARGS)) || rc=1; fi; \
	fi; \
	exit $$rc
endef

# With BASE (CI sets it on a PR) the spec files changed since the merge base run completely in a second pass,
# @core tests included, in file order (#820: a @core test that leaves state behind breaks the next test of its
# file, #796). A deleted file drops out (-f), a renamed one counts under its new name. This deviates on purpose
# from tools/changed-files.sh's contract ("no merge base: everything changed", which safety-race follows): the
# fallback here would be the whole suite or silence, so a BASE without a merge base fails.
define e2e-changed-specs
if [ -n "$(BASE)" ]; then \
  changed=$$(CHANGED_BASE="$(BASE)" tools/changed-files.sh) || { echo "e2e-core: no merge base with BASE=$(BASE), cannot tell which specs changed" >&2; exit 1; }; \
  for f in $$(echo "$$changed" | sed -n 's#^e2e/\(tests/[^/]*\.spec\.ts\)$$#\1#p'); do [ -f "e2e/$$f" ] && specs="$$specs $$f"; done; \
fi;
endef

e2e: build
	$(call playwright-both,--grep-invert @quarantine)

e2e-core: build
	$(call playwright-both,--grep @core --grep-invert @quarantine,$(e2e-changed-specs))

e2e-quarantine: build
	cd e2e && npx playwright test --project=chromium --grep @quarantine --retries=2 --pass-with-no-tests $(E2E_ARGS)

# The release smoke check's screenshots (#822, docs/dev/releasing.md): signs in to a RUNNING instance and writes one 1280 px
# PNG per smoke-check page to a directory outside the repository (default ~/.cache/tasmofleet-smoke/<UTC time>).
#   make smoke-shots SMOKE_URL=https://host/base SMOKE_USER=name [SMOKE_DEVICE=<id>] [SMOKE_OUT=<dir>]
# Needs the e2e dependencies once (make e2e-deps). The password is never an argument: TASMOFLEET_SMOKE_PASSWORD in the environment, else the first line of stdin.
# (Not USER: make takes that from the environment, and it would be the login name of the desktop.)
smoke-shots:
	@test -n "$(SMOKE_URL)" -a -n "$(SMOKE_USER)" || { echo "usage: make smoke-shots SMOKE_URL=<https://host/base> SMOKE_USER=<name> [SMOKE_DEVICE=<id>] [SMOKE_OUT=<dir>]  (password: TASMOFLEET_SMOKE_PASSWORD or stdin)" >&2; exit 2; }
	cd e2e && nice node smoke-shots.mjs --url "$(SMOKE_URL)" --user "$(SMOKE_USER)" $(if $(SMOKE_DEVICE),--device "$(SMOKE_DEVICE)") $(if $(SMOKE_OUT),--out "$(SMOKE_OUT)")

# Pixel comparison of our pages against the Claude Design prototype (design/v2/README.md). Not part of CI: the references (PROTO_REF_DIR, ~150 MB) live outside the repository and
# design/v2/ref-manifest.sha256 pins them. Runs the tool's self-test first, then every reference (or the
# entries whose owner or id contains a word of SCREENS, e.g. SCREENS=P2,device-console), with at most two
# pages at a time on the desktop. The report is e2e/test-results/visual/report.html. Expected to fail for
# every screen whose work package has not landed.
PROTO_REF_DIR ?=
VISUAL_WORKERS ?= 2
visual: build
	@test -n "$(PROTO_REF_DIR)" || { echo "set PROTO_REF_DIR=<dir with the Claude Design reference screenshots> (see design/v2/README.md)" >&2; exit 2; }
	rm -rf e2e/test-results/visual e2e/test-results/visual-shell e2e/test-results/visual-selftest
	cd e2e && PROTO_REF_DIR="$(PROTO_REF_DIR)" nice -n 10 npx playwright test --project=visual --workers=$(VISUAL_WORKERS) visual-selftest \
	  || { echo "visual: the tool's self-test failed, page results would mean nothing"; exit 1; }
	cd e2e && rc=0; VISUAL_STACKS=1 PROTO_REF_DIR="$(PROTO_REF_DIR)" SCREENS="$(SCREENS)" nice -n 10 npx playwright test --project=visual --workers=$(VISUAL_WORKERS) visual-v2 || rc=$$?; \
	node visual-report.mjs; exit $$rc

# The style guide in the repository (plan D18): one screenshot per /styleguide section, desktop and
# phone, light and dark, into docs/design/styleguide/ (embedded by docs/spec/design-system.md). Run it
# after changing a component and commit the images; a second run writes the same files.
# styleguide_doc_test.go fails when a section has no doc entry or no screenshot. Not part of CI.
styleguide-docs: build
	cd e2e && nice -n 10 npx playwright test --project=docs --workers=$(VISUAL_WORKERS) styleguide-docs

# Parity of a package that must not change how pages look (plan 4.2, WP F1): renders every page of the V0
# entry table (no clicks) at 1280/375 px, light and dark, once with binaries built from BASE (a commit) and
# once with the current ones, and compares the sets with tolerance 0. Fails on any differing pixel of a page that is stable in the base.
# The base is rendered twice: values the app invents per run (simulator ports, rows ordered by time) make
# some pages differ from themselves, and only pages that are stable in the base are decided by pixels.
# Both sides are built with VERSION=parity, because the About page prints the version.
# Output: e2e/parity/{base,base2,head,diff} (not under test-results: Playwright empties that directory on every run). Two pages at a time, like make visual;
# SCREENS narrows the pages as for make visual (e.g. SCREENS=settings-advanced,devices).
PARITY_TMP := $(shell mktemp -d -u /tmp/tasmofleet-parity.XXXXXX)
parity_out := $(CURDIR)/e2e/parity
visual-parity:
	@test -n "$(PROTO_REF_DIR)" || { echo "set PROTO_REF_DIR=<dir with the Claude Design reference screenshots> (see design/v2/README.md)" >&2; exit 2; }
	@test -n "$(BASE)" || { echo "usage: make visual-parity BASE=<commit>"; exit 2; }
	rm -rf $(parity_out); mkdir -p $(parity_out)
	git worktree add --detach "$(PARITY_TMP)" "$(BASE)"
	$(MAKE) build VERSION=parity
	cd "$(PARITY_TMP)" && $(MAKE) build VERSION=parity || { git worktree remove --force "$(PARITY_TMP)"; exit 1; }
	cd e2e && rc=0; \
	for run in base base2 head; do \
	  if [ $$run = head ]; then bins="$(CURDIR)/bin"; else bins="$(PARITY_TMP)/bin"; fi; \
	  rm -rf test-results/visual; \
	  E2E_BIN_DIR="$$bins" VISUAL_STACKS=1 PARITY_OUT="$(parity_out)/$$run" PROTO_REF_DIR="$(PROTO_REF_DIR)" SCREENS="$(SCREENS)" \
	    nice -n 10 npx playwright test --project=visual --workers=$(VISUAL_WORKERS) visual-parity || rc=$$?; \
	done; \
	git worktree remove --force "$(PARITY_TMP)"; \
	[ $$rc = 0 ] || exit $$rc; \
	node visual-parity.mjs "$(parity_out)/base" "$(parity_out)/base2" "$(parity_out)/head" "$(parity_out)/diff"

# The static demo for GitHub Pages (e2e/tests/demo-site.spec.ts): the design fixture fleet (60 simulated
# devices) rendered by the real binaries, every page an admin reaches by plain links saved as
# static HTML into dist/demo (not committed; the pages workflow builds and publishes it).
demo: build
	cd e2e && nice -n 10 npx playwright test --project=demo --workers=1 -g "static demo site"

# The GitHub Pages artifact (pages.yml): the website in site/ at the root, the demo in demo/ and in assets/
# the website's shared files and pictures. The favicon and wordmarks come from assets/branding and the Geist
# fonts with their licence from internal/web/static, so a logo or font change reaches the website (site/ keeps
# no copy); the screenshots and the animations come from demo-media, so they show the UI of the build that is
# published (#859). Fails when site/index.html is missing, so the root can never be
# published empty, and when the page or its stylesheet needs a file the artifact lacks (scripts/pages-check.mjs).
pages: demo demo-media
	test -f site/index.html || { echo "pages: site/index.html is missing" >&2; exit 1; }
	rm -rf dist/pages
	mkdir -p dist/pages
	cp -R site/. dist/pages/
	cp -R dist/demo dist/pages/demo
	mkdir -p dist/pages/assets
	cp assets/branding/favicon.svg assets/branding/wordmark.svg assets/branding/wordmark-dark.svg dist/pages/assets/
	cp internal/web/static/geist-latin.woff2 internal/web/static/geist-mono-latin.woff2 internal/web/static/geist-OFL.txt dist/pages/assets/
	cp -R dist/media/. dist/pages/assets/
	touch dist/pages/.nojekyll
	node scripts/pages-check.mjs dist/pages

# The website's pictures in dist/media (not committed; make pages publishes them as assets/, the README
# links the published files): screenshots of the cleaned-up fleet (DEMO_MEDIA) taken from a static demo
# of their own (dist/media-site, never published: the published demo uses documentation addresses) and
# the two animations (demo.webp: a firmware update of four devices; tour.webp: dashboard to device page, its
# backups and an update; recorded with Playwright, converted with ffmpeg through one filter).
demo-media: build
	@command -v ffmpeg >/dev/null || { echo "demo-media: ffmpeg is not installed (the animations are converted with it)" >&2; exit 1; }
	rm -rf dist/media dist/media-site
	mkdir -p dist/media
	cd e2e && DEMO_MEDIA=1 DEMO_OUT="$(CURDIR)/dist/media-site" DEMO_MEDIA_OUT="$(CURDIR)/dist/media" nice -n 10 npx playwright test --project=demo --workers=2
	for n in demo tour; do \
	  nice -n 10 ffmpeg -loglevel error -y -i e2e/test-results/$$n.webm \
	    -vf "fps=8,scale=960:-1:flags=lanczos" -c:v libwebp_anim -lossless 0 -q:v 60 -compression_level 6 -loop 0 dist/media/$$n.webp || exit 1; \
	done
	@ls -l dist/media

vuln:
	$(NICE) $(TOOL) govulncheck ./...

# Tasmota command catalogues (internal/tasmotacmd, docs/research/tasmota-command-catalogue.md): one
# catalogue per pinned Tasmota version, so the policy editor can judge a command against the
# firmware versions in the fleet (#269). The Tasmota source of a version is fetched by catalogue-src
# only (never by a test or a normal build), checked against its sha256 and unpacked next to the
# user's caches, not into the repository. To pin another version: add "version=sha256" to
# TASMOTA_PINS and run `make catalogue`; to drop one, remove it and delete its catalogue-*.json
# (catalogue-check fails on a file without a pin). The newest pin is the one used for a version
# newer than every pin.
TASMOTA_PINS ?= \
  12.5.0=0c89a141b0db569603f224248c45229c45ca8c5b8ef0d598e7343c78e874524d \
  13.4.0=869dc19e0e2c2f04e8eaa43f62e6486832b3f24e57c226fa4825502bee6a6885 \
  14.4.1=beb873eea61944fb9aaec8e0b943e21be7a6527723b2c2873b993c90e449d0ac \
  15.6.0=91365e7308ec45aee6e7bef8debfb78fbadf5315a1c5d7529ffd87de198b8d4f \
  16.0.0=d2812ba1b7a34c17dd32b4aab46de30a4f777a83ae5cce2c0d60176d34bf0f2c
# The GPIO function table (internal/tasmotacmd/gpio-<version>.json, #327) is generated from this one pin only.
GPIO_VERSION ?= 16.0.0
TASMOTA_CACHE ?= $(or $(XDG_CACHE_HOME),$(HOME)/.cache)/tasmofleet

catalogue-src:
	@set -e; for pin in $(TASMOTA_PINS); do v=$${pin%%=*}; sha=$${pin#*=}; src="$(TASMOTA_CACHE)/tasmota-$$v"; \
	if [ ! -f "$$src/.sha256" ] || [ "$$(cat "$$src/.sha256")" != "$$sha" ]; then \
	  rm -rf "$$src"; mkdir -p "$$src"; \
	  curl -fsSL --retry 3 -o "$$src.tar.gz" "https://github.com/arendst/Tasmota/archive/refs/tags/v$$v.tar.gz"; \
	  echo "$$sha  $$src.tar.gz" | sha256sum -c - || { echo "catalogue-src: sha256 mismatch: the upstream archive of v$$v changed (or the download is damaged); do not update its pin without reading why" >&2; rm -f "$$src.tar.gz"; exit 1; }; \
	  tar -xzf "$$src.tar.gz" -C "$$src" --strip-components=1 "Tasmota-$$v/tasmota"; \
	  rm -f "$$src.tar.gz"; echo "$$sha" > "$$src/.sha256"; \
	fi; done

# Regenerates the checked-in catalogues from the pinned sources (deterministic).
catalogue: catalogue-src
	@set -e; for pin in $(TASMOTA_PINS); do v=$${pin%%=*}; sha=$${pin#*=}; \
	$(NICE) $(GO) run ./cmd/tasmofleet-catalogue -src "$(TASMOTA_CACHE)/tasmota-$$v/tasmota" -version $$v -sha256 $$sha -out internal/tasmotacmd/catalogue-$$v.json; \
	if [ "$$v" = "$(GPIO_VERSION)" ]; then $(NICE) $(GO) run ./cmd/tasmofleet-catalogue -src "$(TASMOTA_CACHE)/tasmota-$$v/tasmota" -version $$v -sha256 $$sha -gpio-out internal/tasmotacmd/gpio-$$v.json; fi; done

# Fails when a checked-in catalogue differs from a regeneration, or a catalogue file has no pin (FULL tier).
catalogue-check: catalogue-src
	@set -e; tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; \
	for pin in $(TASMOTA_PINS); do v=$${pin%%=*}; sha=$${pin#*=}; \
	$(NICE) $(GO) run ./cmd/tasmofleet-catalogue -src "$(TASMOTA_CACHE)/tasmota-$$v/tasmota" -version $$v -sha256 $$sha -out "$$tmp" >/dev/null && \
	diff -u internal/tasmotacmd/catalogue-$$v.json "$$tmp" || { echo "catalogue-check: internal/tasmotacmd/catalogue-$$v.json is stale; run 'make catalogue' and commit it" >&2; exit 1; }; \
	if [ "$$v" = "$(GPIO_VERSION)" ]; then $(NICE) $(GO) run ./cmd/tasmofleet-catalogue -src "$(TASMOTA_CACHE)/tasmota-$$v/tasmota" -version $$v -sha256 $$sha -gpio-out "$$tmp" >/dev/null && \
	diff -u internal/tasmotacmd/gpio-$$v.json "$$tmp" || { echo "catalogue-check: internal/tasmotacmd/gpio-$$v.json is stale; run 'make catalogue' and commit it" >&2; exit 1; }; fi; done; \
	for f in internal/tasmotacmd/catalogue-*.json; do v=$${f#internal/tasmotacmd/catalogue-}; v=$${v%.json}; \
	case " $(TASMOTA_PINS) " in *" $$v="*) ;; *) echo "catalogue-check: $$f has no pin in TASMOTA_PINS" >&2; exit 1;; esac; done

# The anchors of the Tasmota docs' Commands page (the help links of the policy editor, #269): the page at
# a pinned commit of tasmota/docs, its sha256 checked, reduced to the ids and heading slugs a link can
# point to. A test fails when a link the editor builds is not in this list; catalogue-check's sibling
# docs-anchors-check fails when the list differs from the pinned page. Only the page's anchors are kept,
# none of its text.
TASMOTA_DOCS_COMMIT ?= 1c05b9917d284470332fedd8cade3a3f756b0e8b
TASMOTA_DOCS_SHA256 ?= e2f1a30c8723d60f0d09de349ca74a6a45c1e17844706dde2c388912d8bc1deb
DOCS_ANCHORS       := internal/tasmotacmd/docs-anchors.txt

define docs_anchors_gen
set -e; page=$$(mktemp); trap 'rm -f "$$page"' EXIT; \
curl -fsSL --retry 3 -o "$$page" "https://raw.githubusercontent.com/tasmota/docs/$(TASMOTA_DOCS_COMMIT)/docs/Commands.md"; \
echo "$(TASMOTA_DOCS_SHA256)  $$page" | sha256sum -c - >/dev/null || { echo "docs-anchors: sha256 mismatch for Commands.md at $(TASMOTA_DOCS_COMMIT)" >&2; exit 1; }; \
echo "# Anchors of docs/Commands.md of tasmota/docs at $(TASMOTA_DOCS_COMMIT) (sha256 $(TASMOTA_DOCS_SHA256)). Generated by make docs-anchors."; \
{ grep -o 'id="[^"]*"' "$$page" | sed 's/^id="//; s/"$$//'; \
  sed -n 's/^##\{1,3\} //p' "$$page" | tr 'A-Z' 'a-z' | sed 's/[^a-z0-9 _-]//g; s/ /-/g'; } | LC_ALL=C sort -u
endef

docs-anchors:
	@($(docs_anchors_gen)) > $(DOCS_ANCHORS)

docs-anchors-check:
	@tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; ($(docs_anchors_gen)) > "$$tmp" && diff -u $(DOCS_ANCHORS) "$$tmp" || { echo "docs-anchors-check: $(DOCS_ANCHORS) differs from the pinned page; run 'make docs-anchors'" >&2; exit 1; }

build:
	CGO_ENABLED=0 $(NICE) $(GO) build $(BUILDFLAGS) -ldflags '$(LDFLAGS)' -o $(BIN)/tasmofleet ./cmd/tasmofleet
	CGO_ENABLED=0 $(NICE) $(GO) build $(BUILDFLAGS) -o $(BIN)/tasmofleet-devenv ./cmd/tasmofleet-devenv

# Native release archives (#472, tools/dist.sh): static linux/amd64 and linux/arm64 binaries as tar.gz plus
# SHA256SUMS in DIST. VERSION=X.Y.Z (no v, as the image tag) is required; the default (git describe) is refused.
# release.yml runs it in the job "binaries" and attaches the files to the GitHub release.
DIST ?= dist/release
dist:
	VERSION='$(VERSION)' LDFLAGS='$(LDFLAGS)' BUILDFLAGS='$(BUILDFLAGS)' GO='$(GO)' DIST='$(DIST)' $(NICE) tools/dist.sh

image:
	docker build --build-arg VERSION=$(VERSION) -t tasmofleet:$(VERSION) .

# Release guard: fails when CHANGELOG.md has no "## X.Y.Z" section for TAG (vX.Y.Z).
# The heading is "## X.Y.Z (date)" or, for a named release, "## X.Y.Z "Name" (date)".
# The tag build in the CI image workflow calls it.
changelog-check:
	@test -n "$(TAG)" || { echo "usage: make changelog-check TAG=vX.Y.Z" >&2; exit 2; }
	@v='$(TAG)'; v=$${v#v}; \
	grep -Eq "^## $$(printf '%s' "$$v" | sed 's/[.]/[.]/g')( \"[^\"]+\")?( \(.*\))?$$" CHANGELOG.md || { \
		echo "CHANGELOG.md has no section '## $$v' for tag $(TAG): run make changelog-assemble first (docs/dev/releasing.md)" >&2; exit 1; }

# The release commit rides in the merge train (docs/dev/releasing.md, #556): when CHANGELOG.md has a
# "## X.Y.Z ..." section that BASE does not have, run the tag guards for that tag now, so the tag run
# finds nothing new. pr.yml runs it on every PR; the maintainer can run it before pushing a train.
# Nothing to check (no new section) passes. A section BASE already has is not checked again: an edit of an
# old heading (a date, a name) must not run the patch guard of a release that shipped long ago.
release-pr-check:
	@test -n "$(BASE)" || { echo "usage: make release-pr-check BASE=<base commit>" >&2; exit 2; }
	@git rev-parse -q --verify "$(BASE)^{commit}" >/dev/null || { echo "release-pr-check: BASE $(BASE) is not a commit" >&2; exit 2; }
	@set -e; \
	sections() { sed -nE 's/^## ([0-9]+\.[0-9]+\.[0-9]+[^ ]*).*/\1/p'; }; \
	old=$$(git show "$(BASE):CHANGELOG.md" | sections); \
	versions=; for v in $$(sections < CHANGELOG.md); do printf '%s\n' "$$old" | grep -qxF "$$v" || versions="$$versions $$v"; done; \
	[ -n "$$versions" ] || { echo "release-pr-check: no new release section in CHANGELOG.md"; exit 0; }; \
	for v in $$versions; do \
		echo "release-pr-check: new section $$v, checking tag v$$v"; \
		$(MAKE) --no-print-directory changelog-check TAG="v$$v"; \
		$(MAKE) --no-print-directory migration-guard TAG="v$$v"; \
	done

# Changelog fragments (#527): every change adds changes/unreleased/<issue>-<slug>.md instead of editing
# CHANGELOG.md. The release commit assembles them into the new section and deletes them. NAME defaults to the
# name of the same minor's section (patch); a new minor needs it. DATE defaults to today (Europe/Berlin).
# CL_VERSION, not VERSION: VERSION is the build variable above and always set.
changelog-assemble:
	@test -n "$(CL_VERSION)" || { echo 'usage: make changelog-assemble CL_VERSION=X.Y.Z [NAME="..."] [DATE=YYYY-MM-DD]' >&2; exit 2; }
	node scripts/changelog-assemble.mjs assemble --version "$(CL_VERSION)" $(if $(NAME),--name "$(NAME)") $(if $(DATE),--date "$(DATE)")

# Validates every fragment in changes/unreleased/.
changelog-fragments-check:
	@node scripts/changelog-assemble.mjs check

# PR gate (pr.yml; CODE=false for docs-only PRs checks only validity): a PR that changes code adds a fragment, is the release commit, or opts out in its body (PR_BODY).
changelog-fragment-gate:
	@test -n "$(BASE)" || { echo "usage: make changelog-fragment-gate BASE=<base commit> [CODE=false]" >&2; exit 2; }
	@node scripts/changelog-assemble.mjs gate --base "$(BASE)" --code "$(or $(CODE),true)"

# Prints the GitHub release title for TAG: TasmoFleet X.Y.Z "Name" when the CHANGELOG
# heading carries a name, TasmoFleet X.Y.Z otherwise.
changelog-title: changelog-check
	@v='$(TAG)'; v=$${v#v}; \
	name=$$(grep -E "^## $$(printf '%s' "$$v" | sed 's/[.]/[.]/g') \"[^\"]+\"" CHANGELOG.md | head -n1 | sed -E 's/^[^"]*"([^"]+)".*$$/\1/'); \
	if [ -n "$$name" ]; then echo "TasmoFleet $$v \"$$name\""; else echo "TasmoFleet $$v"; fi

# Release guard: a patch release (vX.Y.Z, Z>0) never adds or changes a database migration.
# Fails when internal/store/migrations/ differs between vX.Y.0 and REV (default HEAD).
migration-guard:
	@test -n "$(TAG)" || { echo "usage: make migration-guard TAG=vX.Y.Z [REV=<commit>]" >&2; exit 2; }
	@v='$(TAG)'; v=$${v#v}; v=$${v%%-*}; z=$${v##*.}; base=v$${v%.*}.0; \
	if [ "$$z" -eq 0 ]; then exit 0; fi; \
	git rev-parse -q --verify "refs/tags/$$base^{commit}" >/dev/null || { \
		echo "patch release $(TAG) needs tag $$base to compare migrations against, but it does not exist" >&2; exit 1; }; \
	changed=$$(git diff --name-only "$$base..$(or $(REV),HEAD)" -- internal/store/migrations/); \
	if [ -n "$$changed" ]; then \
		echo "patch release $(TAG) changes database migrations since $$base (a schema change means a new minor version):" >&2; \
		echo "$$changed" >&2; exit 1; fi

# Append-only guard (#595): fails when a migration file that exists at the newest release tag in the
# history of REV was modified, renamed or deleted since (additions pass); without REV the working tree
# is checked. It needs the tags and fails without them (CI: fetch-depth 0; locally git fetch --tags). The tag job passes TAG so the tag under test is not its own baseline. Logic and
# tests: tools/migration-append-only.sh, scripts/migration-append-only.test.mjs.
migration-append-only:
	@tools/migration-append-only.sh "$(TAG)" "$(REV)"

# Prints the body of the CHANGELOG.md section for TAG (the GitHub release notes).
changelog-notes: changelog-check
	@v='$(TAG)'; v=$${v#v}; \
	awk -v v="$$v" '$$0 == "## " v || index($$0, "## " v " ") == 1 { on = 1; next } \
		on && /^## / { exit } on' CHANGELOG.md

clean:
	rm -rf $(BIN) e2e/test-results e2e/playwright-report
