#!/bin/sh
# Container smoke test of the Home Assistant app image (Dockerfile target "ha"), run the way the
# Supervisor runs it: SUPERVISOR_TOKEN set, a root-owned empty /data with the Supervisor's
# options.json, no TASMOFLEET_ variables. No Supervisor is involved (that is the devcontainer run in
# docs/runbooks/home-assistant-app.md); this proves the image and the HA profile together.
#   1. valid options: /readyz answers on the UI port, the log is plain text; the ingress listener (8099, the
#      sidebar's port) is up and answers 403 to a peer that is not the Supervisor (#443)
#   2. malformed options.json: the container exits non-zero and the log names the file (fail loud)
#   0. image metadata: the ha image runs as root and carries io.hass.type/version/arch; the DEFAULT image
#      (second argument, optional) stays non-root and carries no io.hass.* label
# /data is a fresh, empty, root-owned volume that is NOT filled from the image (volume-nocopy), like the
# Supervisor's /data. Without that, the image's own /data (owned by 65532) would hide a missing USER root.
# With HA_APPARMOR=1 the app runs under deploy/homeassistant/tasmofleet/apparmor.txt (#444). This loads the profile into the
# kernel of this machine for the run (sudo apparmor_parser) and also needs an image with the decoder. Checked:
#   3. the container is confined; the built-in decoder, a decode-config in /data and the backup command work
#   4. the kernel denied nothing during the whole run
# Usage: [HA_APPARMOR=1] tools/ha-app-smoke.sh <ha-image> [<default-image>]
set -eu
image=${1:?usage: ha-app-smoke.sh <ha-image> [<default-image>]}
default_image=${2:-}
name=tf-ha-smoke-$$
vol=$name-data
profile=
cleanup() { docker rm -f -v "$name" >/dev/null 2>&1 || true; docker volume rm -f "$vol" >/dev/null 2>&1 || true; }
trap cleanup EXIT
work=$(mktemp -d)
trap 'cleanup; [ -z "$profile" ] || sudo apparmor_parser -R "$work/profile" || true; rm -rf "$work"' EXIT

# start <options.json body>: creates the container with a fresh volume, copies the file in, starts it.
fail() { echo "FAIL: $*" >&2; exit 1; }

user=$(docker image inspect -f '{{.Config.User}}' "$image")
[ "$user" = root ] || fail "the ha image runs as '$user', the Supervisor's /data needs root"
for l in io.hass.type io.hass.version io.hass.arch; do
  v=$(docker image inspect -f "{{index .Config.Labels \"$l\"}}" "$image")
  [ -n "$v" ] || fail "the ha image has no label $l"
  [ "$l" != io.hass.type ] || [ "$v" = app ] || fail "io.hass.type is '$v', want app"
  [ "$l" != io.hass.arch ] || case "$v" in amd64|aarch64) ;; *) fail "io.hass.arch is '$v', want amd64 or aarch64" ;; esac
done
if [ -n "$default_image" ]; then
  user=$(docker image inspect -f '{{.Config.User}}' "$default_image")
  case "$user" in nonroot|65532|65532:65532) ;; *) fail "the default image runs as '$user', want nonroot (65532)" ;; esac
  docker image inspect -f '{{range $k, $v := .Config.Labels}}{{$k}}{{"\n"}}{{end}}' "$default_image" | grep -q '^io\.hass\.' && fail "the default image carries io.hass.* labels"
fi
echo "ok: image metadata (ha image: root, io.hass labels; default image: ${default_image:-not checked})"

if [ -n "${HA_APPARMOR:-}" ]; then
  # Like the Supervisor: exactly one "profile" line, and its name is replaced.
  src=$(dirname "$0")/../deploy/homeassistant/tasmofleet/apparmor.txt
  [ "$(grep -c '^profile ' "$src")" = 1 ] || fail "apparmor.txt must hold exactly one line that starts with 'profile '"
  sed "s/^profile tasmofleet /profile $name /" "$src" >"$work/profile"
  sudo apparmor_parser -r "$work/profile" || fail "the kernel's parser refuses apparmor.txt"
  profile=$name
fi

# ready: waits until /readyz answers 200
ready() {
  port=$(docker port "$name" 8080/tcp | head -n1 | sed 's/.*://')
  for _ in $(seq 1 60); do
    [ "$(curl -sk -o /dev/null -w '%{http_code}' "https://127.0.0.1:$port/readyz" || true)" != 200 ] || return 0
    [ "$(docker inspect -f '{{.State.Running}}' "$name")" = true ] || return 1
    sleep 1
  done
  return 1
}

start() {
  cleanup
  printf '%s' "$1" > "$work/options.json"
  docker volume create "$vol" >/dev/null
  # --init: the Supervisor starts every app with the init process of Docker
  docker create --name "$name" --init ${profile:+--security-opt "apparmor=$profile"} -e SUPERVISOR_TOKEN=fake-token-for-the-smoke-test \
    --mount "type=volume,src=$vol,dst=/data,volume-nocopy" -p 127.0.0.1::8080 -p 127.0.0.1::8099 "$image" >/dev/null
  docker cp "$work/options.json" "$name:/data/options.json"
  docker start "$name" >/dev/null
}

start '{"initial_admin_password": "smoke-test-password-1"}'
if ! ready; then echo "FAIL: /readyz did not answer 200 on the UI port" >&2; docker logs "$name" >&2; exit 1; fi
logs=$(docker logs "$name" 2>&1)
case "$logs" in
  *'"level"'*|'{'*) echo "FAIL: the log is JSON, the HA profile must log plain text" >&2; echo "$logs" >&2; exit 1 ;;
esac
echo "$logs" | grep -q 'tasmofleet starting' || { echo "FAIL: no start line in the log" >&2; echo "$logs" >&2; exit 1; }
# The ingress listener answers only INGRESS_PEER (the Supervisor, 172.30.32.2): this request comes from the Docker
# gateway, so a 403 shows both that the listener is up in the HA profile and that the peer pin holds. Anything else
# (000 = nothing listens, 200 = open to every peer) is a failure.
iport=$(docker port "$name" 8099/tcp | head -n1 | sed 's/.*://')
code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$iport/healthz" || true)
[ "$code" = 403 ] || { echo "FAIL: the ingress listener answered '$code' to a peer that is not the Supervisor, want 403" >&2; docker logs "$name" >&2; exit 1; }
echo "ok: valid options, /readyz 200, plain-text log, ingress listener 403 to a foreign peer"

if [ -n "$profile" ]; then
  current=$(sudo cat "/proc/$(docker inspect -f '{{.State.Pid}}' "$name")/attr/current")
  [ "$current" = "$profile (enforce)" ] || fail "the container is not confined: $current"
  echo "$logs" | grep 'tasmofleet starting' | grep -q 'decoder=[0-9]' || fail "the built-in decoder does not run under the profile: $logs"
  docker exec "$name" /usr/local/bin/tasmofleet db snapshot >/dev/null || fail "db snapshot under the profile"
  docker exec "$name" /usr/local/bin/tasmofleet db snapshot --remove || fail "db snapshot --remove under the profile"
  docker exec "$name" /usr/local/bin/tasmofleet healthcheck || fail "healthcheck under the profile"
  docker cp -q "$name:/usr/local/bin/decode-config" "$work/decode-config"
  docker cp -q "$work/decode-config" "$name:/data/decode-config"
  docker restart "$name" >/dev/null
  ready || { docker logs "$name" >&2; fail "/readyz after the restart"; }
  docker logs "$name" 2>&1 | grep -q 'using the decode-config in the data folder' || { docker logs "$name" >&2; fail "a decode-config in /data does not run under the profile"; }
  echo "ok: confined, both decoders and the backup command run"
fi

start '{not json'
for _ in $(seq 1 30); do
  [ "$(docker inspect -f '{{.State.Running}}' "$name")" = false ] && break
  sleep 1
done
[ "$(docker inspect -f '{{.State.Running}}' "$name")" = false ] || { echo "FAIL: malformed options.json did not stop the container" >&2; exit 1; }
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" != 0 ] || { echo "FAIL: exit code 0 on malformed options.json" >&2; exit 1; }
docker logs "$name" 2>&1 | grep -q 'options.json' || { echo "FAIL: the error does not name options.json" >&2; docker logs "$name" >&2; exit 1; }
echo "ok: malformed options.json stops the container, error names the file"

if [ -n "$profile" ]; then
  # One denial on purpose, the last one: without it in the kernel log, an empty list below would prove nothing.
  docker run --rm --security-opt "apparmor=$profile" -e TASMOFLEET_DATA_DIR=/on-purpose "$image" >/dev/null 2>&1 && fail "the profile lets the app write outside /data"
  sudo dmesg >"$work/dmesg" || fail "the kernel log cannot be read"
  grep 'apparmor="DENIED"' "$work/dmesg" | grep "profile=\"$profile\"" >"$work/denied" || true
  grep -q /on-purpose "$work/denied" || fail "the kernel log does not show a denial that must be there, so it cannot show others"
  denied=$(grep -v /on-purpose "$work/denied" || true)
  [ -z "$denied" ] || fail "AppArmor denied something the app does: $denied"
  echo "ok: AppArmor denied nothing"
fi
