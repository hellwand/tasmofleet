// The Makefile's gate lists must hold what the header and the docs promise (repository audit of 2026-12-06). Why
// each case matters:
//  - make check is the gate before a commit; a CI gate it lacks fails a PR that passed locally (the required links
//    job runs tools/check-doc-links.py, which no target ran);
//  - make ci is the full tier the nightly and weekly runs stand for; a gate they run that ci lacks is never run
//    locally;
//  - a Go file that fmt does not reach is fixed by nobody (only golangci-lint's formatter noticed changelog.go);
//  - the weekly mutation run must not pass when a package left no counts: a package missing from every shard
//    was reported as "not run (unchanged)" and the gate passed.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import {
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  copyFileSync,
  chmodSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const repo = join(dirname(fileURLToPath(import.meta.url)), "..");

const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

// The prerequisites of a target, read from make's database (-p) without running anything (-q, no recipe).
function prerequisites(target) {
  const r = spawnSync("make", ["-pRrq", "-f", "Makefile", ":"], {
    cwd: repo,
    encoding: "utf8",
  });
  const line = r.stdout.split("\n").find((l) => l.startsWith(`${target}:`));
  assert.ok(line, `no rule for ${target} in the Makefile`);
  return line
    .slice(target.length + 1)
    .trim()
    .split(/\s+/);
}

test("make check runs the Markdown link check that the required links job runs", () => {
  assert.ok(prerequisites("check").includes("doc-links"));
  const recipe = execFileSync("make", ["-n", "doc-links"], {
    cwd: repo,
    encoding: "utf8",
  });
  assert.match(recipe, /tools\/check-doc-links\.py/);
});

test("make ci runs every gate of the nightly catalogue job, the docs anchors check included", () => {
  const ci = prerequisites("ci");
  for (const t of [
    "check",
    "race",
    "mutation",
    "e2e",
    "catalogue-check",
    "docs-anchors-check",
  ])
    assert.ok(ci.includes(t), `ci lacks ${t}`);
});

test("make fmt and make fmt-check reach every committed Go file", () => {
  const goFiles = execFileSync("git", ["ls-files", "*.go"], {
    cwd: repo,
    encoding: "utf8",
  })
    .split("\n")
    .filter(Boolean);
  for (const target of ["fmt", "fmt-check"]) {
    const recipe = execFileSync("make", ["-n", target], {
      cwd: repo,
      encoding: "utf8",
    });
    const args = recipe
      .match(/gofmt -[wl] ([^)"]*)/)[1]
      .trim()
      .split(/\s+/);
    const missed = goFiles.filter(
      (f) => !args.some((a) => f === a || f.startsWith(`${a}/`)),
    );
    assert.deepEqual(missed, [], `${target} does not reach these files`);
  }
});

// mutation-sum against a throw-away copy of the Makefile; the report and the gate are stubs.
function sumRun(counts) {
  const dir = mkdtempSync(join(tmpdir(), "make-gates-"));
  made.push(dir);
  copyFileSync(join(repo, "Makefile"), join(dir, "Makefile"));
  mkdirSync(join(dir, "tools"));
  for (const [name, body] of [
    ["mutation-report.sh", "exit 0"],
    ["mutation-gate.sh", 'echo "gate $*"'],
  ]) {
    writeFileSync(join(dir, "tools", name), `#!/bin/sh\n${body}\n`);
    chmodSync(join(dir, "tools", name), 0o755);
  }
  for (const [shard, pkgs] of Object.entries(counts)) {
    mkdirSync(join(dir, "counts", shard), { recursive: true });
    for (const p of pkgs)
      writeFileSync(join(dir, "counts", shard, p), "1 0 0 0 package\n");
  }
  const r = spawnSync(
    "make",
    [
      "-s",
      "mutation-sum",
      "NICE=",
      "MUTATION=./internal/a:80 ./internal/b:80",
      `MUTATION_COUNTS=${join(dir, "counts")}`,
      "MUTATION_SHARDS=2",
    ],
    { cwd: dir, encoding: "utf8" },
  );
  return { status: r.status, out: r.stdout + r.stderr };
}

test("mutation-sum fails when a package has no counts from any shard", () => {
  const r = sumRun({ s1: ["a"], s2: ["a"] });
  assert.notEqual(r.status, 0, r.out);
  assert.match(r.out, /internal\/b has counts from 0 of 2 shards/);
});

test("mutation-sum gates every package that has counts from all shards", () => {
  const r = sumRun({ s1: ["a", "b"], s2: ["a", "b"] });
  assert.equal(r.status, 0, r.out);
  assert.match(r.out, /gate --sum \.\/internal\/a 80/);
  assert.match(r.out, /gate --sum \.\/internal\/b 80/);
});
