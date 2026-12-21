# Home Assistant app: testing it against a Supervisor

The Home Assistant app (#442 the ports and the image, #443 ingress, umbrella #209) is the folder
`deploy/homeassistant/tasmofleet/` and the Dockerfile target `ha`. This runbook is how to install it into a
Supervisor that is **not** your real Home Assistant. Never test on the household's instance.

## What the app promises, and what it needs

- The way in is the sidebar (ingress, port 8099, `panel_admin: true`): only Home Assistant administrators open it,
  and each is a TasmoFleet admin (subject `ha:<id>`). The direct web interface (8080, local sign-in) is off by
  default (`8080/tcp: null`); the opt-in is the Network tab of the app, see its `DOCS.md`.
- **Minimum Supervisor 2026.10.4.** A Supervisor older than 2026.10.2 forwards an `X-Remote-User-Groups` that the
  client sent and has no `panel_admin` check, so a non-administrator could claim `system-admin`; 2026.10.4 strips
  and sets the header. `config.yaml` has no key for a minimum Supervisor, so the app asks the Supervisor for its
  version and lets nobody in through the sidebar behind an older one (#444); `DOCS.md` names the minimum too.
- Two switches belong to the installed app and are off after the install, because `config.yaml` cannot set them: **Show
  in sidebar** (`ingress_panel`; without it the app opens only from its own page, "Open web UI") and **Watchdog**
  (`watchdog`; without it the Supervisor never calls `/healthz`). `DOCS.md` tells the user to turn both on, and the
  devcontainer run turns them on through the API before it relies on them.
- The firmware server (container port 80, mapped to 8081) is the only other port; devices fetch OTA images from it
  over plain HTTP.

## What CI proves without a Supervisor

`tools/ha-app-smoke.sh <ha-image> [<default-image>]` (workflow `_ha-app.yml`, on pull requests that touch the
image, the profile or the app folder, and on `main`) first checks the image metadata: the `ha` image runs as root and has
the `io.hass.type/version/arch` labels, the default image stays non-root and has none. It then starts the `ha` image
like the Supervisor does: a fresh root-owned `/data` volume that is not filled from the image, an `options.json`,
`SUPERVISOR_TOKEN` set, no `TASMOFLEET_` variables. It asserts `/readyz` is 200 on the UI port, the log is plain
text, and a malformed `options.json` stops the container with an error naming the file. The job also cross-builds the
arm64 variant and checks its `io.hass.arch=aarch64` label.

```sh
docker build --target ha -t tasmofleet-ha:dev .
tools/ha-app-smoke.sh tasmofleet-ha:dev tasmofleet:dev   # second image: docker build -t tasmofleet:dev .
```

It also starts the container with the ingress listener published and asks `/healthz` on 8099 from the host: the
listener must be up in the profile and answer 403, because the host is not the Supervisor (the peer pin).

With `HA_APPARMOR=1` (as in CI) the container runs under `deploy/homeassistant/tasmofleet/apparmor.txt`. The script loads the
profile into the kernel of the machine with `sudo apparmor_parser` and removes it at the end; it needs an image with the
decoder. It fails when the container is not confined, when the built-in decoder, a `decode-config` in `/data` or
`tasmofleet db snapshot` does not run, or when the kernel log has a denial.

What it cannot prove: that a Supervisor accepts `config.yaml`, shows the ingress panel, the ports and the options
form, installs, restarts, updates and backs up the app, or that Home Assistant's ingress carries a page, a form
and an upload under its own prefix. That needs a Supervisor (below); the prefix itself is covered by
`e2e/tests/ingress-prefix.spec.ts` with a stand-in for the Supervisor's proxy (random
`/api/hassio_ingress/<token>`).

## Install from a local repository in the Home Assistant devcontainer

Needs Docker with privileged containers and about 10 GB of free disk; the first start pulls the Supervisor
images. Run on a throwaway devcontainer, never on the household's Home Assistant. This is the way phase 1
was verified (2026-11-01), without VS Code:

1. Start the devcontainer image with the volumes its `.devcontainer.json` (home-assistant/apps-example)
   uses; without volumes for `/var/lib/docker` and `/var/lib/containerd` the inner Docker cannot start
   containers:
   `docker run -d --name tf-hadev --privileged -v tf-docker:/var/lib/docker -v tf-containerd:/var/lib/containerd -v tf-sup:/mnt/supervisor -v <dir>:/mnt/supervisor/apps/local/ws -e WORKSPACE_DIRECTORY=/mnt/supervisor/apps/local/ws -e SUPERVISOR_CHANNEL=beta --tmpfs /tmp ghcr.io/home-assistant/devcontainer:5-apps`
   where `<dir>` contains a copy of `deploy/homeassistant/tasmofleet/`.
2. `docker exec -u vscode -e WORKSPACE_DIRECTORY=/mnt/supervisor/apps/local/ws tf-hadev bash devcontainer_bootstrap`, then
   `docker exec -d -u vscode ... tf-hadev bash -c 'supervisor_run > /tmp/sup.log 2>&1'` (the task "Start Home Assistant").
   After about a minute `docker exec tf-hadev docker ps` lists `hassio_supervisor` and `homeassistant`.
3. The Supervisor always pulls `image:`, even for a local app, so publish the image to a registry the inner
   Docker can reach: in the devcontainer `docker run -d -p 5000:5000 registry:2`, load the image
   (`docker build --target ha --build-arg VERSION=dev -t x . && docker save x | docker exec -i tf-hadev docker load`),
   tag and push it as `localhost:5000/tasmofleet-ha:dev`, and change `image:` in the copied `config.yaml` to
   `localhost:5000/tasmofleet-ha`. (`version: "dev"` is the tag.)
4. Use the CLI of the `hassio_cli` container instead of the UI:
   `docker exec tf-hadev docker exec hassio_cli ha apps install local_tasmofleet` (run `ha store reload` first),
   `ha apps info local_tasmofleet` (ingress, ports, schema), `ha apps start`, `ha apps logs`, and the
   ingress listener from the Supervisor's container (only its address, 172.30.32.2, may connect):
   `docker exec tf-hadev docker exec hassio_supervisor curl -s http://<app ip>:8099/healthz`. The direct port is off;
   turn it on with the Supervisor API (`POST /addons/local_tasmofleet/options` with
   `{"network":{"8080/tcp":8080}}`) and restart the app, then `curl -sk https://127.0.0.1:8080/readyz` from the devcontainer.
5. Update: bump `version` in the copied `config.yaml`, push the image with the new tag, `ha store reload`,
   `ha apps update local_tasmofleet`. Backup and restore: `ha backups new --app local_tasmofleet`, uninstall,
   install, start, `ha backups restore <slug> --app local_tasmofleet`.
6. Clean up: `docker rm -f -v tf-hadev` and remove the three volumes.

## Scripted run (CI) and the OTA run by hand

`tools/ha-app-devcontainer-test.sh <ha-image>` does steps 1 to 6 above without a person: it starts the devcontainer,
loads the image into a local registry, checks that the Supervisor accepts `config.yaml` (ingress and its port, the
sidebar panel with title, icon and administrators only, the ports with the direct port off, the schema) and that the
Supervisor is 2026.10.4 or later, installs and starts the app with the option `initial_admin_password` (the log must
show the admin created from it), and checks `/healthz` on the ingress port from the Supervisor's container. Then:

- it switches the watchdog on and checks that the app stays started over two watchdog intervals (270 s: the container's
  start time does not change and the Supervisor's log has no watchdog line for the app);
- it creates a Core owner and a second user, as the browser does: the owner gets an ingress session from Core's
  websocket command, and a request through Core and the Supervisor to a page that only a Home Assistant
  administrator may open (the Users page) answers 200, lists the owner as `ha:<id>` and keeps every link and
  redirect under `/api/hassio_ingress/<token>`; the live event stream ends at the app's recheck (about 20 s) and
  opens again;
- the other user, who is not an administrator, is refused an ingress session by Core, and a session made for that
  user with Core's own Supervisor token (the only way to reach the Supervisor's own check) gets the Supervisor's 403
  on every path. The app does not log the groups of a user, so the 200 on that page (the app admits `system-admin`
  only) is the evidence that the groups reached it;
- it turns the direct port on with the Network option and checks `/readyz` on it;
- the backup, uninstall, install, restore round trip (the `secret.key` of the first install must come back).

Core's own Supervisor token is used only inside the Core container by `tools/ha-app-ingress-check.py` and is never printed.
Every wait is bounded; the whole script is limited to 25 minutes. A failed run ends with one line
`ha-app-devcontainer-test: FAILED in phase <name>` (workspace, devcontainer start, Supervisor ready, registry push,
config accepted, install, Supervisor version, start, healthz, watchdog on, Core ready, ingress owner, ingress non admin,
watchdog quiet, direct port, backup, then reinstall, second start and second healthz for the round trip, restore),
also when `set -e`, the timeout or a cancel stops it; the nightly's
failure issue copies that line, so it says where the run stopped. The workflow
job `ha-app` of `.github/workflows/nightly.yml` runs it nightly and by `workflow_dispatch`, never on pull requests, with no secrets.

An update through the firmware port, done by hand on 2026-11-01 (#442), in the same devcontainer:

1. Run `cmd/tasmofleet-devenv` inside the devcontainer, bound to the address of the Home Assistant network
   (`-bind 172.30.32.1`, the gateway of the `hassio` Docker network) and with
   `-allow-download-host 172.30.32.1`: the simulated devices only download from loopback unless the host is
   named, and without it an update ends in "device did not start the upgrade" without a request ever arriving.
2. Point the firmware sources at the devenv's fake upstream. A real user does not do this; with the real sources
   the devices would be offered what upstream offers. In the app's data directory
   (`/mnt/supervisor/apps/data/local_tasmofleet/` in the devcontainer) write `tasmofleet.env` with
   `TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE=<DEVENV_UPSTREAM_GITHUB_URL>` and restart the app.
3. In the UI (turn the direct port on first, or open it from the sidebar as a Home Assistant administrator and skip the
   sign-in): sign in as `admin` (the option's password; the first sign-in asks for a new one), run the setup with the
   device network `172.30.32.0/23`; a fresh setup starts in Simple mode, so on System, Settings, General switch to Full mode with the
   Mode card (or open Settings with `?tab=advanced`), then Advanced, Firmware base URL
   `http://172.30.32.1:8081` (the host address and the mapped host port), save, and restart the app (the page says
   "Restart the TasmoFleet container").
4. Add the simulated device (`DEVENV_DEVICE ... addr=` of an HTTP-only profile such as `plug-4m-http`), start an
   update to the version `DEVENV_FW_VERSION`. The firmware request appears in the app log with the device host as
   the client, the transaction ends "Updated to 16.1.0" and the device reports the new version.
