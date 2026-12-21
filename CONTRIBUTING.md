# Contributing

Thanks for your interest. TasmoFleet is pre-1.0 and maintained by one person, so
please open an issue before larger changes to agree on the approach.

- **Questions and ideas:** use [Discussions](https://github.com/hellwand/tasmofleet/discussions)
  (Q&A, Ideas). An idea that is agreed on becomes an issue.
- **Bugs:** open an issue with the version, what you did, what you expected and
  what happened. Logs help; remove passwords and addresses you do not want to share.
  The version is shown in the status bar at the bottom of every page and on the About page; it is the first thing to
  quote. A build from the `edge` image reads like `0.15.2+edge (0123456)`.
- **Pull requests:** one topic per PR, against `main`. CI (`.github/workflows/pr.yml`)
  must be green. Run `make check` locally first; for UI changes also `make e2e-core` and the affected e2e specs.
- **Branch names** in this repository follow one scheme, `<type>-<issue>-<slug>` (for example
  `fix-1749-two-relays`), see [Names](docs/dev/pull-requests.md#names). In your fork, name them as you like.
- **Rules:** [CLAUDE.md](CLAUDE.md) is the working guide for humans and AI agents
  alike (a short router; details in [docs/dev](docs/dev/ground-rules.md)): test first (tests say why the behaviour matters), no network in tests (use
  the Tasmota simulator), package boundaries, safety rules that must never regress,
  and the changelog rule (add a fragment file under
  [changes/unreleased/](changes/README.md), not a line in CHANGELOG.md; changes that come from an outside PR or report are
  credited as `(#N, thanks @handle)`).
- **AI-assisted contributions** are welcome; say so in the PR and make sure you
  have read and tested what you submit.
- **Conduct:** everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
- **License:** contributions are accepted under the project license,
  [AGPL-3.0-or-later](LICENSE).
