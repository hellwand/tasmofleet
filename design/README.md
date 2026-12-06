# Design prototype and tools

**What binds the app:** the page `/styleguide` (open to every signed-in user, linked from About;
built from the real partials) and `docs/spec/design-system.md`. `v2/` stays binding for the
tokens (`internal/web/tokens_test.go`) and the pixel comparison (`make visual`). The app does not
read this folder at build time; tests read `v2/prototype-tokens.css` and `v2/ref-manifest.sha256`.

| Path | What |
| --- | --- |
| `v2/` | The Claude Design prototype the UI was ported from (design v2): `template.html`, `prototype-tokens.css` (pinned token lines), the reference manifest for the pixel comparison (`make visual`); see `v2/README.md` |
| `tools/v2-fixture.mjs` | Generates `testdata/design/v2-fixture.json`, the fleet the devenv shows with `-design-fixture` (checked by `e2e/tests/visual-tool.spec.ts`) |
| `tools/brand-icons.sh` | Regenerates the raster icons from `assets/branding/logo.svg` |

The v1 design system (the `ds-bundle` upload root, its build scripts and the Claude Design sync
notes) was removed on 2026-10-30; it is in the git history before that date.
