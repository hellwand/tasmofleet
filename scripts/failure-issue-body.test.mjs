// tools/failure-issue-body.sh writes the body of the issue that a failed nightly or weekly run opens (#465). The
// body is what a person reads first, so it must say WHERE the run failed, not only which job: the ha-app job is one
// workflow step that runs a 20 minute script, and its entry used to show the job name alone. A fake `gh` and a fake
// `curl` serve fixtures, so the tests need no network and no token. The fake gh fails loudly on every call that is
// not a read (an issue create or comment): the script must stay safe to run by hand against a past run.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  readFileSync,
  existsSync,
  chmodSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const script = join(
  dirname(fileURLToPath(import.meta.url)),
  "..",
  "tools",
  "failure-issue-body.sh",
);
const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

const fakeGh = `#!/usr/bin/env node
const fs = require("fs");
const state = process.env.STATE;
const args = process.argv.slice(2);
const line = args.join(" ");
fs.appendFileSync(state + "/gh.log", line + "\\n");
const out = (f) => { process.stdout.write(fs.readFileSync(state + "/" + f, "utf8")); process.exit(0); };
if (args[0] === "auth" && args[1] === "token") { process.stdout.write("faketoken\\n"); process.exit(0); }
if (args[0] === "run" && args[1] === "view" && args.includes("--json")) out("jobs.json");
if (args[0] === "run" && args[1] === "list") out("prev.json");
if (args[0] === "api" && /^repos\\/[^/]+\\/[^/]+\\/actions\\/runs\\/\\d+$/.test(args[1])) out("run.json");
if (args[0] === "api" && /\\/compare\\//.test(args[1])) out("compare.json");
fs.writeFileSync(state + "/unexpected", line);
process.stderr.write("fake gh: unexpected call " + line + "\\n");
process.exit(99);
`;
// The job log of GitHub: every line starts with a timestamp, the runner's colour codes stay in.
const fakeCurl = `#!/usr/bin/env node
const fs = require("fs");
const state = process.env.STATE;
const args = process.argv.slice(2);
fs.appendFileSync(state + "/curl.log", args.join(" ") + "\\n");
const m = args.join(" ").match(/actions\\/jobs\\/(\\d+)\\/logs/);
const f = m && state + "/logs/" + m[1] + ".log";
if (!f || !fs.existsSync(f)) process.exit(22);
process.stdout.write(fs.readFileSync(f, "utf8"));
`;

const t0 = "2026-12-05T16:00:00Z";
const job = (databaseId, name, conclusion, minutes, steps = []) => ({
  databaseId,
  name,
  conclusion,
  startedAt: t0,
  completedAt: new Date(Date.parse(t0) + minutes * 60000)
    .toISOString()
    .replace(/\.\d+Z$/, "Z"),
  steps: steps.map(([n, c]) => ({ name: n, conclusion: c })),
});
const stamped = (lines) =>
  lines.map((l) => `2026-12-05T16:10:00.1234567Z ${l}\n`).join("");

function run({ jobs, logs = {}, prev = "", commits = [], env = {} }) {
  const dir = mkdtempSync(join(tmpdir(), "failure-body-test-"));
  made.push(dir);
  for (const [n, body] of [
    ["gh", fakeGh],
    ["curl", fakeCurl],
  ]) {
    writeFileSync(join(dir, n), body);
    chmodSync(join(dir, n), 0o755);
  }
  mkdirSync(join(dir, "logs"));
  for (const [id, lines] of Object.entries(logs))
    writeFileSync(join(dir, "logs", `${id}.log`), stamped(lines));
  writeFileSync(join(dir, "jobs.json"), JSON.stringify({ jobs }));
  writeFileSync(
    join(dir, "prev.json"),
    JSON.stringify(prev ? [{ headSha: prev }] : []),
  );
  writeFileSync(
    join(dir, "run.json"),
    JSON.stringify({
      path: ".github/workflows/nightly.yml",
      head_sha: "cafe1234cafe1234",
      html_url: "https://example.invalid/runs/1",
    }),
  );
  writeFileSync(
    join(dir, "compare.json"),
    JSON.stringify({
      commits: commits.map(([sha, msg]) => ({ sha, commit: { message: msg } })),
    }),
  );
  const tmp = join(dir, "tmp");
  mkdirSync(tmp);
  const r = spawnSync("bash", [script, "1", "owner/repo"], {
    encoding: "utf8",
    timeout: 30000,
    env: {
      ...process.env,
      PATH: `${dir}:${process.env.PATH}`,
      STATE: dir,
      TMPDIR: tmp,
      GH_TOKEN: "",
      ...env,
    },
  });
  const file = (n) =>
    existsSync(join(dir, n)) ? readFileSync(join(dir, n), "utf8") : "";
  return { ...r, gh: file("gh.log"), curl: file("curl.log"), unexpected: file("unexpected") };
}

// Pins the behaviour that moved out of _failure-issue.yml unchanged (the move is not what #465 fixes, so this test
// does not fail without the fix): the failed tests of a failed job, the minutes of a job that hit its timeout, the
// commits since the last green run, and nothing but reads.
test("pins the moved body: failed tests, a timeout with its minutes, the commits since green, reads only", () => {
  const r = run({
    jobs: [
      job(11, "checks / e2e all (3/3)", "failure", 12),
      job(12, "race (1/2)", "cancelled", 30),
      job(13, "lint", "success", 3),
    ],
    logs: {
      11: [
        "  1) [chromium] > tests/a.spec.ts:10:1 > opens the list ──────",
        "  --- FAIL: TestSomething (0.01s)",
        "plain noise",
      ],
    },
    prev: "1111111aaaaaaa",
    commits: [["2222222bbbbbbb", "fix: a thing\n\nbody"]],
  });
  assert.equal(r.unexpected, "", r.stderr);
  assert.equal(r.status, 0, r.stderr);
  assert.match(r.stdout, /^Run: https:\/\/example\.invalid\/runs\/1\n/);
  assert.match(r.stdout, /- checks \/ e2e all \(3\/3\)/);
  assert.match(r.stdout, /`\[chromium\] > tests\/a\.spec\.ts:10:1 > opens the list`/);
  assert.match(r.stdout, /`--- FAIL: TestSomething \(0\.01s\)`/);
  assert.match(r.stdout, /- race \(1\/2\): cancelled after 30 min, it hit its job timeout/);
  assert.doesNotMatch(r.stdout, /lint/);
  assert.doesNotMatch(r.stdout, /plain noise/);
  assert.match(r.stdout, /since the last green scheduled run \(1111111\):\n\n- 2222222 fix: a thing\n/);
  assert.doesNotMatch(r.gh, /issue/);
});

test("without a previous green run there is no commits section", () => {
  const r = run({ jobs: [job(11, "lint", "failure", 3)] });
  assert.equal(r.status, 0, r.stderr);
  assert.doesNotMatch(r.stdout, /Commits on main/);
});

// The tests below are the fix of #465: they fail on the body that only listed job names and test lines.
test("a failed job names the step that failed, and not the steps that passed", () => {
  // Why: "Home Assistant app in a Supervisor (devcontainer)" is one job whose work is one step; the issue has to say
  // which step went red or the reader opens every log. A passing step in the list would send them to the wrong one.
  const r = run({
    jobs: [
      job(21, "Home Assistant app in a Supervisor (devcontainer)", "failure", 20, [
        ["Set up job", "success"],
        ["Run actions/checkout@v7", "success"],
        ["install, ingress, watchdog, hot backup and restore in the Supervisor", "failure"],
        ["Post Run actions/checkout@v7", "success"],
      ]),
    ],
  });
  assert.equal(r.status, 0, r.stderr);
  assert.match(
    r.stdout,
    /- Home Assistant app in a Supervisor \(devcontainer\): failed in step `install, ingress, watchdog, hot backup and restore in the Supervisor`\n/,
  );
  assert.doesNotMatch(r.stdout, /Set up job|checkout/);
  assert.equal(r.unexpected, "");
});

test("several failed steps are all named", () => {
  const r = run({
    jobs: [job(22, "checks / unit", "failure", 5, [["go test", "failure"], ["upload logs", "failure"], ["lint", "success"]])],
  });
  assert.match(r.stdout, /- checks \/ unit: failed in step `go test`, `upload logs`\n/);
});

test("a job that hit its timeout names the step that was stopped, and its log is read for the phase", () => {
  // Why: a cancelled step is how a job timeout shows. The ha-app script prints its phase line when it is stopped,
  // so the issue can say "stopped in step X, in phase restore" for a run that never finished.
  const r = run({
    jobs: [
      job(31, "Home Assistant app in a Supervisor (devcontainer)", "cancelled", 30, [
        ["Set up job", "success"],
        ["install, ingress, watchdog, hot backup and restore in the Supervisor", "cancelled"],
      ]),
    ],
    logs: {
      31: [
        "== 3. backup, uninstall, install, restore",
        "ha-app-devcontainer-test: FAILED in phase restore",
      ],
    },
  });
  assert.equal(r.status, 0, r.stderr);
  assert.match(
    r.stdout,
    /- Home Assistant app in a Supervisor \(devcontainer\): cancelled after 30 min, it hit its job timeout, stopped in step `install, ingress, watchdog, hot backup and restore in the Supervisor`\n/,
  );
  assert.match(r.stdout, /\n {2}- `ha-app-devcontainer-test: FAILED in phase restore`\n/);
});

test("the phase line of the Home Assistant app job is copied from the log, once, and only that exact line", () => {
  // Why: the phase is a constant name, so it is safe to copy; a line that merely mentions it, or carries more text
  // (command output), must not reach the issue.
  const r = run({
    jobs: [job(41, "ha", "failure", 9, [["run it", "failure"]])],
    logs: {
      41: [
        "FAIL: restore of backup abc failed",
        "ha-app-devcontainer-test: FAILED in phase readyz",
        "ha-app-devcontainer-test: FAILED in phase readyz",
        "ha-app-devcontainer-test: FAILED in phase readyz and a secret=hunter2",
        "echo ha-app-devcontainer-test: FAILED in phase backup",
      ],
    },
  });
  assert.equal(
    r.stdout.match(/FAILED in phase/g).length,
    1,
    r.stdout,
  );
  assert.match(r.stdout, /`ha-app-devcontainer-test: FAILED in phase readyz`/);
  assert.doesNotMatch(r.stdout, /hunter2|abc failed/);
});

test("a job without steps in the answer is still listed by its name", () => {
  const r = run({ jobs: [{ ...job(51, "setup", "failure", 1), steps: undefined }] });
  assert.equal(r.status, 0, r.stderr);
  assert.match(r.stdout, /^- setup\n/m);
});

test("when the log budget is spent, later jobs are listed without their log and say so", () => {
  // Why: the issue job has five minutes. Eight cancelled mutation shards with a slow log each must not stop the
  // body from being posted, so the logs have a budget and the names and steps always come out.
  const r = run({
    jobs: [job(61, "mutation (1/8)", "cancelled", 30, [["mutate", "cancelled"]])],
    logs: { 61: ["--- FAIL: TestX (0.00s)"] },
    env: { LOG_BUDGET_SECONDS: "0" },
  });
  assert.equal(r.status, 0, r.stderr);
  assert.match(r.stdout, /- mutation \(1\/8\): cancelled after 30 min, it hit its job timeout, stopped in step `mutate`\n {2}- \(log not read/);
  assert.equal(r.curl, "", "no log was fetched");
});
