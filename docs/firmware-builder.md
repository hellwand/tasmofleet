# Firmware builder (optional)

The firmware builder is a second container, `tasmofleet-builder`, that compiles Tasmota with PlatformIO for one
profile at a time: a Tasmota release tag, a PlatformIO env and the profile's files (`user_config_override.h`,
`platformio_tasmota_cenv.ini` and the local CA headers). It answers only to a bearer token and hands out the OTA image
(`<env>.bin.gz` or `<env>.bin`), never a factory or safeboot image. TasmoFleet's own pages for it arrive in later steps
of [#217](https://github.com/hellwand/tasmofleet/issues/217); this page is about running the image. The threat model is
in [security/firmware-builder.md](security/firmware-builder.md).

**It is off by default.** TasmoFleet works without it and starts nothing here: you run this container yourself, or you
do not. Nothing in the main image changes if you leave it out.

> [!WARNING]
> **A profile's code runs inside the builder.** A `platformio_tasmota_cenv.ini` can name build scripts, and the headers
> are compiled, so whoever may send a build may run code in the container, with the builder's rights over `/work` and
> the cache (the token is kept out of its reach). Run the builder only for profiles of people you trust, with no
> Docker socket, no other mounts and no route to anything but the internet and TasmoFleet. See [the accepted risks](security/firmware-builder.md#residual-risks-accepted-homelab).

## Image

`ghcr.io/hellwand/tasmofleet-builder` and `nofuturekid/tasmofleet-builder`, under the tags `latest`, `X.Y.Z` (the
release of TasmoFleet it was built with) and `edge` (the current `main`). **linux/amd64 only**: there is no arm64
image. It is Python 3.13 (Debian slim, pinned by digest), git, PlatformIO Core 6.2.0 in its own virtualenv and the
`tasmofleet-builder` binary, about 380 MB unpacked. It runs as UID/GID 65532, listens on container port 8095 and has
two volumes: `/cache` and `/work`. The image has **no health check**, on purpose: `/v1/health` needs the token, and
Docker runs a health check with `docker exec`, whose process carries the container's environment (the token) as the
user build code runs as, so a build could read the token from it. TasmoFleet notices a builder that does not answer
from its own calls; to check one by hand, see [the token](#the-token).

## Compose

```yaml
services:
  tasmofleet-builder:
    image: ghcr.io/hellwand/tasmofleet-builder:latest
    container_name: tasmofleet-builder
    restart: unless-stopped
    environment:
      TASMOFLEET_BUILDER_TOKEN: "<the token, at least 32 characters>"
    volumes:
      - builder-cache:/cache
      - builder-work:/work
    networks: [builder]
    # No ports: TasmoFleet reaches it as http://tasmofleet-builder:8095 over the network below.
networks:
  builder:
    # Put TasmoFleet's container into this network too. "internal: true" would also cut the builder off from the
    # internet, which it needs (see "Internet" below), so it stays a normal bridge network.
    name: tasmofleet-builder
volumes:
  builder-cache:
  builder-work:
```

Do not add `init: true` (or `--init`, or `"init": true` in Docker's daemon.json): Docker's init process would hold the
token in its environment, readable by build code.

Named volumes work out of the box. For a bind mount the directory must belong to UID 65532, otherwise Docker creates it
as root and the build fails: `mkdir -p /srv/builder/cache /srv/builder/work && chown -R 65532:65532 /srv/builder`. On
Unraid use [deploy/unraid/tasmofleet-builder.xml](../deploy/unraid/tasmofleet-builder.xml) (copy it to
`/boot/config/plugins/dockerMan/templates-user/`; the same `chown` applies to its two paths).
The Unraid template runs the builder on the default `bridge` network and publishes port 8095 on the Unraid host, so
every device that reaches the host can reach the port (the token still guards it). Keep the port off the router and
limit it with the Unraid firewall or a VLAN to the host of TasmoFleet. A TasmoFleet container on `br0` (as in its own
template) reaches the builder at `http://<unraid host>:8095` only when Unraid's setting "Host access to custom
networks" is on; with it off, put both containers on one custom Docker network instead.

| Variable                    | Default      | Meaning                                                                                   |
| --------------------------- | ------------ | ----------------------------------------------------------------------------------------- |
| `TASMOFLEET_BUILDER_TOKEN`  | none         | Required, at least 32 characters. The builder refuses to start without it.                |
| `TASMOFLEET_BUILDER_LISTEN` | `:8095`      | Listen address inside the container. The image exposes 8095; change the port mapping, not this. |
| `TASMOFLEET_BUILDER_JOBS`   | half the CPUs | `pio run -j`, at least 1.                                                                |
| `TASMOFLEET_BUILDER_TIMEOUT`| `45m`        | Longest time of one build, including the downloads of a first build.                      |

## The token

The token is the only thing that stops a peer on the network from running code in the builder, so make it long and
random, and use it for this one purpose:

```sh
openssl rand -hex 32
```

That prints 64 characters. Put it in the Compose file or Unraid template (not in a file in a repository) and give the
same value to TasmoFleet when it uses the builder. Every route needs `Authorization: Bearer <token>`, `/v1/health`
included. To check a running builder by hand:

```sh
curl -H "Authorization: Bearer $TOKEN" http://tasmofleet-builder:8095/v1/health
```

The answer names the builder version, the PlatformIO version and whether a build is running. Run that `curl` from
TasmoFleet's host or another container, not with `docker exec` inside the builder: every `docker exec` (Unraid's
console for the container too) starts a process with the container's environment, token included, as the user build
code runs as, so while it runs a build can read the token from it. The builder process itself hides its environment
from builds. If you did exec into the builder while a profile you do not trust could run, change the token.

Changing the token means recreating the container with the new value and giving it to TasmoFleet; there is nothing
else to rotate, because the builder holds no other secret than the passwords inside the profile files of the build
that is running. Recreating the container also ends every process a build left behind.

## Network

- Put the builder on a **private network** with TasmoFleet and nothing else: a Docker network of their own as above, or
  a VLAN/host that only TasmoFleet reaches. Do not publish port 8095 on the router or to the internet.
- **No Docker socket**, never. The builder needs none and a profile's code must not get one.
- The builder talks to no device, no MQTT broker and not to TasmoFleet. It only calls out to GitHub (the Tasmota
  clone) and to the PlatformIO registry and the download servers of the toolchains.

### A builder on another host

The builder serves plain HTTP. On another host the token, the profile files (with Wi-Fi and MQTT passwords) and the
finished image would cross the network in clear text. Put a TLS reverse proxy in front of it, publish only the proxy,
and give TasmoFleet the proxy's `https://` URL, not `http://<host>:8095`. Any proxy that forwards the `Authorization`
header and allows request bodies of at least 2 MiB will do (a build runs in the background; TasmoFleet polls it, so
no request is long). Restrict the proxy to the addresses of TasmoFleet as well.

## Internet

The first build for each chip family downloads the Tasmota sources (a shallow clone of the release tag) and PlatformIO's
platform and toolchain for that family, from GitHub and the PlatformIO registry. The builder needs outbound HTTPS for
that, and a build that cannot reach them fails. After that the `/cache` volume holds them; a Tasmota tag the cache has
not cloned yet is cloned again. Whether a build with a filled cache and no internet works was not tested.

## CPU, RAM and disk

Measured on a desktop (16 threads, 30 GB RAM, NVMe) with `docker run --cpus=12`, the default of 8 jobs
(`TASMOFLEET_BUILDER_JOBS`), Tasmota v16.0.0 and an empty profile, one build at a time, `nice -n 10` inside the
container (the builder starts every build with it). Times are wall clock from the POST to the finished image; a cold build starts with an empty `/cache`
volume, a warm one repeats it with the volume filled:

| Env         | Cold (empty cache) | Warm | `/cache` afterwards                    | Peak RAM, processes | Peak incl. page cache |
| ----------- | ------------------ | ---- | -------------------------------------- | ------------------- | --------------------- |
| `tasmota`   | 44 s               | 31 s | 833 MB (617 MB PlatformIO, 217 MB source) | about 1.0 GB        | 2.0 GB                |
| `tasmota32` | 2 min 26 s         | 1 min 44 s | 4.0 GB (3.8 GB PlatformIO, 217 MB source) | about 1.1 GB        | 6.0 GB                |

- A cold time depends on the download speed of the host (this one has a fast line); the compile itself is the warm
  time. Every build copies the cached tree and compiles all of it again: a warm build is not incremental.
- "Peak RAM, processes" is the memory `docker stats` showed (without the page cache), polled every 5 seconds, so a
  short peak can be missed; "incl. page cache" is the container's cgroup `memory.peak`, which also counts files read
  and written, and which the kernel can drop. Plan for **2 GB of RAM** or more. Smaller limits and other values of
  `TASMOFLEET_BUILDER_JOBS` were not measured.
- Disk: **about 5 GB of `/cache`** for ESP8266 and ESP32 together (more per further family, such as ESP32-S3 or
  C3, and per Tasmota release you keep: the builder keeps the two newest source trees, each about 220 MB), and
  `/work` needs a copy of the Tasmota tree (about 220 MB) plus the build output while a build runs. The finished image
  and log stay in `/work` until TasmoFleet deletes them, the next build starts or the container restarts.

## Clearing the cache

Build scripts of a profile can write into `/cache`, which every later build reuses (an accepted risk in
[the security notes](security/firmware-builder.md#residual-risks-accepted-homelab)). **After you remove a profile you do
not trust, delete the cache volume** so nothing it left behind is used again:

```sh
docker compose rm --stop --force tasmofleet-builder   # stopping is not enough: a stopped container still holds the volume
docker volume rm <project>_builder-cache      # a bind mount: delete the folder's contents instead
docker compose up -d tasmofleet-builder
```

The next build downloads everything again (the cold times above). Do the same when you suspect the token leaked: with
the token, a peer could have started builds, and builds can change the cache.

## Licenses

The builder image contains PlatformIO (Apache-2.0), Python, git and the `tasmofleet-builder` binary (AGPL-3.0-or-later,
like TasmoFleet); [NOTICE](../NOTICE) lists them. It does **not** contain Tasmota: the Tasmota source (GPL-3.0) is
fetched at build time into `/cache`. A firmware image you build is a work based on Tasmota and is under the GPL-3.0:
if you give it to someone else, you must offer them its source, which is the Tasmota tag and the profile files you
built it from.
