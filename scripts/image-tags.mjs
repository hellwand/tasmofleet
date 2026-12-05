// Computes the version and the registry tags of a container image build (#1543). The two image workflows
// (_image.yml for tasmofleet, _builder-image.yml for tasmofleet-builder) each carried their own copy of
// this shell, and the copies drifted; both now call this script with the name of their image, so the rules
// exist once:
//  - release: only for a tag push of vX.Y.Z[-suffix]: :X.Y.Z and :latest (a pre-release only :X.Y.Z-suffix)
//  - edge:    only for a push to main: :edge, version edge-<sha12>
//  - check:   never for a tag, never pushed: :pr, version pr-<sha12>
// A mode that does not match the ref it runs for is refused (a tag image comes only from a tag push).
// When pushing and the Docker Hub secrets exist, the same tags are added under docker.io/<user>/<image>;
// on main and v* tags of the real repository missing credentials are an error (#693), so a release never
// goes to ghcr only.
//
// Pure logic in computeTags(); the CLI reads the environment (GitHub context values) and writes version,
// tags, push and dockerhub to $GITHUB_OUTPUT, only after every guard passed. The Docker Hub token itself
// never reaches this script, only whether it is set (HAS_DOCKERHUB_TOKEN).
import { appendFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const RELEASE_TAG = /^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$/;

// i: {image, mode, event, refType, refName, ref, sha, owner, dockerhubUser, hasDockerhubToken, requireDockerhub}
// Returns {version, tags (comma separated, ghcr first, then Docker Hub), push, dockerhub}; throws on a refusal.
export function computeTags(i) {
  const ghcr = `ghcr.io/${i.owner.toLowerCase()}/${i.image}`;
  let version;
  let tags;
  let push = false;
  switch (i.mode) {
    case "release": {
      if (i.refType !== "tag" || i.event !== "push") {
        throw new Error(
          `release images are built for a tag push (release.yml), not for ${i.event} ${i.ref}`,
        );
      }
      if (!RELEASE_TAG.test(i.refName))
        throw new Error(`tag '${i.refName}' is not vX.Y.Z`);
      version = i.refName.slice(1);
      tags = [`${ghcr}:${version}`];
      if (!version.includes("-")) tags.push(`${ghcr}:latest`);
      push = true;
      break;
    }
    case "edge":
      if (i.event !== "push" || i.ref !== "refs/heads/main") {
        throw new Error(
          `:edge is built for a push to main (main.yml), not for ${i.event} ${i.ref}`,
        );
      }
      version = `edge-${i.sha.slice(0, 12)}`;
      tags = [`${ghcr}:edge`];
      push = true;
      break;
    case "check":
      if (i.refType === "tag")
        throw new Error(`a check build never runs for a tag (${i.ref})`);
      version = `pr-${i.sha.slice(0, 12)}`;
      tags = [`${ghcr}:pr`];
      break;
    default:
      throw new Error(`unknown mode '${i.mode}'`);
  }
  let dockerhub = false;
  if (push && i.dockerhubUser && i.hasDockerhubToken) {
    const dh = `docker.io/${i.dockerhubUser.toLowerCase()}/${i.image}`;
    tags = [...tags, ...tags.map((t) => t.replace(ghcr, dh))];
    dockerhub = true;
  } else if (push && i.requireDockerhub) {
    throw new Error(
      "DOCKERHUB_USERNAME/DOCKERHUB_TOKEN are missing in the dockerhub environment; refusing to publish to ghcr only (#693)",
    );
  }
  return { version, tags: tags.join(","), push, dockerhub };
}

function main(env, argv) {
  const image = argv[2];
  if (!image) throw new Error("usage: image-tags.mjs <image name>");
  const r = computeTags({
    image,
    mode: env.MODE ?? "",
    event: env.EVENT ?? "",
    refType: env.REF_TYPE ?? "",
    refName: env.REF_NAME ?? "",
    ref: env.REF ?? "",
    sha: env.SHA ?? "",
    owner: env.OWNER ?? "",
    dockerhubUser: env.DOCKERHUB_USERNAME ?? "",
    hasDockerhubToken: env.HAS_DOCKERHUB_TOKEN === "true",
    requireDockerhub: env.REQUIRE_DOCKERHUB === "true",
  });
  console.log(
    `building ${r.tags} (version ${r.version}, push ${r.push}, dockerhub ${r.dockerhub})`,
  );
  if (env.GITHUB_OUTPUT) {
    appendFileSync(
      env.GITHUB_OUTPUT,
      `dockerhub=${r.dockerhub}\nversion=${r.version}\ntags=${r.tags}\npush=${r.push}\n`,
    );
  }
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    main(process.env, process.argv);
  } catch (e) {
    console.error(
      e.message.startsWith("DOCKERHUB") ? `::error::${e.message}` : e.message,
    );
    process.exit(1);
  }
}
