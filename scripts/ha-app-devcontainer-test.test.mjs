// tools/ha-app-devcontainer-test.sh drives a real Supervisor in a throwaway devcontainer (nightly only). Its step 3
// (backup, uninstall, install, restore) failed once with "Backup does not exist" right after a successful backup
// (#833). That was no race: the script scraped the slug out of the `ha` CLI's YAML output, and the CLI quotes a
// string that YAML would read as a number, so a slug of only digits (03148410, about 2 percent of all slugs) reached
// the restore with literal double quotes. A fake `docker` stands in for the devcontainer, the Supervisor and the
// `ha` CLI, so the tests need no network, no container and no real waiting. The fake CLI mirrors the real one in
// the one way that matters: without --raw-json it prints YAML with the quoting of go.yaml.in/yaml/v3 (the CLI's
// client/yaml.go); with --raw-json it prints the Supervisor's JSON. Its restore, like the Supervisor's
// (supervisor/api/backups.py), only knows the slug that the create call returned.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import {
  mkdtempSync,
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
  "ha-app-devcontainer-test.sh",
);
const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

// Answers every call the script makes; a call it does not know fails loudly and leaves a marker, so a mismatch
// between the fake and the script ends the test instead of hanging in one of the script's retry loops.
const fakeDocker = `#!/usr/bin/env node
const fs = require("fs");
const state = process.env.STATE;
const args = process.argv.slice(2);
const line = args.join(" ");
fs.appendFileSync(state + "/docker.log", line + "\\n");
const read = (n) => fs.readFileSync(state + "/" + n, "utf8").trim();
// A test switches one failure on by writing its name to the file "fail" in the state directory.
const failure = fs.existsSync(state + "/fail") ? read("fail") : "";
const ok = (s = "") => { process.stdout.write(s); process.exit(0); };
const bad = (msg, code = 1) => { process.stderr.write(msg + "\\n"); process.exit(code); };

// Would the YAML encoder write this string with quotes? True for what a plain scalar would resolve to as an
// integer or a float (a float that overflows stays a string).
const yamlQuotes = (s) => /^[0-9]+$/.test(s) || (/^[0-9]+e[0-9]+$/.test(s) && Number.isFinite(Number(s)));

function ha(a) {
  const raw = a.includes("--raw-json");
  const [c1, c2] = a;
  if (c1 === "backups" && c2 === "new") {
    const mode = read("create-mode");
    if (mode === "no-slug") return ok(raw ? '{"result":"ok","data":{}}\\n' : "result: ok\\n");
    const slug = read("slug");
    fs.writeFileSync(state + "/created", slug);
    if (raw) return ok(JSON.stringify({ result: "ok", data: { slug } }) + "\\n");
    return ok("slug: " + (yamlQuotes(slug) ? '"' + slug + '"' : slug) + "\\n");
  }
  if (c1 === "backups" && c2 === "restore") {
    if (failure === "restore") bad("Error: restore failed");
    if (a[2] !== fs.readFileSync(state + "/created", "utf8")) {
      bad("Error: Backup does not exist");
    }
    fs.writeFileSync(state + "/restored", a[2]);
    return ok();
  }
  if (c1 === "store" && c2 === "apps") return ok("- slug: local_tasmofleet\\n");
  if (c1 === "apps" && c2 === "info") {
    // config.yaml of phase 1 (a reverted file): no ingress, the direct port on, a webui link
    if (failure === "no-ingress") {
      return ok(["name: TasmoFleet", "stage: experimental", "webui: https://[HOST]:8080", "network:", "  8080/tcp: 8080", "  80/tcp: 8081", "options:", "- name: initial_admin_password", ""].join("\\n"));
    }
    return ok(["name: TasmoFleet", "stage: experimental", "webui: null", "ingress: true", "ingress_port: 8099", "ingress_entry: /api/hassio_ingress/faketoken", "watchdog: true", "network:", "  8080/tcp: null", "  80/tcp: 8081", "options:", "- name: initial_admin_password", ""].join("\\n"));
  }
  if (c1 === "apps" && c2 === "logs") return ok("created the initial admin account from INITIAL_ADMIN_PASSWORD\\nmsg=\\\"ingress listening\\\" addr=[::]:8099 peer=172.30.32.2\\n" + (fs.existsSync(state + "/restored") && failure !== "no-copy" ? "msg=\\"restored from a Home Assistant backup\\"\\n" : ""));
  // the Supervisor never comes up: the script's bounded retry loop keeps waiting
  if (failure === "no-supervisor" && c1 === "store" && c2 === "reload") bad("Error: no supervisor");
  // a command that hangs: what the step timeout really finds. It leaves a marker so the test signals it only now.
  if (failure === "hang-supervisor" && c1 === "store" && c2 === "reload") {
    fs.writeFileSync(state + "/hanging", "1");
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 60000);
    process.exit(0);
  }
  if ((c1 === "store" && c2 === "reload") || (c1 === "apps" && ["install", "uninstall", "start", "stop", "restart"].includes(c2))) return ok();
  fs.writeFileSync(state + "/unexpected", line);
  bad("fake docker: unexpected ha " + a.join(" "), 99);
}

const i = args.indexOf("hassio_cli");
if (i >= 0 && args[i + 1] === "ha") ha(args.slice(i + 2));
// the Supervisor API through the CLI container: the path is in the wget command line
if (i >= 0 && args[i + 1] === "sh") {
  if (line.includes("/ingress/panels")) ok('{"result":"ok","data":{"panels":{"local_tasmofleet":{"title":"TasmoFleet","icon":"mdi:lightbulb-group","admin":true,"enable":true}}}}');
  if (line.includes("/supervisor/info")) ok(JSON.stringify({ result: "ok", data: { version: failure === "old-supervisor" ? "2026.10.3" : "2026.12.0" } }));
  // the Network option that opens the direct port
  if (line.includes('"network"')) fs.writeFileSync(state + "/direct-port", "1");
  ok('{"result":"ok"}');
}
// tools/ha-app-ingress-check.py in the Core container: the mode is the argument after "-"
if (args.includes("python3")) {
  const mode = args[args.indexOf("python3") + 2];
  if (failure === mode + "-check") bad("FAIL: the fake " + mode + " check failed");
  ok("ok: fake " + mode + "\\n");
}
if (args[0] === "exec" && line.includes("State.StartedAt")) {
  // a restart changes the start time: the watchdog window must notice
  const n = Number(fs.existsSync(state + "/starts") ? read("starts") : 0);
  fs.writeFileSync(state + "/starts", String(n + 1));
  if (failure === "cold" && fs.existsSync(state + "/created")) ok("2026-01-01T01:00:00Z\\n");
  ok(failure === "restart" ? "2026-01-01T00:00:0" + n + "Z\\n" : "2026-01-01T00:00:00Z\\n");
}
if (args[0] === "exec" && line.includes("ls -d") && line.includes("ha-backup")) failure === "copy-left" ? ok("/data/ha-backup\\n") : bad("ls: no such file", 2);
if (args[0] === "exec" && line.includes("State.Running")) ok("true\\n");
if (args[0] === "exec" && line.includes("NetworkSettings.Networks")) ok("172.30.33.0\\n");
if (args[0] === "exec" && args.includes("sha256sum")) {
  if (failure === "sha256sum") bad("sha256sum: no such file", 1);
  const n = Number(fs.existsSync(state + "/hashes") ? read("hashes") : 0);
  fs.writeFileSync(state + "/hashes", String(n + 1));
  // before, the fresh install, after the restore: the restore brings the original back
  ok(["aaaa", "bbbb", "aaaa"][n] + "  /secret.key\\n");
}
if (args[0] === "exec" && args.includes("curl")) {
  // the direct port answers only after the Network option (a run with the port open from the start fails)
  if (line.includes(":8080/readyz")) ok(fs.existsSync(state + "/direct-port") || failure === "direct-port-open" ? "200" : "000");
  ok("200");
}
if (args[0] === "rm" || (args[0] === "volume" && args[1] === "rm")) ok();
// everything else the script asks the devcontainer's own Docker: run, info, inspect, tag, push, load, ps, logs
if (["run", "save", "exec"].includes(args[0])) {
  if (args.includes("load")) fs.readFileSync(0);
  ok(args.includes("inspect") ? "ghcr.io/home-assistant/supervisor:test\\n" : "");
}
fs.writeFileSync(state + "/unexpected", line);
bad("fake docker: unexpected call " + line, 99);
`;
const fakeCurl = `#!/bin/sh
exit 0
`;

// Sets up the state directory and the fakes; `fail` is the failure the fake docker plays (see above).
function setup(opts) {
  const { slug, createMode = "ok", fail = "" } = opts;
  const dir = mkdtempSync(join(tmpdir(), "ha-dev-test-"));
  made.push(dir);
  for (const [n, body] of [
    ["docker", fakeDocker],
    ["curl", fakeCurl],
  ]) {
    writeFileSync(join(dir, n), body);
    chmodSync(join(dir, n), 0o755);
  }
  writeFileSync(join(dir, "slug"), slug);
  writeFileSync(join(dir, "create-mode"), createMode);
  if (fail) writeFileSync(join(dir, "fail"), fail);
  const tmp = join(dir, "tmp");
  spawnSync("mkdir", [tmp]);
  const env = {
    ...process.env,
    PATH: `${dir}:${process.env.PATH}`,
    STATE: dir,
    TMPDIR: tmp,
    // the watchdog window is 270 s in a real run; the fakes need none (the knob of the script exists for this)
    DEVC_WATCHDOG_WINDOW: opts.window ?? "0",
  };
  const file = (n) =>
    existsSync(join(dir, n)) ? readFileSync(join(dir, n), "utf8") : "";
  return { dir, env, file };
}

function run(opts) {
  const { env, file } = setup(opts);
  const r = spawnSync("bash", [script, "tasmofleet-ha:test"], {
    encoding: "utf8",
    // The script's retry loops run for minutes when a command keeps failing: fail the test instead of hanging.
    timeout: 30000,
    env,
  });
  return {
    ...r,
    docker: file("docker.log"),
    restored: file("restored"),
    unexpected: file("unexpected"),
  };
}

// Why this matters: one backup in about 40 was named by a slug that the CLI printed with quotes; the nightly then
// went red with no code cause and was re-run until it passed. The slug the restore asks for must be the slug the
// create call returned, whatever that slug looks like.
for (const slug of [
  "a1b2c3d4", // plain
  "03148410", // only digits: the slug of the failed run, printed as "03148410"
  "00000000", // only digits
  "123456e7", // reads as a float, printed with quotes too
  "123e4567", // an overflowing float stays a plain string
]) {
  test(`the restore asks for the slug the backup was created with: ${slug}`, () => {
    const r = run({ slug });
    assert.equal(r.unexpected, "", "the fake met a call it does not know");
    assert.equal(r.status, 0, r.stdout + r.stderr);
    assert.equal(r.restored, slug, "restored the backup that was created");
    assert.match(r.docker, new RegExp(`ha backups restore ${slug} --app `));
    assert.match(r.stdout, /ok: config accepted/);
  });
}

test("a create answer without a slug stops before anything is uninstalled", () => {
  // Without a slug there is nothing to restore: uninstalling first would lose the app's data for nothing. (This
  // guard held before the fix too; the all-digit rows above are what fail without it.)
  const r = run({ slug: "a1b2c3d4", createMode: "no-slug" });
  assert.equal(r.unexpected, "", "the fake met a call it does not know");
  assert.equal(r.status, 1);
  assert.match(r.stderr, /FAIL: no backup slug/);
  assert.doesNotMatch(r.docker, /apps uninstall/);
});

// Why this matters (#465): the nightly's issue named the ha-app job and nothing else, so the person reading it opened
// a 20 minute log to learn whether the devcontainer, the Supervisor, the install or the restore broke. The script
// ends a failed run with one line that names the phase; tools/failure-issue-body.sh copies it into the issue.
const phaseLines = (r) =>
  r.stderr
    .split("\n")
    .filter((l) => l.startsWith("ha-app-devcontainer-test: FAILED"));

test("a green run prints no FAILED line", () => {
  const r = run({ slug: "a1b2c3d4" });
  assert.equal(r.status, 0, r.stdout + r.stderr);
  assert.doesNotMatch(r.stdout + r.stderr, /FAILED in phase/);
});

test("a failure by fail() names its phase once, and the run stays failed", () => {
  // The backup answer has no slug: fail() ends the run in the phase "backup". The exit status must survive the
  // cleanup that the trap runs, or the job would turn green.
  const r = run({ slug: "a1b2c3d4", createMode: "no-slug" });
  assert.equal(r.status, 1);
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase backup",
  ]);
});

test("a failed restore is reported in the phase restore", () => {
  const r = run({ slug: "a1b2c3d4", fail: "restore" });
  assert.equal(r.status, 1);
  assert.match(r.stderr, /FAIL: restore of backup a1b2c3d4 failed/);
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase restore",
  ]);
});

test("a set -e exit without fail() is reported too: the failing secret.key hash is in phase healthz", () => {
  // keyhash runs in a command substitution, so `set -e` ends the script without a FAIL line; it is the case where
  // only the phase line says anything.
  const r = run({ slug: "a1b2c3d4", fail: "sha256sum" });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.doesNotMatch(r.stderr, /FAIL:/);
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase healthz",
  ]);
});

// TERM hits the script in one of two places: while the retry loop sleeps between two attempts, or while a retried
// call runs. The second is the one that a timeout finds (a hung install or a Supervisor that never answers), and
// there the script's own stderr is redirected to /dev/null by the retry call; the line must still reach the log.
async function termGroup(fail, ready) {
  // GNU timeout signals the whole group, so the fake docker and the `sleep` of the retry loop end with the script.
  const { dir, env } = setup({ slug: "a1b2c3d4", fail });
  const child = spawn("bash", [script, "tasmofleet-ha:test"], {
    env,
    detached: true,
  });
  let err = "";
  child.stderr.on("data", (d) => (err += d));
  const done = new Promise((resolve) =>
    child.on("close", (code, sig) => resolve({ code, sig })),
  );
  const until = Date.now() + 15000;
  while (Date.now() < until && !ready(dir))
    await new Promise((r) => setTimeout(r, 100));
  assert.ok(
    ready(dir),
    "the script never reached the state the test signals in",
  );
  process.kill(-child.pid, "SIGTERM");
  const { code } = await Promise.race([
    done,
    new Promise((_, rej) =>
      setTimeout(() => rej(new Error("the script ignored TERM")), 15000),
    ),
  ]);
  return { code, err };
}

test("a TERM to the process group while the retry loop sleeps reports the phase and exits 143", async () => {
  const { code, err } = await termGroup("no-supervisor", (dir) =>
    /store reload/.test(
      existsSync(join(dir, "docker.log"))
        ? readFileSync(join(dir, "docker.log"), "utf8")
        : "",
    ),
  );
  assert.equal(code, 143, err);
  assert.match(
    err,
    /ha-app-devcontainer-test: FAILED in phase Supervisor ready/,
  );
});

test("a TERM while a retried command hangs (the step timeout) still reports the phase", async () => {
  // The case the issue exists for: the 25 minute timeout stops the script inside `retry ... ha store reload`, whose
  // output is redirected to /dev/null. Without the saved stderr the run is red and the issue names only the step.
  const { code, err } = await termGroup("hang-supervisor", (dir) =>
    existsSync(join(dir, "hanging")),
  );
  assert.equal(code, 143, err);
  assert.match(
    err,
    /ha-app-devcontainer-test: FAILED in phase Supervisor ready/,
  );
});

// Why this matters (#443): the app is only reachable for a Home Assistant user if the Supervisor was given the
// ingress, the admin-only panel and no direct port by config.yaml; a run that did not check what the Supervisor made
// of the file would stay green with the phase 1 file (the direct port on, no sidebar) and the sidebar would open nothing.
test("a config.yaml without ingress (the phase 1 file) fails in phase install", () => {
  const r = run({ slug: "a1b2c3d4", fail: "no-ingress" });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /FAIL: ha apps info lacks '\^ingress: true'/);
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase install",
  ]);
});

// An older Supervisor forwards a client-sent X-Remote-User-Groups (ingress.go): the run proves the app only against
// the minimum the documentation names.
test("a Supervisor older than 2026.10.4 fails in phase Supervisor version", () => {
  const r = run({ slug: "a1b2c3d4", fail: "old-supervisor" });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(
    r.stderr,
    /FAIL: the Supervisor is 2026\.10\.3, older than 2026\.10\.4/,
  );
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase Supervisor version",
  ]);
});

// The direct port is off by default: if 8080 answers on the host before the opt-in, 8080/tcp: null did not take
// effect and the "off by default" promise of the documentation is false.
test("a direct port that answers before the opt-in fails in phase healthz", () => {
  const r = run({ slug: "a1b2c3d4", fail: "direct-port-open" });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /FAIL: the direct port 8080 answers on the host/);
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase healthz",
  ]);
});

// A quiet window that cannot fail proves nothing: a restart of the app (what the watchdog does at its second miss)
// changes the container's start time and must end the run in the window's own phase.
test("an app that restarts during the watchdog window fails in phase watchdog quiet", () => {
  const r = run({ slug: "a1b2c3d4", fail: "restart", window: "5" });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(
    r.stderr,
    /FAIL: the app was restarted during the watchdog window/,
  );
  assert.deepEqual(phaseLines(r), [
    "ha-app-devcontainer-test: FAILED in phase watchdog quiet",
  ]);
});

for (const [mode, phase] of [
  ["owner", "ingress owner"],
  ["member", "ingress non admin"],
]) {
  test(`a failed ${mode} ingress check is reported in phase ${phase}`, () => {
    const r = run({ slug: "a1b2c3d4", fail: mode + "-check" });
    assert.equal(r.status, 1, r.stdout + r.stderr);
    assert.deepEqual(phaseLines(r), [
      `ha-app-devcontainer-test: FAILED in phase ${phase}`,
    ]);
  });
}

test("a green run opens the direct port only through the Network option and goes through every new phase", () => {
  const r = run({ slug: "a1b2c3d4" });
  assert.equal(r.status, 0, r.stdout + r.stderr);
  for (const want of [
    "ok: fake onboard",
    "ok: fake owner",
    "ok: fake member",
    "direct port 8080 opens through the Network option",
  ]) {
    assert.match(r.stdout, new RegExp(want), want);
  }
});

// Why this matters (#444): the backup is hot. An app that is stopped for it interrupts a firmware update, and an app
// that ignores the database copy after a restore runs on files that were packed while they were written. Neither shows
// in /healthz or in secret.key, which is all the round trip looked at before.
for (const [fail, phase, message] of [
  ["cold", "backup", /the app was restarted for the backup/],
  ["copy-left", "backup", /the database copy is still there/],
  ["no-copy", "restore", /did not start with the database copy/],
]) {
  test(`a hot backup that fails (${fail}) is reported in phase ${phase}`, () => {
    const r = run({ slug: "a1b2c3d4", fail });
    assert.equal(r.status, 1, r.stdout + r.stderr);
    assert.match(r.stderr, message);
    assert.deepEqual(phaseLines(r), [
      `ha-app-devcontainer-test: FAILED in phase ${phase}`,
    ]);
  });
}
