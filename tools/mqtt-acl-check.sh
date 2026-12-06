#!/bin/sh
# Checks the broker ACLs of docs/mqtt-broker-acl.md against a real Mosquitto (#840): the ACL blocks of the page are
# extracted as they stand, loaded into a throwaway broker (its own temp dir and a free loopback port, never a
# running broker), and every claim of the page's table is tried with mosquitto_pub and mosquitto_sub as the
# page's users. The same cases run twice: against the ACL file blocks, and against the mosquitto_ctrl lines of the
# Dynamic Security section (Mosquitto 2.1 with its dynsec plugin, which must be installed). Needs mosquitto,
# mosquitto_passwd, mosquitto_ctrl, mosquitto_pub and mosquitto_sub (not part of `make check`:
# `make mqtt-acl-check`). The broker started here is stopped by its own pid only.
#
#   tools/mqtt-acl-check.sh [docs/mqtt-broker-acl.md]
set -eu

doc=${1:-docs/mqtt-broker-acl.md}
for bin in mosquitto mosquitto_passwd mosquitto_ctrl mosquitto_pub mosquitto_sub python3; do
	command -v "$bin" >/dev/null || {
		echo "mqtt-acl-check: $bin is not installed" >&2
		exit 2
	}
done

tmp=$(mktemp -d)
pid=""
cleanup() {
	[ -z "$pid" ] || kill "$pid" 2>/dev/null || true
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

# block <info string>: the content of the fenced block that opens with ```<info string> in the doc
block() {
	awk -v tag="$1" '
		$0 == "```" tag { on = 1; next }
		on && $0 == "```" { exit }
		on { print }
	' "$doc"
}

block acl >"$tmp/acl-default"
block acl-strict >"$tmp/acl-strict"
[ -s "$tmp/acl-default" ] || {
	echo "mqtt-acl-check: no \`\`\`acl block in $doc" >&2
	exit 1
}
[ -s "$tmp/acl-strict" ] || {
	echo "mqtt-acl-check: no \`\`\`acl-strict block in $doc" >&2
	exit 1
}
for info in dynsec dynsec-devices dynsec-strict; do
	block "$info" >"$tmp/$info"
	[ -s "$tmp/$info" ] || {
		echo "mqtt-acl-check: no \`\`\`$info block in $doc" >&2
		exit 1
	}
done

fails=0
checks=0
ok() {
	checks=$((checks + 1))
	echo "ok    $1"
}
bad() {
	checks=$((checks + 1))
	fails=$((fails + 1))
	echo "FAIL  $1"
}

PORT=""
stop_broker() {
	[ -z "$pid" ] || {
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
		pid=""
	}
}
start_broker() { # start_broker <acl file>: the doc's rules plus one test-only user that may see everything
	stop_broker
	cp "$1" "$tmp/acl"
	printf '\nuser witness\ntopic readwrite #\n' >>"$tmp/acl"
	: >"$tmp/pw"
	chmod 0600 "$tmp/pw" "$tmp/acl"
	for u in tasmofleet tasmota homeassistant other dev-1 dev-2 witness; do
		mosquitto_passwd -b "$tmp/pw" "$u" "$u-pw" 2>/dev/null
	done
	PORT=$(python3 -I -c "import socket; s = socket.socket(); s.bind(('127.0.0.1', 0)); print(s.getsockname()[1])")
	printf 'listener %s 127.0.0.1\nallow_anonymous false\npassword_file %s/pw\nacl_file %s/acl\n' "$PORT" "$tmp" "$tmp" >"$tmp/mosquitto.conf"
	mosquitto -c "$tmp/mosquitto.conf" >"$tmp/broker.log" 2>&1 &
	pid=$!
	i=0
	until mosquitto_pub -h 127.0.0.1 -p "$PORT" -u witness -P witness-pw -t ready -m x 2>/dev/null; do
		i=$((i + 1))
		[ "$i" -lt 50 ] || {
			echo "mqtt-acl-check: the broker did not start" >&2
			cat "$tmp/broker.log" >&2
			exit 1
		}
		sleep 0.1
	done
}

# start_dynsec <info string>...: a broker with the Dynamic Security plugin, set up with the mosquitto_ctrl lines of
# the doc's blocks, run through mosquitto_ctrl as they stand. mosquitto_ctrl does not report every failure the same way
# (an unknown subcommand exits 13 without "Error", a missing role prints "Error" and exits 0), so a line fails on a
# non-zero exit status or on "Error" in the output. Added here, not by the doc: the admin's connection options (a file
# for -o), the passwords (createClient asks for one), and two clients for the cases: `witness` (sees and sends everything) and
# `other` (a login that exists and has no role).
dynsec_plugin=${MOSQUITTO_DYNSEC_PLUGIN:-}
if [ -z "$dynsec_plugin" ]; then
	for f in /usr/lib/mosquitto_dynamic_security.so /usr/local/lib/mosquitto_dynamic_security.so /usr/lib/*/mosquitto_dynamic_security.so /usr/lib/mosquitto/mosquitto_dynamic_security.so; do
		[ -f "$f" ] && dynsec_plugin=$f && break
	done
fi
ctrl() { mosquitto_ctrl -o "$tmp/ctrl.conf" "$@" 2>&1 | grep -v -e '^Warning: You are running mosquitto_ctrl without encryption' -e '^This means all of the configuration changes' -e '^$' || true; }
ctrl_fails() { # ctrl_fails <what> <output>: prints and counts a failed line (output ends in rc=N; N != 0, or Error)
	case $2 in *Error*)
		bad "$1: $2"
		return 1
		;;
	esac
	case $(printf '%s\n' "$2" | tail -n 1) in rc=0) ;; *)
		bad "$1: ${2:-no output}"
		return 1
		;;
	esac
}
start_dynsec() {
	stop_broker
	[ -n "$dynsec_plugin" ] || {
		echo "mqtt-acl-check: the Mosquitto dynsec plugin (mosquitto_dynamic_security.so) is not installed; set MOSQUITTO_DYNSEC_PLUGIN" >&2
		exit 2
	}
	rm -f "$tmp/dynsec.json"
	mosquitto_ctrl dynsec init "$tmp/dynsec.json" admin admin-pw >/dev/null 2>&1
	PORT=$(python3 -I -c "import socket; s = socket.socket(); s.bind(('127.0.0.1', 0)); print(s.getsockname()[1])")
	printf 'listener %s 127.0.0.1\nallow_anonymous false\nplugin %s\nplugin_opt_config_file %s/dynsec.json\n' "$PORT" "$dynsec_plugin" "$tmp" >"$tmp/mosquitto.conf"
	printf -- '-h 127.0.0.1\n-p %s\n-u admin\n-P admin-pw\n' "$PORT" >"$tmp/ctrl.conf"
	chmod 0600 "$tmp/ctrl.conf" "$tmp/dynsec.json"
	mosquitto -c "$tmp/mosquitto.conf" >"$tmp/broker.log" 2>&1 &
	pid=$!
	i=0
	until ctrl dynsec getDefaultACLAccess | grep -q publishClientSend; do
		i=$((i + 1))
		[ "$i" -lt 50 ] || {
			echo "mqtt-acl-check: the dynsec broker did not start" >&2
			cat "$tmp/broker.log" >&2
			exit 1
		}
		sleep 0.1
	done
	for info in "$@"; do
		while IFS= read -r line; do
			case $line in "" | "#"*) continue ;; esac
			# the line runs through a shell, as a reader pastes it: an unquoted # would start a comment there
			case $line in "mosquitto_ctrl dynsec createClient "*) cmd="$line -p $(printf '%s' "$line" | awk '{print $4}')-pw" ;; *) cmd=$line ;; esac
			case $cmd in mosquitto_ctrl\ *) ;; *)
				bad "$info: not a mosquitto_ctrl line: $line"
				continue
				;;
			esac
			# the guide's own file runs through sh -c: refuse anything that is more than one plain command
			# (the same set as strings.ContainsAny in internal/mqttbus/aclguide_test.go; keep the two in step)
			case $line in *[\;\&\|\$\`\<\>\(\)\"\\]*)
				bad "$info: shell syntax in a guide line: $line"
				continue
				;;
			esac
			out=$(sh -c 'mosquitto_ctrl() { command timeout 10 mosquitto_ctrl -o "$0" "$@" 2>&1; }; '"$cmd"'; echo "rc=$?"' "$tmp/ctrl.conf" | grep -v -e '^Warning: You are running mosquitto_ctrl without encryption' -e '^This means all of the configuration changes' -e '^$' || true)
			ctrl_fails "$line" "$out" || true
		done <"$tmp/$info"
	done
	# the two clients that only the cases use (not part of the doc)
	for c in 'createRole witness' 'addRoleACL witness publishClientSend \# allow' 'addRoleACL witness publishClientReceive \# allow' 'addRoleACL witness subscribePattern \# allow' 'createClient witness -p witness-pw' 'addClientRole witness witness' 'createClient other -p other-pw'; do
		set -f
		# shellcheck disable=SC2086
		out=$(sh -c 'timeout 10 mosquitto_ctrl -o "$0" dynsec '"$c"'; echo "rc=$?"' "$tmp/ctrl.conf" 2>&1 | grep -v -e '^Warning: You are running mosquitto_ctrl without encryption' -e '^This means all of the configuration changes' -e '^$' || true)
		set +f
		ctrl_fails "$c" "$out" || true
	done
	# the doc's lines trim the admin: it must still get answers from $CONTROL, or every later command goes unanswered
	timeout 10 mosquitto_ctrl -o "$tmp/ctrl.conf" dynsec getDefaultACLAccess 2>&1 | grep -q publishClientReceive || bad "admin gets no answer from \$CONTROL after the guide's lines"
}

# delivers <publisher> <subscriber> <filter> <topic>: "yes" when what <publisher> sends to <topic> reaches
# <subscriber> subscribed to <filter>. Mosquitto answers every SUBSCRIBE as granted and filters at delivery, and drops a
# publish the ACL refuses without an answer, so delivery is the only honest measure.
delivers() {
	rcv="$tmp/rcv"
	: >"$rcv"
	mosquitto_sub -h 127.0.0.1 -p "$PORT" -u "$2" -P "$2-pw" -t "$3" -W 2 -C 1 >"$rcv" 2>/dev/null &
	sp=$!
	sleep 0.4
	mosquitto_pub -h 127.0.0.1 -p "$PORT" -u "$1" -P "$1-pw" -t "$4" -m "m-$$" 2>/dev/null || true
	wait "$sp" 2>/dev/null || true
	if grep -q "m-$$" "$rcv"; then echo yes; else echo no; fi
}

expect_flow() { # <publisher> <topic> <subscriber> <filter> <yes|no>
	got=$(delivers "$1" "$3" "$4" "$2")
	if [ "$got" = "$5" ]; then ok "$1 -> $2 reaches $3 on $4: $5"; else bad "$1 -> $2 reaches $3 on $4: want $5, got $got"; fi
}

# The cases are the same for the ACL file and for Dynamic Security: what the page promises does not depend on how
# the broker is set up. A case that passed on one and failed on the other is a line of the page that is wrong.
cases_acl() {
	# TasmoFleet subscribes to exactly these filters (internal/mqttbus.TopicCodec.Filters, default FullTopic)
	expect_flow witness tele/dev1/STATE tasmofleet 'tele/+/#' yes
	expect_flow witness stat/dev1/RESULT tasmofleet 'stat/+/#' yes
	expect_flow witness tasmota/discovery/AABBCCDDEEFF/config tasmofleet 'tasmota/discovery/+/config' yes
	expect_flow witness cmnd/dev1/WebPassword tasmofleet 'cmnd/#' no
	expect_flow witness cmnd/dev1/WebPassword tasmofleet '#' no
	expect_flow tasmofleet cmnd/dev1/Power witness '#' yes
	expect_flow tasmofleet cmnd/dev1/FileUpload witness '#' yes
	expect_flow tasmofleet tele/dev1/STATE witness '#' no
	expect_flow tasmofleet stat/dev1/RESULT witness '#' no
	expect_flow witness cmnd/dev1/WebPassword tasmota 'cmnd/dev1/#' yes
	expect_flow witness cmnd/tasmotas/Power tasmota 'cmnd/tasmotas/#' yes
	expect_flow witness stat/dev1/RESULT tasmota 'stat/#' no
	expect_flow witness tele/dev1/STATE tasmota 'tele/#' no
	expect_flow witness stat/dev1/RESULT tasmota '#' no
	expect_flow tasmota tele/dev1/LWT witness '#' yes
	expect_flow tasmota stat/dev1/RESULT witness '#' yes
	expect_flow tasmota stat/dev1/FILEDOWNLOAD witness '#' yes
	expect_flow tasmota tasmota/discovery/AABBCCDDEEFF/config witness '#' yes
	expect_flow tasmota cmnd/dev1/Power witness '#' no
	expect_flow tasmota homeassistant/sensor/x/config witness '#' no
	expect_flow witness tele/dev1/STATE homeassistant 'tele/#' yes
	expect_flow witness stat/dev1/RESULT homeassistant 'stat/#' yes
	expect_flow witness tasmota/discovery/AABBCCDDEEFF/config homeassistant 'tasmota/discovery/#' yes
	expect_flow witness homeassistant/status homeassistant 'homeassistant/#' yes
	expect_flow witness cmnd/dev1/WebPassword homeassistant 'cmnd/#' no
	expect_flow witness cmnd/dev1/WebPassword homeassistant 'cmnd/dev1/#' no
	expect_flow witness cmnd/dev1/WebPassword homeassistant '#' no
	expect_flow homeassistant cmnd/dev1/Power tasmota 'cmnd/dev1/#' yes
	expect_flow homeassistant tasmota/discovery/AABBCCDDEEFF/config witness '#' yes
	expect_flow homeassistant tele/dev1/STATE witness '#' no
	# what TasmoFleet sends, and what a device answers, must not reach Home Assistant's subscriptions
	expect_flow tasmofleet cmnd/dev1/WebPassword homeassistant 'cmnd/#' no
	expect_flow tasmofleet cmnd/dev1/FileDownload homeassistant '#' no
	expect_flow tasmota stat/dev1/FILEDOWNLOAD homeassistant 'stat/#' no
	expect_flow tasmota stat/dev1/FILEUPLOAD homeassistant 'stat/#' no
	expect_flow tasmota stat/dev1/RESULT homeassistant 'stat/#' yes
	expect_flow tasmota tele/dev1/STATE homeassistant 'tele/#' yes
	# a login the page does not name has no rights at all
	expect_flow witness cmnd/dev1/WebPassword other '#' no
	expect_flow witness tele/dev1/STATE other 'tele/#' no
	expect_flow witness cmnd/dev1/WebPassword other 'cmnd/#' no
	expect_flow other cmnd/dev1/WebPassword witness '#' no
	expect_flow other tele/dev1/STATE witness '#' no
	# the whole path of one command: TasmoFleet to the device, the device's answer to TasmoFleet
	expect_flow tasmofleet cmnd/dev1/Backlog tasmota 'cmnd/dev1/#' yes
	expect_flow tasmota stat/dev1/RESULT tasmofleet 'stat/+/#' yes
	expect_flow tasmota tele/dev1/LWT tasmofleet 'tele/+/#' yes
	expect_flow tasmota tasmota/discovery/AABBCCDDEEFF/config tasmofleet 'tasmota/discovery/+/config' yes
	# nobody but TasmoFleet and the devices' login can read a command
	expect_flow tasmofleet cmnd/dev1/WebPassword other 'cmnd/#' no
	expect_flow tasmofleet cmnd/dev1/WebPassword tasmota 'cmnd/dev1/#' yes
	# the fallback topic works both ways on the shared login too
	expect_flow tasmofleet cmnd/DVES_000001_fb/Power tasmota 'cmnd/DVES_000001_fb/#' yes
	expect_flow tasmota stat/DVES_000001_fb/RESULT tasmofleet 'stat/+/#' yes
	expect_flow witness cmnd/DVES_000001_fb/Power homeassistant 'cmnd/#' no
}

cases_strict() {
	expect_flow witness cmnd/dev-1/Power dev-1 'cmnd/dev-1/#' yes
	expect_flow witness cmnd/dev-2/Power dev-1 'cmnd/dev-2/#' no
	expect_flow witness cmnd/tasmotas/Power dev-1 'cmnd/tasmotas/#' yes
	expect_flow witness cmnd/dev1/WebPassword dev-1 'cmnd/#' no
	expect_flow witness cmnd/dev1/WebPassword dev-1 '#' no
	expect_flow dev-1 tele/dev-1/LWT witness '#' yes
	expect_flow dev-1 stat/dev-1/RESULT witness '#' yes
	expect_flow dev-1 tasmota/discovery/A4CF12000001/config witness '#' yes
	expect_flow dev-1 tasmota/discovery/A4CF12000001/sensors witness '#' yes
	# a device announces itself only: another device's MAC, or any other, is refused (forged discovery)
	expect_flow dev-1 tasmota/discovery/A4CF12000002/config witness '#' no
	expect_flow dev-1 tasmota/discovery/AABBCCDDEEFF/config witness '#' no
	expect_flow dev-2 tasmota/discovery/A4CF12000002/config witness '#' yes
	expect_flow dev-2 tasmota/discovery/A4CF12000001/config witness '#' no
	expect_flow dev-1 tele/dev-2/LWT witness '#' no
	expect_flow dev-1 stat/dev-2/RESULT witness '#' no
	expect_flow dev-1 cmnd/dev-2/Power witness '#' no
	# a command to dev-2 reaches dev-2 only, and dev-1 cannot read it
	expect_flow tasmofleet cmnd/dev-2/WebPassword dev-2 'cmnd/dev-2/#' yes
	expect_flow tasmofleet cmnd/dev-2/WebPassword dev-1 'cmnd/dev-2/#' no
	expect_flow tasmofleet cmnd/tasmotas/Power dev-1 'cmnd/tasmotas/#' yes
	expect_flow witness tele/dev1/STATE tasmofleet 'tele/+/#' yes
	expect_flow witness stat/dev1/RESULT tasmofleet 'stat/+/#' yes
	expect_flow witness cmnd/dev1/WebPassword tasmofleet 'cmnd/#' no
	expect_flow witness cmnd/dev1/WebPassword homeassistant 'cmnd/#' no
	expect_flow homeassistant cmnd/dev-1/Power dev-1 'cmnd/dev-1/#' yes
	expect_flow witness cmnd/dev1/WebPassword other '#' no
	# the fallback topic works both ways: the command in on cmnd/<MqttClient>_fb, the answer out on stat/<MqttClient>_fb
	expect_flow tasmofleet cmnd/DVES_000001_fb/Power dev-1 'cmnd/DVES_000001_fb/#' yes
	expect_flow tasmofleet cmnd/DVES_000002_fb/Power dev-1 'cmnd/DVES_000002_fb/#' no
	expect_flow tasmofleet cmnd/DVES_000001_fb/Power dev-2 'cmnd/DVES_000001_fb/#' no
	expect_flow homeassistant cmnd/DVES_000001_fb/Power dev-1 'cmnd/DVES_000001_fb/#' yes
	expect_flow dev-1 stat/DVES_000001_fb/RESULT tasmofleet 'stat/+/#' yes
	expect_flow dev-1 stat/DVES_000001_fb/RESULT witness '#' yes
	expect_flow dev-1 stat/DVES_000002_fb/RESULT witness '#' no
	expect_flow dev-2 stat/DVES_000001_fb/RESULT witness '#' no
	expect_flow dev-1 stat/DVES_000001_fb/FILEDOWNLOAD homeassistant 'stat/#' no
	expect_flow dev-1 stat/DVES_000001_fb/RESULT homeassistant 'stat/#' yes
}

# on Dynamic Security the admin that `init` made must not read anything either (the doc removes its `#`)
cases_dynsec_admin() {
	expect_flow witness cmnd/dev1/WebPassword admin '#' no
	expect_flow witness stat/dev1/FILEDOWNLOAD admin '#' no
	expect_flow witness tele/dev1/STATE admin 'tele/#' no
}

echo "== acl block (TasmoFleet, the devices' login, Home Assistant)"
start_broker "$tmp/acl-default"
cases_acl

echo "== acl-strict block (one login per device)"
start_broker "$tmp/acl-strict"
cases_strict

echo "== dynsec blocks, shared devices' login"
start_dynsec dynsec dynsec-devices
cases_acl
cases_dynsec_admin

echo "== dynsec blocks, one login per device"
start_dynsec dynsec dynsec-strict
cases_strict
cases_dynsec_admin

echo
if [ "$fails" -ne 0 ]; then
	echo "mqtt-acl-check: $fails of $checks checks FAILED ($(mosquitto -h 2>&1 | sed -n 's/^mosquitto version //p' | head -1))"
	exit 1
fi
echo "mqtt-acl-check: all $checks checks passed (mosquitto $(mosquitto -h 2>&1 | sed -n 's/^mosquitto version //p' | head -1))"
