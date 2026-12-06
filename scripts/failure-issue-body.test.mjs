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
