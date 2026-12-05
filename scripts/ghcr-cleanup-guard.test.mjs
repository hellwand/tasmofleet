// ghcr-cleanup.yml prunes the superseded X.Y.Z tags of every image package, not only of the main image (#1543).
// Before, the firmware builder's patch tags piled up on ghcr and Docker Hub for ever, because the pass named the
// package tasmofleet in its URL. These guards read the workflow, since the steps only run on main against the real
// registries; the selection rule itself is tested in prune-patch-tags.test.mjs.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const yml = readFileSync(join(root, ".github", "workflows", "ghcr-cleanup.yml"), "utf8");
const steps = yml.split(/\n      - /).map((s) =>
  s
    .split("\n")
    .filter((l) => !/^\s*#/.test(l))
    .join("\n"),
);
const step = (name) => {
  const s = steps.find((x) => x.startsWith(`name: ${name}`));
  assert.ok(s, `step '${name}' not found`);
  return s;
};

test("#1543: the package list is built before the passes that loop over it", () => {
  const order = ["packages to prune", "ghcr, delete superseded patch versions", "Docker Hub, delete superseded patch tags"].map((n) =>
    yml.indexOf(`- name: ${n}`),
  );
  assert.ok(order.every((i) => i > 0) && order[0] < order[1] && order[1] < order[2], order.join(","));
  assert.match(step("packages to prune"), /pkgs=tasmofleet\n/, "the main image comes first, so a builder problem never keeps it from being pruned");
});

test("#1543: the ghcr patch pass loops over the listed packages and names none itself", () => {
  const s = step("ghcr, delete superseded patch versions");
  assert.match(s, /PACKAGES: \$\{\{ steps\.pkgs\.outputs\.packages \}\}/);
  assert.match(s, /for pkg in /);
  assert.match(s, /container\/\$pkg\/versions/);
  assert.match(s, /node scripts\/prune-patch-tags\.mjs/);
  assert.doesNotMatch(s, /container\/tasmofleet/);
});

test("#1543: the Docker Hub patch pass loops over the packages, skips a missing repository only on 404", () => {
  const s = step("Docker Hub, delete superseded patch tags");
  assert.match(s, /for pkg in /);
  assert.match(s, /repositories\/\$user\/\$pkg\/tags/);
  assert.doesNotMatch(s, /repositories\/\$user\/tasmofleet\//);
  assert.match(s, /404\) missing=true/);
  assert.match(s, /\*\) echo "Docker Hub \$pkg: listing the tags answered \$code" >&2; exit 1/, "any other answer must end the job");
  assert.match(s, /node scripts\/prune-patch-tags\.mjs/);
});

test("#1543: a failure while pruning one package does not keep the later passes from running", () => {
  for (const n of ["Docker Hub, delete superseded patch tags"]) {
    assert.match(step(n), /if: \$\{\{ !cancelled\(\) && steps\.pkgs\.outcome == 'success' \}\}/);
  }
  assert.match(yml, /uses: dataaxiom\/ghcr-cleanup-action@[0-9a-f]{40}[^\n]*\n\s+if: \$\{\{ !cancelled\(\) && steps\.pkgs\.outcome == 'success' \}\}/);
});
