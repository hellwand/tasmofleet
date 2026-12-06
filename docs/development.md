# Development

```sh
make check   # every FAST gate except e2e: templ, fmt, vet, golangci-lint, deadcode, unit and integration tests, script tests, doc references, migration and fragment checks, govulncheck, build (`check` in the Makefile)
make quick   # between two edits: the packages changed since origin/main and their importers only
make ci      # check plus race, mutation, all e2e and the catalogue check (no quarantine, image or HA app runs)
make demo    # the static demo (dist/demo); make demo-media the website's pictures (dist/media); make pages the whole Pages artifact
```

Building the image yourself: a plain `docker build` has no git history, so it reports
`<last release>+dev`. Pass the version to get the release and the commit:
`docker build --build-arg VERSION=$(git describe --tags) -t tasmofleet .` (for example
`v0.15.2-3-gabc1234`). `make image` does this and tags the image `tasmofleet:<git describe --tags --always --dirty>`.

Requires Go 1.27, Node.js (`make check` runs the script tests and the fragment check) and Python 3. Fetch the tags once
(`git fetch --tags`): the migration guard of `make check` fails without them. The e2e tests also need `make e2e-deps`, then
`npx playwright install chromium` once. See [CONTRIBUTING.md](../CONTRIBUTING.md) and
[CLAUDE.md](../CLAUDE.md) (rules for AI agents and humans).
