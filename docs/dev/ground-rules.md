# Ground rules

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md). Read the parts of the spec you need
(`docs/spec/2026-10-18-tasmofleet-design.md`).

- **English only** in everything committed: code, comments, docs, commit messages, test names.
- **Test first.** Write the failing test, then the code. Tests say _why_ the behaviour
  matters (a comment or the test name), not just what it does. A test that cannot fail
  when the business rule changes is wrong.
- **No network in unit tests.** Only loopback listeners the test itself starts
  (`httptest`, the simulator, the embedded MQTT broker, the mock OIDC provider). Nothing
  reaches the internet, a real broker or a real device. Integration tests (build tag
  `integration`) follow the same rule.
- **Stay inside your change's scope.** You may read everything, but change only the
  packages your change is about. If a contract (interface or type
  in `internal/model` or another package's exported API) has to change, stop and
  report it instead of editing it. Contract changes go through the spec.
- **Minimal dependencies.** The allowed modules are listed in the spec ("Dependencies").
  Adding one needs a written justification in the spec in the same change.
- **Fail loud.** Never report "done" or "tests pass" if anything was skipped. No
  `t.Skip` without an issue reference, except a skip for a missing environment or platform precondition that names the
  reason (for example `DECODER_PATH not set`) and is turned into a failure in CI where it matters (`REQUIRE_DECODER`). No ignored errors (`_ =` only with a comment
  saying why).
- **Match conventions.** gofmt, `log/slog` for logging, `errors.Is/As`, context on every
  I/O call, table tests, `t.TempDir()` for files.

## Text shown to people

Cheap rules that keep a later translation mechanical (#1465). The UI stays English only for now.

- **Whole sentences with placeholders, never joined fragments.** Right: `fmt.Sprintf("Moved %d devices to %s.", n, group)`.
  Wrong: `"Moved " + strconv.Itoa(n) + " devices"`. The same in templ: one sentence with its values
  inside, not `<span>Moved</span> { n } <span>devices</span>`. Plurals get two whole sentences, not a
  suffix glued on. In the web package the count forms live in `internal/web/msg.go` (`msgBackupTitle(n)`:
  "Back up 1 device" and "Back up 5 devices"); `plural()` in `web.go` is not used for new text, and
  `TestPluralDoesNotGrow` fails when the number of its calls grows. The same in `select.js`: its sentences are the
  `MSG` table, one per count form, with `{placeholders}`.
- **Error and status messages live in one place per package:** a small set of named messages or functions
  (`errDeviceBusy`, `msgMoved(n, group)`), not string literals scattered through the handlers.
- **New audit and history entries:** structured events (code plus parameters) are not decided yet (#1466);
  until then write them like any other message above.
