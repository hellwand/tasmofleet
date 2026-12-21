#!/usr/bin/env bash
# Installs the Home Assistant app into a real Supervisor that runs in the official Home Assistant devcontainer
# (a throwaway privileged container with its own Docker; never a household instance), starts it, and checks what
# only a Supervisor can prove (#442, #443, runbook docs/runbooks/home-assistant-app.md):
#   1. the Supervisor accepts deploy/homeassistant/tasmofleet/config.yaml (the store lists the app; after the
#      install ingress, the ingress port, the sidebar panel (title, icon, administrators only), the ports (direct
#      port off, firmware port 8081) and the options schema are what config.yaml says; the Supervisor is 2026.10.4
#      or later, the minimum the app's documentation names)
#   2. install + start with the option initial_admin_password: /healthz answers on the ingress port 8099 when asked
#      from the Supervisor's container (the watchdog's request), the option reached the app (the admin is created
#      from it)
#   3. the watchdog is switched on (it is off by default) and stays quiet for two of its intervals (120 s each):
#      the app is not restarted and the Supervisor's log has no watchdog warning
#   4. an ingress session of the Core owner (made by Core's websocket command, as the browser does) opens a page
#      through Core and the Supervisor that only a Home Assistant administrator may open (200), the redirects and
#      links keep the ingress path, and the live stream ends at the app's recheck and opens again
#   5. a Core user who is not an administrator is refused by Core, and a session made for that user with Core's own
#      Supervisor token is refused by the Supervisor with 403 (panel_admin)
#   6. the direct port is off by default and the documented opt-in (the Network option 8080/tcp) opens it:
#      /readyz is 200 on it
#   7. backup, uninstall, install, start (a new secret.key), restore: secret.key is the original again, /healthz is 200
# Every wait is bounded. No secrets: the passwords below are fake and the container is deleted at the end. Core's own
# Supervisor token is only used inside the Core container (tools/ha-app-ingress-check.py), never printed or written.
# A failed run ends with one line "ha-app-devcontainer-test: FAILED in phase <name>" (also when `set -e`, the
# timeout of the workflow step or a cancel ends it): tools/failure-issue-body.sh copies it into the issue that
# the failed nightly opens (#465), so the issue says where the run stopped without anyone opening the log. The
# phases are workspace, devcontainer start, Supervisor ready, registry push, config accepted, install, Supervisor
# version, start, healthz, watchdog on, Core ready, ingress owner, ingress non admin, watchdog quiet, direct port,
# backup, reinstall, second start, second healthz and restore; the names are constants, never command output
# (letters and spaces only: the failure issue's filter reads nothing else).
# Usage: tools/ha-app-devcontainer-test.sh <image of the Dockerfile target "ha">
set -euo pipefail
# fd 3 is the original stderr. `retry` and a few other calls run shell functions with `>/dev/null 2>&1`, which bash sets up in
# this shell itself; a TERM that lands while such a call runs would send the FAILED line to /dev/null (the timeout is
# likely to hang in exactly such a call), so the trap writes to fd 3.
exec 3>&2

image=${1:?usage: ha-app-devcontainer-test.sh <ha image>}
name=${DEVC_NAME:-tf-hadev-ci}
devimage=${DEVC_IMAGE:-ghcr.io/home-assistant/devcontainer:5-apps}
channel=${DEVC_SUPERVISOR_CHANNEL:-beta}
# seconds the watchdog must stay quiet: two of the Supervisor's 120 s intervals plus a margin (the test of this script
# shortens it, nothing else should)
window=${DEVC_WATCHDOG_WINDOW:-270}
# seconds the Supervisor has to come up (shortened by the test only)
supervisor_limit=${DEVC_SUPERVISOR_LIMIT:-600}
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
data=/mnt/supervisor/apps/data/local_tasmofleet

d() { docker exec "$name" docker "$@"; }
ha() { docker exec "$name" docker exec hassio_cli ha "$@"; }
step() { printf '\n== %s\n' "$*"; }
# phase <name>: what the run is doing now; the EXIT trap reports it when the run does not end well.
current_phase=
phase() { current_phase=$1; }
fail() {
	echo "FAIL: $*" >&2
	dump
	exit 1
}

dump() {
	echo "---- diagnostics (last lines) ----" >&2
	# When the Supervisor's container was never created (#1291) only these say why: the images that arrived, whether
	# supervisor_run still runs, and what it and the bootstrap printed. A run past that phase does not need them.
	if [ "$current_phase" = "Supervisor ready" ]; then
		for f in devcontainer_bootstrap supervisor_run; do
			echo "-- $f" >&2
			timeout 20 docker exec "$name" tail -n 60 "/tmp/$f.log" 2>&1 | sed 's/\x1b\[[0-9;]*m//g' >&2 || true
		done
		timeout 20 docker exec "$name" pgrep -af supervisor_run >&2 || echo "supervisor_run was not found" >&2
		# last: these hang when the inner Docker does
		timeout 20 docker exec "$name" docker images --format '{{.Repository}}:{{.Tag}} {{.Size}}' 2>&1 | tail -15 >&2 || true
	fi
	timeout 20 docker exec "$name" docker ps -a --format '{{.Names}} {{.Status}}' 2>&1 | tail -15 >&2 || true
	timeout 20 docker exec "$name" docker logs --tail 40 hassio_supervisor 2>&1 | sed 's/\x1b\[[0-9;]*m//g' | tail -40 >&2 || true
	ha apps logs local_tasmofleet 2>&1 | tail -25 >&2 || true
}

cleanup() {
	docker rm -f -v "$name" >/dev/null 2>&1 || true
	for v in docker containerd sup; do docker volume rm -f "$name-$v" >/dev/null 2>&1 || true; done
	rm -rf "$work"
}
# The exit status is read first and handed back after the cleanup: a failed run must stay failed. A timeout or a
# cancel of the workflow step sends TERM or INT, which ends the script with 143 so this trap runs for them too.
on_exit() {
	local rc=$?
	if [ "$rc" -ne 0 ]; then echo "ha-app-devcontainer-test: FAILED in phase ${current_phase:-before the first phase}" >&3; fi
	cleanup
	exit "$rc"
}
trap on_exit EXIT
trap 'exit 143' TERM INT

# retry <seconds> <command...>: run until it succeeds, at most <seconds>.
retry() {
	local limit=$1 start=$SECONDS
	shift
	until "$@" >/dev/null 2>&1; do
		[ $((SECONDS - start)) -lt "$limit" ] || return 1
		sleep 5
	done
}

# The direct listener (8080, HTTPS), only reachable on the host once the Network option maps it.
readyz() { [ "$(docker exec "$name" curl -sk -o /dev/null -w '%{http_code}' https://127.0.0.1:8080/readyz)" = 200 ]; }
# The ingress listener answers the Supervisor's address only (172.30.32.2): ask it from the Supervisor's container,
# which is exactly where the watchdog's request and every ingress request come from.
app_ip() { d inspect -f '{{(index .NetworkSettings.Networks "hassio").IPAddress}}' app_local_tasmofleet; }
healthz() { [ "$(docker exec "$name" docker exec hassio_supervisor curl -s -o /dev/null -w '%{http_code}' "http://$(app_ip):8099/healthz")" = 200 ]; }
keyhash() { docker exec "$name" sha256sum "$data/secret.key" | cut -d' ' -f1; }
# The Supervisor API through the CLI container (the ha CLI has no command for options). The token is expanded inside
# that container only. sget <path>; sset <path> <json body>; both print the answer.
sget() { docker exec "$name" docker exec hassio_cli sh -c "wget -qO- --header \"Authorization: Bearer \$SUPERVISOR_TOKEN\" http://supervisor$1"; }
sset() { docker exec "$name" docker exec hassio_cli sh -c "wget -qO- --header \"Authorization: Bearer \$SUPERVISOR_TOKEN\" --header 'Content-Type: application/json' --post-data '$2' http://supervisor$1"; }
# set the app option through the Supervisor API
set_option() { sset /addons/local_tasmofleet/options "{\"options\":{\"initial_admin_password\":\"$1\"}}" >"$work/option.out" && grep -q '"result":"ok"' "$work/option.out"; }
# the app's start time: a restart by the watchdog (or anything else) changes it
started_at() { d inspect -f '{{.State.StartedAt}}' app_local_tasmofleet; }
# the lines of the Supervisor's log that mention its watchdog for this app (without colour codes)
watchdog_lines() { docker exec "$name" docker logs hassio_supervisor 2>&1 | sed 's/\x1b\[[0-9;]*m//g' | grep -i 'watchdog.*tasmofleet' || true; }
# ingress_check <mode>: tools/ha-app-ingress-check.py inside the Core container (its own Supervisor token never leaves it)
ingress_check() { docker exec -i "$name" docker exec -i homeassistant python3 - "$1" "$entry" <"$repo/tools/ha-app-ingress-check.py"; }

phase workspace
step "workspace: a copy of the app folder whose image is a registry inside the devcontainer"
mkdir -p "$work/ws"
cp -r "$repo/deploy/homeassistant/tasmofleet" "$work/ws/"
# The Supervisor always pulls `image:` (also for a local app), so point it at a local registry.
sed -i 's#^image: .*#image: localhost:5000/tasmofleet-ha#' "$work/ws/tasmofleet/config.yaml"
grep -q '^image: localhost:5000/tasmofleet-ha$' "$work/ws/tasmofleet/config.yaml" || fail "config.yaml has no image line to rewrite"

phase "devcontainer start"
step "devcontainer $devimage (Supervisor channel $channel)"
docker run -d --name "$name" --privileged \
	-v "$name-docker:/var/lib/docker" -v "$name-containerd:/var/lib/containerd" -v "$name-sup:/mnt/supervisor" \
	-v "$work/ws:/mnt/supervisor/apps/local/ws" \
	-e WORKSPACE_DIRECTORY=/mnt/supervisor/apps/local/ws -e SUPERVISOR_CHANNEL="$channel" \
	--tmpfs /tmp "$devimage" >/dev/null
retry 120 docker exec "$name" docker info || fail "the inner Docker did not start within 120 s"
phase "Supervisor ready"
# through bash: the file has no exec bit
docker exec -u vscode -e WORKSPACE_DIRECTORY=/mnt/supervisor/apps/local/ws "$name" bash -c 'bash devcontainer_bootstrap > /tmp/devcontainer_bootstrap.log 2>&1' || echo "devcontainer_bootstrap failed, going on" >&2
docker exec -d -u vscode -e WORKSPACE_DIRECTORY=/mnt/supervisor/apps/local/ws -e SUPERVISOR_CHANNEL="$channel" \
	"$name" bash -c 'timeout 1500 supervisor_run > /tmp/supervisor_run.log 2>&1'
retry "$supervisor_limit" ha store reload || fail "the Supervisor did not come up within $supervisor_limit s"
echo "supervisor: $(d inspect -f '{{.Config.Image}}' hassio_supervisor)"

phase "registry push"
step "registry with the app image"
docker save "$image" | docker exec -i "$name" docker load >/dev/null
d run -d --name reg -p 5000:5000 registry:2 >/dev/null
retry 120 d inspect -f '{{.State.Running}}' reg || fail "registry did not start"
retry 60 curl -s http://127.0.0.1:5000/v2/ 2>/dev/null || true
d tag "$image" localhost:5000/tasmofleet-ha:dev
retry 120 d push localhost:5000/tasmofleet-ha:dev || fail "could not push the image to the registry"

phase "config accepted"
step "1. the Supervisor accepts config.yaml"
retry 120 ha store reload || fail "store reload"
store=$(ha store apps 2>&1) || fail "ha store apps: $store"
grep -Eq 'slug: local_tasmofleet' <<<"$store" || fail "the store does not list local_tasmofleet"

phase install
step "2. install, option, panel"
retry 300 ha apps install local_tasmofleet || fail "install failed"
# what the Supervisor made of config.yaml (ingress, ports, option schema); only an installed app shows it. The direct
# port is off (8080/tcp: null), the firmware port is mapped (80/tcp: 8081), and there is no webui link.
info=$(ha apps info local_tasmofleet 2>&1) || fail "ha apps info: $info"
for want in "^ingress: true" "^ingress_port: 8099" "^ +8080/tcp: null" "^ +80/tcp: 8081" "^webui: null" "^stage: experimental" "name: initial_admin_password"; do
	echo "$info" | grep -Eq -- "$want" || fail "ha apps info lacks '$want'"
done
echo "$info" | grep -E '^(name|stage|webui|rating|version_latest|ingress|host_network)|8080/tcp|80/tcp|initial_admin_password' | sed 's/^/  /'
entry=$(sed -n 's/^ingress_entry: //p' <<<"$info")
[ -n "$entry" ] || fail "the app has no ingress_entry"
# the sidebar entry: the title, the icon and administrators only come from config.yaml; "Show in sidebar" is the
# user's switch (off after the install, the documentation says to turn it on), so turn it on as a user does
sset /addons/local_tasmofleet/options '{"ingress_panel":true}' | grep -q '"result":"ok"' || fail "could not show the app in the sidebar"
panel=$(sget /ingress/panels | jq -c '.data.panels.local_tasmofleet') || fail "the Supervisor lists no panel"
[ "$panel" = '{"title":"TasmoFleet","icon":"mdi:lightbulb-group","admin":true,"enable":true}' ] || fail "the sidebar panel is $panel"
echo "  panel: $panel"
set_option "fake-devcontainer-pw-1" || fail "could not set the option"

phase "Supervisor version"
# The app's documentation names 2026.10.4 as the minimum (an older Supervisor forwards a client-sent
# X-Remote-User-Groups); this run proves the app against a Supervisor that is at least that.
supervisor=$(sget /supervisor/info | jq -r .data.version) || fail "no Supervisor version"
[ "$(printf '%s\n2026.10.4\n' "$supervisor" | sort -V | head -n1)" = 2026.10.4 ] || fail "the Supervisor is $supervisor, older than 2026.10.4"
echo "  supervisor version: $supervisor"

phase start
ha apps start local_tasmofleet >/dev/null || fail "start failed"
phase healthz
retry 120 healthz || fail "/healthz is not 200 on the ingress port 8099 from the Supervisor's container"
# the direct port is not on the host: the listener runs, the mapping is off
! readyz || fail "the direct port 8080 answers on the host although 8080/tcp is null"
# (no `cmd | grep -q`: with pipefail, grep closing the pipe early would fail the pipeline)
logs=$(ha apps logs local_tasmofleet 2>&1) || fail "ha apps logs"
grep -q 'created the initial admin account from INITIAL_ADMIN_PASSWORD' <<<"$logs" ||
	fail "the option initial_admin_password did not reach the app"
grep -q 'ingress listening' <<<"$logs" || fail "the app log has no 'ingress listening' line"
before=$(keyhash)
echo "secret.key sha256 before: $before"

phase "watchdog on"
step "3. the watchdog (off by default) is switched on and the window starts"
# The Supervisor's application watchdog runs every 120 s (RUN_WATCHDOG_APP_APPLICATION) and restarts an app at the
# second miss in a row; it only looks at an app whose "watchdog" option is on, which is off after an install. Without
# this switch the quiet window below would prove nothing.
sset /addons/local_tasmofleet/options '{"watchdog":true}' | grep -q '"result":"ok"' || fail "could not switch the watchdog on"
ha apps info local_tasmofleet 2>&1 | grep -Eq '^watchdog: true' || fail "the watchdog option did not stick"
window_start=$SECONDS
started_before=$(started_at)

phase "Core ready"
step "4. Home Assistant Core: the owner"
retry 300 docker exec "$name" curl -sf http://127.0.0.1:80/api/onboarding || fail "Core did not answer on port 80 within 300 s"
docker exec -i "$name" docker exec -i homeassistant python3 - onboard "$entry" <"$repo/tools/ha-app-ingress-check.py" || fail "creating the Core owner failed"

phase "ingress owner"
step "4. an ingress session of the owner opens the app"
ingress_check owner || fail "the owner's ingress check failed"

phase "ingress non admin"
step "5. a user who is not an administrator is refused"
ingress_check member || fail "the non-administrator check failed"

phase "watchdog quiet"
step "3. the app stays started over two watchdog intervals"
# counted from the moment the watchdog was switched on
while [ $((SECONDS - window_start)) -lt "$window" ]; do
	[ "$(started_at)" = "$started_before" ] || fail "the app was restarted during the watchdog window"
	[ "$(d inspect -f '{{.State.Running}}' app_local_tasmofleet)" = true ] || fail "the app container stopped during the watchdog window"
	sleep 10
done
[ "$(started_at)" = "$started_before" ] || fail "the app was restarted during the watchdog window"
lines=$(watchdog_lines)
[ -z "$lines" ] || fail "the Supervisor's log has watchdog lines for the app: $lines"
echo "ok: no restart and no watchdog warning in $((SECONDS - window_start)) s (the window is $window s, 2 intervals are 240 s)"
healthz || fail "/healthz is not 200 after the window"

phase "direct port"
step "6. the direct port: off by default, on through the Network option"
sset /addons/local_tasmofleet/options '{"network":{"8080/tcp":8080}}' | grep -q '"result":"ok"' || fail "could not map the direct port"
ha apps restart local_tasmofleet >/dev/null || fail "restart failed"
retry 120 readyz || fail "/readyz is not 200 on the direct port 8080 after the Network option"
retry 120 healthz || fail "/healthz is not 200 on the ingress port after the restart"
echo "ok: direct port 8080 opens through the Network option, ingress still answers"

phase backup
step "7. backup, uninstall, install, restore"
# --raw-json: the CLI's YAML output quotes a string that YAML would read as a number (a slug like 03148410 or
# 123456e7), so scraping "slug:" handed the restore a slug with literal quotes: "Backup does not exist" (#833).
# stderr stays out of the JSON and is only shown on failure.
out=$(ha backups new --app local_tasmofleet --name ci-roundtrip --raw-json 2>"$work/backup.err") ||
	fail "backup failed: $out $(cat "$work/backup.err")"
slug=$(jq -er .data.slug <<<"$out") || fail "no backup slug in: $out"
[ -n "$slug" ] || fail "no backup slug in: $out"
ha apps uninstall local_tasmofleet >/dev/null || fail "uninstall failed"
phase reinstall
retry 300 ha apps install local_tasmofleet || fail "second install failed"
phase "second start"
ha apps start local_tasmofleet >/dev/null || fail "second start failed"
phase "second healthz"
retry 120 healthz || fail "/healthz after reinstall"
fresh=$(keyhash)
phase restore
[ "$fresh" != "$before" ] || fail "a fresh install must create a new secret.key (the restore would prove nothing)"
ha apps stop local_tasmofleet >/dev/null || true
ha backups restore "$slug" --app local_tasmofleet >/dev/null || fail "restore of backup $slug failed"
retry 120 ha apps info local_tasmofleet || true
ha apps start local_tasmofleet >/dev/null 2>&1 || true
retry 120 healthz || fail "/healthz after restore"
after=$(keyhash)
echo "secret.key sha256 fresh: $fresh"
echo "secret.key sha256 after restore: $after"
[ "$after" = "$before" ] || fail "restore did not bring back the original secret.key"
echo "ok: config accepted, install, option applied, ingress and watchdog, owner and non-administrator, direct port opt-in, backup/restore round trip"
