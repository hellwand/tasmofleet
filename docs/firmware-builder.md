# Firmware builder (optional)

The firmware builder is a second container, `tasmofleet-builder`, that compiles Tasmota with PlatformIO for one
profile at a time: a Tasmota release tag or the head of Tasmota's development branch, a PlatformIO env and the profile's files (`user_config_override.h`,
`platformio_tasmota_cenv.ini` and the local CA headers). It answers only to a bearer token and hands out the OTA image
(`<env>.bin.gz` or `<env>.bin`), never a factory or safeboot image. This page is about running the image and about
what TasmoFleet does with it ([TasmoFleet's side](#tasmofleets-side)) and about the page where you manage profiles and
builds ([Build profiles and builds](#build-profiles-and-builds)), part of
[#217](https://github.com/hellwand/tasmofleet/issues/217). The threat model is in
[security/firmware-builder.md](security/firmware-builder.md).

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
image. Home Assistant: there is no builder app; run the builder on another amd64 host and give TasmoFleet
its address by IP (`http://<IP of that host>:8095`) or through a TLS reverse proxy (`https://`), see
[TasmoFleet's side](#tasmofleets-side). Over `http://` the token and the Wi-Fi and MQTT passwords cross your LAN
unencrypted; use `https://` if the path to that host is not trusted, see [a builder on another host](#a-builder-on-another-host). It is Python 3.13 (Debian slim, pinned by digest), git, PlatformIO Core 6.2.0
in its own virtualenv and the `tasmofleet-builder` binary, about 380 MB unpacked. It runs as UID/GID 65532, listens on container port 8095 and has
two volumes: `/cache` and `/work`.

The image has a health check: every 30 s Docker runs `tasmofleet-builder-probe`, which asks the builder for
`GET /v1/live` on its own port (no token; 204, no body). **Healthy** means only that the builder process answers
there. It does not show whether TasmoFleet reaches the builder (network, address, token) or whether builds succeed;
TasmoFleet reports those from its own calls. The probe never reads the token, and it is setuid to a user of its own
(65533), so build code, which runs as 65532, cannot read the token from the check's `/proc` entry. Under
`--security-opt no-new-privileges` the setuid switch is dropped; the probe then refuses, and the container stays
**unhealthy** with that reason in `docker inspect` (`State.Health.Log`). If you run the container with
`--security-opt no-new-privileges`, also add `--no-healthcheck`: under that option the check cannot switch users,
stays unhealthy, and for the moment it runs build code could read the token from it.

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
as root and the build fails: `mkdir -p /srv/builder/cache /srv/builder/work && chown -R 65532:65532 /srv/builder`.

On Unraid, install **tasmofleet-builder** from Community Applications (search for it in the Apps tab) once it is
listed there; its template sits next to TasmoFleet's and is marked optional and amd64 only. Until it is listed, or
without Community Applications, use [deploy/unraid/tasmofleet-builder.xml](../deploy/unraid/tasmofleet-builder.xml)
(copy it to `/boot/config/plugins/dockerMan/templates-user/`, then add the container from that template). The
Community Applications template pulls the image from Docker Hub (`nofuturekid/tasmofleet-builder`), the copy in this
repository from `ghcr.io/hellwand/tasmofleet-builder`: the same build under the same tags. The same `chown` applies to
the two paths of either template.
The Unraid template runs the builder on the default `bridge` network and publishes port 8095 on the Unraid host, so
every device that reaches the host can reach the port (the token still guards it). Keep the port off the router and
limit it with the Unraid firewall or a VLAN to the host of TasmoFleet. A TasmoFleet container on `br0` (as in its own
template) reaches the builder at `http://<IP of the Unraid server>:8095` only when Unraid's setting "Host access to
custom networks" is on; with it off, put both containers on one custom Docker network instead. Use the IP address, not
the server's host name: TasmoFleet refuses plain `http://` to a name with a dot (such as `tower.local`).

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
included, except `GET /v1/live`, which answers 204 with no body for the health check and says nothing else. To check a
running builder by hand:

```sh
curl -H "Authorization: Bearer $TOKEN" http://tasmofleet-builder:8095/v1/health
```

The answer names the builder version, the PlatformIO version, whether a build is running and, from 0.55.0 on, the
features beyond release builds (`"features": ["development"]`: it builds Tasmota's development branch). Run that `curl` from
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
and give TasmoFleet the proxy's `https://` URL. TasmoFleet accepts plain `http://` to another host only by its private
IP address (`http://<IP of that host>:8095`, everything then crosses the LAN in clear) and refuses it for a host name
with a dot (see [TasmoFleet's side](#tasmofleets-side)). Any proxy that forwards the `Authorization`
header and allows request bodies of at least 2 MiB will do (a build runs in the background; TasmoFleet polls it, so
no request is long). Restrict the proxy to the addresses of TasmoFleet as well.

## Internet

A build downloads the Tasmota sources (a shallow clone of the release tag) and, once per chip family, PlatformIO's
platform and toolchain, from GitHub and the PlatformIO registry. The builder needs outbound HTTPS for
that, and a build that cannot reach them fails. After that the `/cache` volume holds them. The Tasmota sources are
kept per tag (the two most recently used tags); a new tag, or one that was pruned, is cloned again. Whether a build with a filled cache and no internet works was not tested.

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

## TasmoFleet's side

TasmoFleet uses the builder when two settings are set in **System, Settings, Advanced, Firmware builder**:

- **Address** (`BUILDER_URL`): `http://tasmofleet-builder:8095` on a shared Docker network,
  `http://<IP of the builder's host>:8095` (such as `http://192.168.1.20:8095`) for a published port, or the
  `https://` address of the TLS proxy in front of a builder on another host. Plain `http://` is accepted only for a
  local builder: a single name without a dot (a Docker service or container name such as `tasmofleet-builder`, or
  `localhost`), or a loopback, private (10/8, 172.16/12, 192.168/16, fc00::/7) or link-local IP address. Any other
  host needs `https://`: a name with a dot such as `builder.lan` or `builder.home.arpa` (use `https://` or the IP
  address), a public address, and also 100.64.0.0/10 (a Tailscale address: use `https://` or a single-label MagicDNS
  name). TasmoFleet refuses such an address when you save it, and over `http://` it also checks the address a name
  resolves to before it connects. Changing it needs a step-up, because it decides where the profile files with their
  Wi-Fi and MQTT passwords are sent. Empty (the default) means off:
  TasmoFleet then sends nothing anywhere and works as without the builder; stored build profiles stay as they are.
- **Token** (`BUILDER_TOKEN`): the builder's `TASMOFLEET_BUILDER_TOKEN`. Write-only. It is bound to
  the address it was entered for: a changed address (another host, port, scheme or path) needs the token entered again
  in the same save, or it is removed.

Both apply at once, without a restart. Clearing the address stops a running build. A token that cannot be read (the
database was moved without its `secret.key`) turns the builder off until it is entered again. TasmoFleet follows no
redirect and no proxy from its environment when it talks to the builder, and it needs the firmware cache
(`FIRMWARE_BASE_URL`) for builds: the image goes there.

A build sends the profile's tag, env and files, then asks the builder every 2 seconds for the state and the new part of
the log. TasmoFleet keeps the last 256 KiB of the log, with these replaced by `[hidden]`: the values of `#define`, `-D`,
ini and `NAME=value` names that contain PASS, PWD, KEY, SECRET, TOKEN, PSK, AUTH or CRED, or the part PW (any length);
the same values, and the login of an address, from the profile files anywhere else in the log (four characters or more:
a shorter one is hidden only next to its name, hiding `1` or `on` everywhere would make the log unreadable); the builder
token; and the login in an address (`mqtt://user:password@host`). A line longer than 64 KiB is replaced by `[line
hidden: too long]`. This is best effort: a value that is split, encoded or built at compile time can still show. When
the build ends, TasmoFleet tells the builder to delete it (log and image), whatever the result. One build runs at a
time, and the newest 10 builds of each profile are kept (with their logs; the images stay until you delete them on the
firmware page).

A finished image goes through the same checks as an uploaded one (see
[custom firmware](security/custom-firmware.md)): the version is the one the builder reports (for a release the tag
without its `v`, so `v15.0.1` becomes `15.0.1`; for a development build the version of its tree, such as `16.0.0.1`,
see [channels](#release-and-development-channels)), the build name is `tasmota`, the label is `<profile> #<build>`. The chip family comes from the image header;
if it is not the profile's family, the image is deleted again and the build fails. An env whose name contains `solo1`
is stored as a single-core (`tasmota32solo1`) image; any other ESP32 env as the dual-core `tasmota32` build, so give a
solo1 build an env name with `solo1` in it. A rebuild that produces exactly the bytes of an image already stored fails
with "this exact file is already stored": that image is still there.

After the update, the device reports a built image under its environment name (`16.0.0(tasmota32)`) and TasmoFleet
shows its build as unknown: a self-built image never gets a build name. The check after the update therefore does not
look at the build name or the language. It passes when the device reports the image's version, the same chip, and a
new build compared with what it ran before the update: another version, another image name or another build time
(Status 2). A device that kept its old image fails the check, as does reinstalling the build that already runs.
Whether a second build of an unchanged profile reports a new build time depends on what the builder compiles again;
when it does not, the update to it ends as "did not take effect" although nothing is wrong (see
[custom firmware](security/custom-firmware.md), C12).

## Build profiles and builds

Once the builder is on (Address and Token set, and the firmware cache on), admins find **Updates, Builder**
(`/firmware/builder`). The page is admin only: operators have no menu entry and get 403. With the builder off, the
address answers with the page of a switched-off feature that names the setting (`BUILDER_URL`, or `FIRMWARE_BASE_URL`
when the cache is missing). Simple mode only hides the menu entry; the address still opens the page.

- **Profiles** lists every profile with its chip family, PlatformIO environment, Tasmota release (the tag, or the tag
  **Development**; a line "Rebuilt for each new release" under it while the profile's switch is on), its files (name,
  size and the short SHA-256 of each) and the state of its last build.
- **Add a profile**: a name (unique, at most 40 characters), the chip family, the environment (for example `tasmota32`),
  Tasmota (a select of the release tags TasmoFleet's release index knows, newest first, and **Development (newest
  commit)**; before the first index fetch it is a text input that takes a tag such as `v15.0.1` or `development`), the
  switch **Rebuild for each new Tasmota release** (release profiles only, see below) and up to four files: `user_config_override.h`,
  `platformio_tasmota_cenv.ini`, `local_ca_descriptor.h` and `local_ca_data.h`, each at most 256 KiB. At least one file is
  needed. The files are uploaded as they are; there is no editor.
- A profile's page has **Change the profile** (name, family, environment and release; a file you choose replaces the
  stored one, the others stay), **Build** and **Delete profile** (after a confirmation page; a profile whose build runs is
  kept). The builds of the profile are listed there too, each with the version it was built as and the short commit
  (`-` while there is none). A release stored on a profile that the index no longer lists stays one of the choices. The
  form hides the switch while Development is chosen and the switch is off; while it is on it stays, so you can turn
  it off (TasmoFleet refuses the combination on save). An edit form opened before a rebuild moved the profile's tag
  still offers the old tag, and saving it moves the tag back.
- **Build** starts the build and opens its page: the redacted log, followed live (the page keeps an event stream open
  while the build is active and closes it when the build ends), the result, **Cancel build** while it runs, and, after
  a success, **Update devices with it**, which opens the update page with the image chosen. A finished build shows the
  **Version** and the **Commit** it was built from (the commit links to Tasmota's repository). A build TasmoFleet started
  for a new release says "Started by TasmoFleet for release vX". The image is delivered to
  devices by the normal update, so it goes the usual way (MQTT first where the device is set up for it).

**Shared parts and generated profiles** (#1049). Many devices share the broker, the Wi-Fi and a few defines. Instead
of an uploaded copy per device:

- **Add a shared part**: a name, the MQTT host, port, user and password, the Wi-Fi name and password (empty fields
  keep Tasmota's defaults), and two boxes of lines for `user_config_override.h` and `platformio_tasmota_cenv.ini` that
  every profile on it gets. Leave out the include guard: TasmoFleet writes it. A shared part is not built on its own.
- **Add generated profile**: a name, the shared part, the chip family, environment and release, and two boxes of this
  profile's own lines. TasmoFleet writes the build files: the fields as `#undef`/`#define` pairs, then the shared
  part's lines, then the profile's lines, so a later line wins (write `#undef NAME` before your own `#define NAME` to
  replace a shared value). The ini lines of the shared part come first, then the profile's. A per-device part is a
  generated profile only one device uses.
- The passwords are write-only: the form says only whether one is stored, an empty input keeps it, and a box removes
  it. The boxes of lines are never shown again either: their help names what is stored, lines you paste replace it,
  and a box removes it. Keep your own copy.
- After you change a profile or its shared part, the list and the profile's page say **Outdated: the profile or its
  shared part changed since the last successful build.** until it is built again with success. In the history every
  successful build from before the change stays marked: its image in custom firmware holds the old values.
- If the stored fields of a shared part cannot be opened (for example after `secret.key` was replaced), the list says
  so. Add a new shared part, move the profiles to it, then delete the old one.
- A shared part that a profile uses is not deleted; the page names the profiles to move or delete first.
- Wi-Fi and MQTT values compiled into the firmware reach a device that already runs only after a reset of its
  settings, not with the update.

The pages never show or return a file's content: the files are sealed in the database (see
[the security notes](security/firmware-builder.md#tasmofleet-side-895-896)). Profile changes, deletes, build starts and
cancels are in the audit log (`firmware.builder.*`) with names and versions, never content; so are refused saves
(result Refused, with the reason the page showed). Every build ends with one "Firmware build ended" row, by the person
who started it: on success it names the image (label, release, file, chip family, SHA-256, size), otherwise the
reason, also after a cancel, a stop or a restart of TasmoFleet.

A built image is added to custom firmware only after its checks passed: its bytes must match the size and SHA-256 the
builder reported, and its header must name the profile's chip family. An image that fails a check is never listed,
not even for a moment; the build fails with the reason.

If TasmoFleet stops or restarts during a build, the build is cancelled on the builder and marked failed. If the
builder restarts, it forgets its builds; TasmoFleet marks the build failed ("the builder no longer knows this build").
A builder that does not answer for a minute fails the build too (up to 30 seconds later, when its last request waits
for the full request timeout).

Profile files are sealed with TasmoFleet's `secret.key`. If the database was moved without it, the files of a profile
cannot be read: a build and every change of that profile fail. Delete the profile and create it again with its files.

## Release and development channels

The Tasmota field of a profile is its channel (#898): a release tag such as `v15.0.1` builds that release, the word
`development` builds the newest commit of Tasmota's development branch at the moment the build starts. The builder
clones that commit afresh for every development build into the build's own work tree, never into its cache, and
removes it with the build.

- **Source of a build.** Every successful build records the Tasmota commit and the version the firmware reports (the
  builder's `GET /v1/builds/{id}` gives `commit`, 40 hex digits, and `version` for a succeeded build: the tag without
  `v` for a release, the decoded `TASMOTA_VERSION` of the tree for a development build, such as `16.0.0.1`). The record
  stays on the build after its image is deleted. The image of a development build is stored in custom firmware under
  that version and marked as a development build.
- **Checked before it is stored.** A development build needs both a version and a full commit hash. A release build
  whose reported version is not its tag fails with "the builder reported version ... for the tag ...", and a commit
  that is not 40 lower-case hex digits fails any build; nothing is stored then. A builder from before 0.55.0 reports
  no source for a release build: the build works, its version is the tag and its commit stays empty.
- **A builder image from 0.55.0 on** is needed for development builds. TasmoFleet asks the builder's `/v1/health`
  first; when it does not name the `development` feature, the build fails at once with "This builder is too old for
  development builds: update the tasmofleet-builder image", and the profile is not sent. Release builds keep working
  with an older builder.
- Development builds start only from the **Build** button: they are never rebuilt on their own, and their images are
  never pruned (each stays in custom firmware until you delete it). Each one downloads the branch again (about 220 MB).

**Rebuild for each new Tasmota release** (the profile's follow switch, off by default). Only a release profile can
follow releases, uploaded or generated; TasmoFleet refuses the switch on a development profile and on a shared part.

- Three things start the check: every successful background refresh of the release index
  (`FIRMWARE_REFRESH_INTERVAL`), every successful **Check for new releases now** on the Firmware page (the check runs
  in the background; the page answers at once), and every build end. Saving a profile, switching follow on or the
  builder on starts nothing. The check takes the newest release R of the cached index. A following profile whose tag is a release below R and that has
  no build at R yet, in any state, gets one build at R, started by `system` (audit: `firmware.builder.build.rebuild`).
  It starts only while the builder is on, no build runs in TasmoFleet and the builder's health says it is not busy;
  otherwise nothing is started or used up, and the next check tries again. Several due profiles are built one after
  the other, each when the previous build ends, so the builder can be busy for an hour or more after a release. A
  profile that cannot start (for example its files cannot be read) gets no build and uses nothing up; the log names it
  as a warning and the next due profile is built instead.
- Only a successful build at R moves the profile's tag to R (audit: `firmware.builder.profile.update` by `system`).
- **One attempt per release.** A build at R that failed, was cancelled, or was ended by a restart or stop of TasmoFleet
  or a change of the builder settings is not retried: the profile stays at its tag and its devices keep their image.
  The build page shows the failure. A refusal by the builder after the health check said it was free (409 when
  another client started a build in between, or 400) is that attempt as well. To try again, set the profile's tag to R
  and build it, or wait for the next release.
- The move follows the stored builds: while follow is on, a profile with a successful build at R is moved to R at the
  next check, also after you set its tag back below R by hand. Switch follow off to keep an older tag. A change you
  save while a check runs wins over its move.
- Switching follow on, or the builder on, starts nothing at once: the next check (an index refresh, a click on **Check for
  new releases now**, or a build end) does.
- The image of a development build is labelled "Built (development): <profile> (<version>)" on the update page and is
  never preselected, not even from the build page's own link unless you click it.
- A rebuilt image is offered like every built image: in the custom group of the update page for every device of its
  chip family, never preselected or recommended ([custom firmware](security/custom-firmware.md), C11). Nothing is
  pruned.

## Licenses

The builder image contains PlatformIO (Apache-2.0), Python, git and the `tasmofleet-builder` binary (AGPL-3.0-or-later,
like TasmoFleet); [NOTICE](../NOTICE) lists them. It does **not** contain Tasmota: the Tasmota source (GPL-3.0) is
fetched at build time into `/cache`. A firmware image you build is a work based on Tasmota and is under the GPL-3.0:
if you give it to someone else, you must offer them its source, which is the Tasmota tag and the profile files you
built it from.
