// The "changes" job of pr.yml decides whether a PR runs the checks at all: a file it counts as docs-only
// lets a PR skip every test and still turn "required" green. A file that a test reads must therefore count as
// code, or a PR that only touches it lands green and the next code PR goes red (docs/dev/releasing.md is read by
// smoke-shots.test.mjs, docs/design/styleguide/*.png by internal/web/styleguide_doc_test.go). The other way round,
// plain docs must stay docs-only so a typo fix does not run the full checks.
//
// The test runs the real classify step of pr.yml (no copy of its case list) in a throw-away repository.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  mkdtempSync,
  rmSync,
  mkdirSync,
  writeFileSync,
  readFileSync,
  copyFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const repo = join(dirname(fileURLToPath(import.meta.url)), "..");

// Every throw-away repository is removed when the file is done (#552).
const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

// The run block of the step "id: classify", taken by indentation from pr.yml as written.
function classifyScript() {
  const lines = readFileSync(
    join(repo, ".github/workflows/pr.yml"),
    "utf8",
  ).split("\n");
  const step = lines.findIndex((l) => /^\s*- id: classify\s*$/.test(l));
  assert.notEqual(step, -1, "pr.yml has no step 'id: classify'");
  const run = lines.findIndex((l, i) => i > step && /^\s*run: \|\s*$/.test(l));
  assert.notEqual(run, -1, "the classify step has no 'run: |' block");
  const indent = lines[run].search(/\S/);
  const body = [];
  for (const l of lines.slice(run + 1)) {
    if (l.trim() !== "" && l.search(/\S/) <= indent) break;
    body.push(l);
  }
  const strip = Math.min(
    ...body.filter((l) => l.trim()).map((l) => l.search(/\S/)),
  );
  const script = body.map((l) => l.slice(strip)).join("\n");
  // A broken extraction must not make every case pass.
  assert.match(script, /code=false/);
  assert.match(script, /GITHUB_OUTPUT/);
  return script;
}

// The value of "code" for a PR that changes only the given file.
function codeFor(file) {
  const dir = mkdtempSync(join(tmpdir(), "pr-changes-"));
  made.push(dir);
  // No global git config: the throw-away repository needs neither the user's signing key nor identity.
  const env = {
    ...process.env,
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_SYSTEM: "/dev/null",
  };
  const git = (...args) =>
    execFileSync(
      "git",
      ["-c", "user.name=t", "-c", "user.email=t@t", ...args],
      {
        cwd: dir,
        env,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
  git("init", "-q", "-b", "main");
  // The step reads the SAFETY list from the Makefile.
  copyFileSync(join(repo, "Makefile"), join(dir, "Makefile"));
  git("add", "-A");
  git("commit", "-q", "-m", "base");
  const base = git("rev-parse", "HEAD").trim();
  mkdirSync(join(dir, dirname(file)), { recursive: true });
  writeFileSync(join(dir, file), "x\n");
  git("add", "-A");
  git("commit", "-q", "-m", "change");
  const out = join(dir, "github-output");
  writeFileSync(out, "");
  execFileSync("bash", ["-c", classifyScript()], {
    cwd: dir,
    env: { ...env, BASE: base, GITHUB_OUTPUT: out },
    stdio: ["ignore", "pipe", "pipe"],
  });
  const m = readFileSync(out, "utf8").match(/^code=(true|false)$/m);
  assert.ok(m, "the classify step wrote no code= line");
  return m[1];
}

// Read by a test, so a PR that changes only this file must run the checks.
for (const file of [
  "docs/dev/releasing.md", // scripts/smoke-shots.test.mjs compares its smoke-check page list
  "docs/design/styleguide/x.png", // internal/web/styleguide_doc_test.go checks the screenshots
  "internal/x.go", // plain code, guards against a classifier that always says docs-only
  ".github/workflows/x.yml",
]) {
  test(`a PR that changes only ${file} runs the checks`, () => {
    assert.equal(codeFor(file), "true");
  });
}

// Read by no test or build: the checks stay skipped.
for (const file of [
  "docs/dev/testing.md",
  "docs/design/policy/x.png",
  "docs/research/x.md",
  "CODE_OF_CONDUCT.md",
]) {
  test(`a PR that changes only ${file} is docs-only`, () => {
    assert.equal(codeFor(file), "false");
  });
}
