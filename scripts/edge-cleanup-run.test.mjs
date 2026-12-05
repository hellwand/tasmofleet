// scripts/edge-cleanup.sh carries out the :edge replacement for both images (#1543). A fake `docker`, `gh` and
// `curl` on PATH stand in for ghcr and Docker Hub, so the tests need no network (the decision itself is tested in
// edge-cleanup.test.mjs). Before #1543 only the main image deleted its previous :edge; the builder left one image
// behind per push to main. What matters here: the script touches only the package it is given (a delete aimed at the
// wrong package would remove a release of the other image), it never deletes a digest a tag still uses, and a
// lookup that fails deletes nothing.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  mkdtempSync,
  writeFileSync,
  readFileSync,
  existsSync,
  chmodSync,
  rmSync,
  mkdirSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const script = join(root, "scripts", "edge-cleanup.sh");
const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

const dg = (c) => `sha256:${c.repeat(64)}`;
const A = dg("a"); // the previous edge
const B = dg("b"); // a release
const C = dg("c"); // the new edge
const K1 = dg("1"); // a platform manifest of the previous edge
const K2 = dg("2");

// docker buildx imagetools inspect REF --format ...: REF is looked up in $STATE/manifests/<ref with / : @ as _>;
// a REF with @digest answers {"digest": ...} (a single-platform manifest); a missing file is a registry error.
const fakeDocker = `#!/bin/sh
echo "docker $*" >> "$STATE/calls.log"
ref=$4
f=$STATE/manifests/$(printf '%s' "$ref" | tr '/:@' '___')
case "$ref" in
  *@*) [ -f "$f" ] && { cat "$f"; exit 0; }; printf '{"digest":"%s"}\\n' "\${ref#*@}"; exit 0 ;;
esac
[ -f "$f" ] || { echo "not found: $ref" >&2; exit 1; }
cat "$f"
`;
const fakeGh = `#!/bin/sh
echo "gh $*" >> "$STATE/calls.log"
case "$*" in
  *"-X DELETE"*) [ -f "$STATE/gh-delete-fails" ] && exit 1; exit 0 ;;
  api\\ --paginate*) [ -f "$STATE/gh-versions.json" ] || exit 1; cat "$STATE/gh-versions.json" ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
`;
const fakeCurl = `#!/bin/sh
echo "curl $*" >> "$STATE/calls.log"
case "$*" in
  *"-X DELETE"*) printf '202' ;;
  *auth.docker.io*) echo '{"token":"t"}' ;;
  *hub.docker.com*) cat "$STATE/dh-tags.json" ;;
  *) echo "unexpected curl $*" >&2; exit 1 ;;
esac
`;

const manifest = (digest, kids = []) =>
  JSON.stringify(
    kids.length
      ? { digest, manifests: kids.map((d) => ({ digest: d })) }
      : { digest },
  );
const version = (id, digest, tags = []) => ({
  id,
  name: digest,
  metadata: { container: { tags } },
});

// docker: {ref: manifest JSON}, versions: ghcr package versions, dh: Docker Hub tag results
function run(
  args,
  { docker = {}, versions, dh, env = {}, deleteFails = false } = {},
) {
  const dir = mkdtempSync(join(tmpdir(), "edge-cleanup-"));
  made.push(dir);
  mkdirSync(join(dir, "manifests"));
  for (const [n, body] of [
    ["docker", fakeDocker],
    ["gh", fakeGh],
    ["curl", fakeCurl],
  ]) {
    writeFileSync(join(dir, n), body);
    chmodSync(join(dir, n), 0o755);
  }
  for (const [ref, body] of Object.entries(docker)) {
    writeFileSync(join(dir, "manifests", ref.replace(/[/:@]/g, "_")), body);
  }
  if (versions)
    writeFileSync(join(dir, "gh-versions.json"), versions.map((p) => JSON.stringify(p)).join("\n"));
  if (dh)
    writeFileSync(
      join(dir, "dh-tags.json"),
      JSON.stringify({ results: dh, next: null }),
    );
  if (deleteFails) writeFileSync(join(dir, "gh-delete-fails"), "");
  const out = join(dir, "github-output");
  const r = spawnSync("bash", [script, ...args], {
    encoding: "utf8",
    timeout: 20000,
    env: {
      PATH: `${dir}:${process.env.PATH}`,
      TMPDIR: tmpdir(),
      STATE: dir,
      GITHUB_OUTPUT: out,
      OWNER: "HellWand",
      DOCKERHUB: "false",
      DOCKERHUB_USERNAME: "DockUser",
      DOCKERHUB_TOKEN: "secret-token",
      GH_TOKEN: "gh-token",
      GHCR_EDGE: "",
      GHCR_EDGE_KIDS: "",
      DH_EDGE: "",
      DH_EDGE_KIDS: "",
      ...env,
    },
  });
  const file = (n) =>
    existsSync(join(dir, n)) ? readFileSync(join(dir, n), "utf8") : "";
  const calls = file("calls.log").split("\n").filter(Boolean);
  return {
    ...r,
    output: file("github-output"),
    calls,
    deletes: calls.filter((c) => c.includes("DELETE")),
  };
}

const builder = "tasmofleet-builder";

test("previous: remembers what the builder's :edge points to on ghcr, and asks only about that package", () => {
  const r = run(["previous", builder], {
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(A) },
  });
  assert.equal(r.status, 0, r.stderr);
  assert.equal(r.output, `ghcr_edge=${A}\nghcr_edge_kids=\n`);
  assert.ok(
    r.calls.every((c) => c.includes(`ghcr.io/hellwand/${builder}:edge`)),
    r.calls.join("\n"),
  );
});

test("previous: a multi-platform edge gives its index and its children; Docker Hub too when it is pushed", () => {
  const r = run(["previous", "tasmofleet"], {
    env: { DOCKERHUB: "true" },
    docker: {
      "ghcr.io/hellwand/tasmofleet:edge": manifest(A, [K1, K2]),
      "docker.io/dockuser/tasmofleet:edge": manifest(A, [K1, K2]),
    },
  });
  assert.equal(r.status, 0, r.stderr);
  assert.equal(
    r.output,
    `ghcr_edge=${A}\nghcr_edge_kids=${K1} ${K2}\ndh_edge=${A}\ndh_edge_kids=${K1} ${K2}\n`,
  );
});

test("previous: before the first :edge (a fork, the first push) it is not an error and remembers nothing, so nothing is deleted later", () => {
  const r = run(["previous", builder]);
  assert.equal(r.status, 0, r.stderr);
  assert.equal(r.output, "ghcr_edge=\nghcr_edge_kids=\n");
});

test("delete: the builder's previous single-platform edge is deleted, in the builder's package only", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: "" },
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
    versions: [
      [
        version(11, A),
        version(12, B, ["1.0.0", "latest"]),
        version(13, C, ["edge"]),
      ],
    ],
  });
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.deletes, [
    `gh api -X DELETE /users/hellwand/packages/container/${builder}/versions/11`,
  ]);
  assert.match(r.stdout, /ghcr: deleted the previous edge manifest sha256:a/);
  assert.ok(
    r.calls
      .filter((c) => c.startsWith("gh "))
      .every((c) => c.includes(`/packages/container/${builder}/`)),
    "no gh call may name another package than the one it was given",
  );
});

test("delete: a digest a release tag uses is kept (a re-run of the same commit builds the same image, #728)", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: "" },
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
    versions: [[version(11, A, ["1.0.0", "latest"]), version(13, C, ["edge"])]],
  });
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.deletes, []);
  assert.match(r.stdout, /0 are unused and deleted/);
});

test("delete: the new edge itself is never a candidate (a re-run that produced the same digest)", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: C, GHCR_EDGE_KIDS: "" },
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
    versions: [[version(13, C, ["edge"])]],
  });
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.deletes, []);
});

test("delete: a :edge that does not resolve after the push ends the run before any delete (#728)", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: "" },
    versions: [[version(11, A), version(12, B, ["1.0.0"])]],
  });
  assert.notEqual(r.status, 0);
  assert.match(r.stderr, /not found: ghcr\.io\/hellwand\/tasmofleet-builder:edge/);
  assert.deepEqual(r.deletes, []);
});

test("delete: a failing package listing deletes nothing", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: "" },
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
  });
  assert.notEqual(r.status, 0);
  assert.deepEqual(r.deletes, []);
});

test("delete: nothing remembered by `previous` means nothing is looked up or deleted", () => {
  const r = run(["delete", builder], {
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
  });
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.calls, []);
});

test("delete: a multi-platform edge keeps a child that the new index lists as well", () => {
  const r = run(["delete", "tasmofleet"], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: `${K1} ${K2}` },
    docker: {
      "ghcr.io/hellwand/tasmofleet:edge": manifest(C, [K1, dg("3")]),
      [`ghcr.io/hellwand/tasmofleet@${C}`]: manifest(C, [K1, dg("3")]),
    },
    versions: [
      [
        version(11, A),
        version(12, K1),
        version(13, K2),
        version(14, C, ["edge"]),
      ],
    ],
  });
  assert.equal(r.status, 0, r.stderr);
  const ids = r.deletes.map((c) => c.split("/").pop()).sort();
  assert.deepEqual(
    ids,
    ["11", "13"],
    "the index and the child only the old edge used; K1 stays",
  );
});

test("delete: a delete that fails only warns, the image is already published", () => {
  const r = run(["delete", builder], {
    env: { GHCR_EDGE: A, GHCR_EDGE_KIDS: "" },
    docker: { [`ghcr.io/hellwand/${builder}:edge`]: manifest(C) },
    versions: [[version(11, A), version(13, C, ["edge"])]],
    deleteFails: true,
  });
  assert.equal(r.status, 0, r.stderr);
  assert.match(
    r.stdout,
    /::warning::ghcr: could not delete the previous edge manifest sha256:a/,
  );
});

test("delete: Docker Hub is listed and deleted in the repository of the given package", () => {
  const r = run(["delete", builder], {
    env: { DOCKERHUB: "true", DH_EDGE: A, DH_EDGE_KIDS: "" },
    docker: { [`docker.io/dockuser/${builder}:edge`]: manifest(C) },
    dh: [
      { name: "edge", digest: C },
      { name: "1.0.0", digest: B },
    ],
  });
  assert.equal(r.status, 0, r.stderr);
  const dhCalls = r.calls.filter((c) => c.startsWith("curl "));
  assert.ok(
    dhCalls.some((c) =>
      c.includes(`hub.docker.com/v2/repositories/dockuser/${builder}/tags`),
    ),
  );
  assert.ok(
    dhCalls.some((c) =>
      c.includes(`scope=repository:dockuser/${builder}:pull,push,delete`),
    ),
  );
  assert.deepEqual(r.deletes, [
    `curl -s -o /dev/null -w %{http_code} -X DELETE -H Authorization: Bearer t https://registry-1.docker.io/v2/dockuser/${builder}/manifests/${A}`,
  ]);
  assert.match(
    r.stdout,
    /Docker Hub: deleted the previous edge manifest sha256:a/,
  );
});

test("delete: a Docker Hub digest that a release tag uses is kept", () => {
  const r = run(["delete", builder], {
    env: { DOCKERHUB: "true", DH_EDGE: A, DH_EDGE_KIDS: "" },
    docker: { [`docker.io/dockuser/${builder}:edge`]: manifest(C) },
    dh: [
      { name: "edge", digest: C },
      { name: "1.0.0", digest: A },
    ],
  });
  assert.equal(r.status, 0, r.stderr);
  assert.deepEqual(r.deletes, []);
});

test("the secrets stay out of the output", () => {
  const r = run(["delete", builder], {
    env: { DOCKERHUB: "true", DH_EDGE: A, DH_EDGE_KIDS: "" },
    docker: { [`docker.io/dockuser/${builder}:edge`]: manifest(C) },
    dh: [{ name: "edge", digest: C }],
  });
  assert.doesNotMatch(r.stdout + r.stderr, /secret-token|gh-token/);
});

test("usage: a missing package or an unknown subcommand is refused", () => {
  assert.equal(run(["previous"]).status, 2);
  assert.equal(run(["clean", builder]).status, 2);
});

// Guard (#1543): both image workflows run the edge replacement through the script, the builder in the same order
// as the main image: remember before the push, delete after it, and a failed delete never fails the publish.
for (const [file, pkg] of [
  ["_image.yml", "tasmofleet"],
  ["_builder-image.yml", "tasmofleet-builder"],
]) {
  test(`#1543: ${file} replaces its previous :edge through scripts/edge-cleanup.sh ${pkg}`, () => {
    const yml = readFileSync(join(root, ".github", "workflows", file), "utf8");
    const steps = yml.split(/\n      - /);
    const find = (name) =>
      steps
        .find((s) => s.startsWith(`name: ${name}`))
        ?.split("\n")
        .filter((l) => !/^\s*#/.test(l))
        .join("\n");
    const prev = find("previous edge");
    const del = find("delete the previous edge");
    assert.ok(
      prev && del,
      "steps 'previous edge' and 'delete the previous edge' must exist",
    );
    assert.match(
      prev,
      /if: steps\.v\.outputs\.push == 'true' && inputs\.mode == 'edge'/,
    );
    assert.match(
      prev,
      new RegExp(`run: scripts/edge-cleanup\\.sh previous ${pkg}\\s*$`),
    );
    assert.match(del, /if: steps\.prev\.outcome == 'success'/);
    assert.match(del, /continue-on-error: true/);
    assert.match(
      del,
      new RegExp(`run: scripts/edge-cleanup\\.sh delete ${pkg}\\s*$`),
    );
    const at = (s) => yml.indexOf(`      - ${s}`);
    const pushStep = yml.search(/^ {10}push: /m); // the `push:` input of the publishing build-push-action
    assert.ok(
      at("name: previous edge") < pushStep,
      "previous must be read before the push",
    );
    assert.ok(
      pushStep < at("name: delete the previous edge"),
      "delete must run after the push",
    );
  });
}
