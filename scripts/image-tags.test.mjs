// scripts/image-tags.mjs decides the version and tags of both container images (#1543). The main image and the
// firmware builder each carried a copy of this shell, and the copies drifted (the builder never deleted its
// previous :edge, never pruned old patches). Every row below runs for both image names and must give the same
// result apart from the name: a tag set that differs between the images is exactly the drift the script exists
// to prevent. The exact strings matter: build-push consumes them unchanged, and the main image's tags must not move.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, mkdtempSync, rmSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { spawnSync } from "node:child_process";
import { computeTags } from "./image-tags.mjs";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const SHA = "0123456789abcdef0123456789abcdef01234567";
const IMAGES = ["tasmofleet", "tasmofleet-builder"];

const base = {
  mode: "check",
  event: "pull_request",
  refType: "branch",
  refName: "42/merge",
  ref: "refs/pull/42/merge",
  sha: SHA,
  owner: "HellWand",
  dockerhubUser: "",
  hasDockerhubToken: false,
  requireDockerhub: false,
};
const tag = (extra) => ({
  ...base,
  mode: "release",
  event: "push",
  refType: "tag",
  refName: "v1.2.3",
  ref: "refs/tags/v1.2.3",
  ...extra,
});
const main = (extra) => ({
  ...base,
  mode: "edge",
  event: "push",
  refName: "main",
  ref: "refs/heads/main",
  ...extra,
});
const dh = { dockerhubUser: "DockUser", hasDockerhubToken: true };

// expected tags use the placeholder {i} for the image name
const ok = [
  [
    "release: X.Y.Z and latest",
    tag(),
    {
      version: "1.2.3",
      tags: "ghcr.io/hellwand/{i}:1.2.3,ghcr.io/hellwand/{i}:latest",
      push: true,
      dockerhub: false,
    },
  ],
  [
    "release with Docker Hub: the same tags again, owner and user lower-cased, ghcr first",
    tag(dh),
    {
      version: "1.2.3",
      tags: "ghcr.io/hellwand/{i}:1.2.3,ghcr.io/hellwand/{i}:latest,docker.io/dockuser/{i}:1.2.3,docker.io/dockuser/{i}:latest",
      push: true,
      dockerhub: true,
    },
  ],
  [
    "pre-release: only the suffixed version, never latest",
    tag({ refName: "v1.2.3-rc.1", ref: "refs/tags/v1.2.3-rc.1", ...dh }),
    {
      version: "1.2.3-rc.1",
      tags: "ghcr.io/hellwand/{i}:1.2.3-rc.1,docker.io/dockuser/{i}:1.2.3-rc.1",
      push: true,
      dockerhub: true,
    },
  ],
  [
    "edge on a push to main: :edge, version edge-sha12",
    main(),
    {
      version: "edge-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:edge",
      push: true,
      dockerhub: false,
    },
  ],
  [
    "edge with Docker Hub",
    main(dh),
    {
      version: "edge-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:edge,docker.io/dockuser/{i}:edge",
      push: true,
      dockerhub: true,
    },
  ],
  [
    "edge on the real repository with credentials set passes the requirement",
    main({ ...dh, requireDockerhub: true }),
    {
      version: "edge-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:edge,docker.io/dockuser/{i}:edge",
      push: true,
      dockerhub: true,
    },
  ],
  [
    "check: :pr, version pr-sha12, no push",
    base,
    {
      version: "pr-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:pr",
      push: false,
      dockerhub: false,
    },
  ],
  [
    "check never pushes to Docker Hub, even with credentials (a pull request must not publish)",
    { ...base, ...dh, requireDockerhub: true },
    {
      version: "pr-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:pr",
      push: false,
      dockerhub: false,
    },
  ],
  [
    "a user name without a token is not Docker Hub (a half-configured environment pushes to ghcr only on a fork)",
    main({ dockerhubUser: "DockUser", hasDockerhubToken: false }),
    {
      version: "edge-0123456789ab",
      tags: "ghcr.io/hellwand/{i}:edge",
      push: true,
      dockerhub: false,
    },
  ],
];

const refused = [
  [
    "release from a branch",
    tag({ refType: "branch", refName: "main", ref: "refs/heads/main" }),
    /release images are built for a tag push/,
  ],
  [
    "release from a tag but not a push",
    tag({ event: "workflow_dispatch" }),
    /release images are built for a tag push/,
  ],
  [
    "malformed tag",
    tag({ refName: "v1.2", ref: "refs/tags/v1.2" }),
    /tag 'v1\.2' is not vX\.Y\.Z/,
  ],
  [
    "tag without the v",
    tag({ refName: "1.2.3", ref: "refs/tags/1.2.3" }),
    /is not vX\.Y\.Z/,
  ],
  [
    "tag with a shell metacharacter in the suffix",
    tag({ refName: "v1.2.3-a;b", ref: "refs/tags/v1.2.3-a;b" }),
    /is not vX\.Y\.Z/,
  ],
  [
    "edge from a pull request",
    main({ event: "pull_request" }),
    /:edge is built for a push to main/,
  ],
  [
    "edge from another branch",
    main({ ref: "refs/heads/feature", refName: "feature" }),
    /:edge is built for a push to main/,
  ],
  [
    "check on a tag",
    { ...base, refType: "tag", ref: "refs/tags/v1.2.3", refName: "v1.2.3" },
    /a check build never runs for a tag/,
  ],
  ["unknown mode", { ...base, mode: "nightly" }, /unknown mode 'nightly'/],
  ["empty mode", { ...base, mode: "" }, /unknown mode ''/],
  [
    "push without Docker Hub credentials where they are required (#693)",
    main({ requireDockerhub: true }),
    /missing in the dockerhub environment/,
  ],
  [
    "release without Docker Hub credentials where they are required (#693)",
    tag({ requireDockerhub: true }),
    /missing in the dockerhub environment/,
  ],
];

for (const image of IMAGES) {
  for (const [name, input, want] of ok) {
    test(`${image}: ${name}`, () => {
      const got = computeTags({ ...input, image });
      assert.deepEqual(got, {
        ...want,
        tags: want.tags.replaceAll("{i}", image),
      });
    });
  }
  for (const [name, input, re] of refused) {
    test(`${image} refuses: ${name}`, () => {
      assert.throws(() => computeTags({ ...input, image }), re);
    });
  }
}

test("both images get identical results apart from the name", () => {
  for (const [name, input] of [...ok, ...refused]) {
    const run = (image) => {
      try {
        return computeTags({ ...input, image });
      } catch (e) {
        return { error: e.message };
      }
    };
    const strip = (r, image) =>
      JSON.parse(JSON.stringify(r).replaceAll(image, "{i}"));
    assert.deepEqual(
      strip(run("tasmofleet-builder"), "tasmofleet-builder"),
      strip(run("tasmofleet"), "tasmofleet"),
      name,
    );
  }
});

// The CLI: the outputs are written only after every guard passed, and the Docker Hub token never reaches it.
test("CLI writes the outputs for GitHub Actions and nothing on a refusal", () => {
  const dir = mkdtempSync(join(tmpdir(), "image-tags-"));
  try {
    const out = join(dir, "out");
    const env = {
      PATH: process.env.PATH,
      GITHUB_OUTPUT: out,
      MODE: "edge",
      EVENT: "push",
      REF_TYPE: "branch",
      REF_NAME: "main",
      REF: "refs/heads/main",
      SHA,
      OWNER: "HellWand",
      DOCKERHUB_USERNAME: "DockUser",
      HAS_DOCKERHUB_TOKEN: "true",
      REQUIRE_DOCKERHUB: "true",
    };
    const script = join(root, "scripts", "image-tags.mjs");
    const r = spawnSync("node", [script, "tasmofleet-builder"], {
      env,
      encoding: "utf8",
    });
    assert.equal(r.status, 0, r.stderr);
    assert.equal(
      readFileSync(out, "utf8"),
      "dockerhub=true\nversion=edge-0123456789ab\ntags=ghcr.io/hellwand/tasmofleet-builder:edge,docker.io/dockuser/tasmofleet-builder:edge\npush=true\n",
    );
    const bad = join(dir, "bad");
    const r2 = spawnSync("node", [script, "tasmofleet"], {
      env: { ...env, GITHUB_OUTPUT: bad, HAS_DOCKERHUB_TOKEN: "false" },
      encoding: "utf8",
    });
    assert.equal(r2.status, 1);
    assert.match(
      r2.stderr,
      /::error::DOCKERHUB_USERNAME\/DOCKERHUB_TOKEN are missing/,
    );
    assert.equal(existsSync(bad), false, "a refused run must write no outputs");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Guard (#1543): the tag rules live in the script. A workflow that computes tags itself brings the drift back.
for (const [file, image] of [
  ["_image.yml", "tasmofleet"],
  ["_builder-image.yml", "tasmofleet-builder"],
]) {
  test(`#1543: ${file} computes version and tags only through scripts/image-tags.mjs`, () => {
    const yml = readFileSync(join(root, ".github", "workflows", file), "utf8");
    const step = yml
      .split("      - name: version and tags")[1]
      ?.split(/\n      - /)[0]
      .split("\n")
      .filter((l) => !/^\s*#/.test(l))
      .join("\n");
    assert.ok(step, "step 'version and tags' not found");
    assert.match(
      step,
      new RegExp(`run: node scripts/image-tags\\.mjs ${image}\\s*$`),
    );
    assert.doesNotMatch(
      step,
      /^\s*tags=|case "\$MODE"/m,
      "the step must not carry a tag rule of its own",
    );
    assert.doesNotMatch(
      step,
      /^\s*DOCKERHUB_TOKEN:/m,
      "only whether the token is set may reach the script",
    );
  });
}
