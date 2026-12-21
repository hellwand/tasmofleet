import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const dir = mkdtempSync(join(tmpdir(), "ha-render-"));
after(() => rmSync(dir, { recursive: true, force: true }));
const render = (version, dest = dir) =>
  spawnSync("bash", [join(root, "tools/ha-app-render.sh"), version, dest], { encoding: "utf8" });
const read = (n) => readFileSync(join(dir, n), "utf8");
const released = /^## (\d+\.\d+\.\d+)/m.exec(readFileSync(join(root, "CHANGELOG.md"), "utf8"))[1];

// Why (#444): Home Assistant pulls `image` with the tag `version`. A copy that still says "dev", or a file left over from
// the last release, is an app that cannot be installed, and nobody sees it before the release is out.
test("the published copy carries the release version, the profile and the changes", () => {
  mkdirSync(join(dir, "tasmofleet"));
  writeFileSync(join(dir, "tasmofleet", "gone.txt"), "a file the app no longer has");
  const r = render(released);
  assert.equal(r.status, 0, r.stderr);
  const config = read("tasmofleet/config.yaml");
  assert.match(config, new RegExp(`^version: "${released.replaceAll(".", "\\.")}"$`, "m"));
  assert.match(config, /^image: ghcr\.io\/hellwand\/tasmofleet-ha$/m);
  assert.doesNotMatch(config, /dev"|^ *#/m);
  assert.match(config, /^watchdog: "http:\/\/\[HOST\]:\[PORT:8099\]\/healthz"$/m);
  for (const f of ["apparmor.txt", "DOCS.md", "icon.png", "logo.png", "translations/en.yaml"]) {
    assert.ok(existsSync(join(dir, "tasmofleet", f)), f);
  }
  assert.ok(!existsSync(join(dir, "tasmofleet", "gone.txt")), "a removed file stays");
  assert.match(read("repository.yaml"), /^name: /m);
  const changes = read("tasmofleet/CHANGELOG.md");
  assert.ok(changes.startsWith(`## ${released}`), changes.slice(0, 80));
  assert.equal(changes.match(/^## /gm).length, 10);
});

// Why: the job of a release can be run again, also after the next release. Home Assistant offers every version that
// differs as an update, and an older app refuses a newer database.
test("an older release does not replace a newer one", () => {
  const config = join(dir, "tasmofleet", "config.yaml");
  const at = (v) => writeFileSync(config, read("tasmofleet/config.yaml").replace(/^version: .*$/m, `version: "${v}"`));
  at("0.100.0");
  const r = render(released);
  assert.notEqual(r.status, 0);
  assert.match(r.stderr, /already has 0\.100\.0/);
  assert.match(read("tasmofleet/config.yaml"), /^version: "0\.100\.0"$/m);
  at("0.9.0");
  assert.equal(render(released).status, 0, "0.9.0 is older than " + released);
  assert.equal(render(released).status, 0, "the same version again");
});

// Why: a pre-release or a version without notes must not reach everybody who has the app installed.
test("anything but a release with notes is refused", () => {
  for (const v of ["v1.2.3", "1.2.3-rc.1", "dev", "99.0.0"]) assert.notEqual(render(v).status, 0, v);
  assert.notEqual(render(released, join(dir, "missing")).status, 0);
});
