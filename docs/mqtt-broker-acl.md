# Broker ACL for TasmoFleet

> [!CAUTION]
> **Without an access control list (ACL) on your MQTT broker, every client of the broker can read the commands
> TasmoFleet sends, the passwords in them, and the complete configuration dump of every device it backs up or
> restores.** On a usual Tasmota both MQTT and HTTP are unencrypted, but over MQTT the _broker_ hands every command,
> and the device's reply, to every client that may subscribe to the device's topics: Home Assistant, Node-RED, MQTT
> Explorer, a logger, any other device with the same login. An ACL that lets only TasmoFleet and the devices read
> them is what keeps those clients out. Set it up before you use TasmoFleet's MQTT features. This page has a ready
> ACL and a way to check it.

Since 0.37.0 MQTT is the first way TasmoFleet talks to a device that is online on its broker: reads, changes made in
the console, in settings and in bulk, Make compliant, backups and restores. HTTP is used only when MQTT is not set up
or cannot carry the operation ([what uses HTTP](security/mqtt-transport.md)). Secrets are no reason to prefer HTTP:
HTTP to a Tasmota is plain too, and carries the web password in every request. What differs is who else can read it:
over HTTP whoever can watch the device network, over MQTT in addition every client the broker lets subscribe to the
device's topics.

## What crosses the broker

| What                                                                            | Topic (default FullTopic)                                                 | Carries                                                                                                                        |
| ------------------------------------------------------------------------------- | ------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| A command or setting TasmoFleet sends (console, settings, bulk, Make compliant) | `cmnd/<topic>/<Command>`                                                  | The command, so also `WebPassword`, `Password1`, `SSId1`, `MqttPassword`, `OtaUrl` logins                                      |
| The device's answer and its state                                               | `stat/<topic>/...`, `tele/<topic>/...`                                    | Replies, power state, sensor values, firmware and network facts                                                                |
| A backup (`FileDownload`)                                                       | start on `cmnd/<topic>/FileDownload`, dump on `stat/<topic>/FILEDOWNLOAD` | The device's MQTT password in the start command, then **the whole settings dump**: Wi-Fi, web and MQTT passwords, tokens, keys. On a firmware built with `USE_UFILESYS_MQTT` (#924) also **every file** on the same topics, each after a start with the MQTT password: Berry scripts with their tokens, the TLS private key (`/tlskey`), Zigbee data |
| A password test (#609, `FileDownload`, stopped at once)                         | start on `cmnd/<topic>/FileDownload`, one chunk on `stat/<topic>/FILEDOWNLOAD` | The device's MQTT password in the start command and, when the device accepts it, one chunk of its settings dump (every password in it) |
| A restore (`FileUpload`)                                                        | `cmnd/<topic>/FileUpload`                                                 | The device's MQTT password and the whole dump in chunks. On a firmware built with `USE_UFILESYS_MQTT` (#1066) also every file the restore writes, on the same topic |
| Discovery                                                                       | `tasmota/discovery/<MAC>/config`                                          | Names, topics, MAC, firmware (retained)                                                                                        |

Logs, the audit log and the UI of TasmoFleet mask these secrets; the broker does not.

## Who needs which topics

One login per kind of client. Everything a client does not need stays closed.

| Login               | Reads                                                        | Writes                                             | Why                                                                                                                                                                                                                                                                                                                       |
| ------------------- | ------------------------------------------------------------ | -------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| TasmoFleet          | `stat/#`, `tele/#`, `tasmota/discovery/+/config`             | `cmnd/#`                                           | It subscribes to exactly `tele/+/#`, `stat/+/#` and `tasmota/discovery/+/config` and publishes commands to `cmnd/<topic>/<Command>` (a test in the repository checks this against the code). It never reads `cmnd/`, so it does not need to.                                                                              |
| The Tasmota devices | `cmnd/#`                                                     | `stat/#`, `tele/#`, `tasmota/discovery/#`          | Tasmota subscribes to `cmnd/<topic>/#`, to its group topics and to its fallback topic, and publishes `tele/`, `stat/` and its discovery messages (Tasmota 15.1.0, `xdrv_02_9_mqtt.ino`, `xdrv_12_discovery.ino`).                                                                                                         |
| Home Assistant      | `tele/#`, `stat/#`, `tasmota/discovery/#`, `homeassistant/#` | `cmnd/#`, `tasmota/discovery/#`, `homeassistant/#` | Its Tasmota integration (the `hatasmota` library 0.10.2) subscribes to `<discovery prefix>/#`, to `tele/<topic>/{LWT,STATE,SENSOR}` and `stat/<topic>/{RESULT,STATUS,STATUS<n>,BUTTON<n>,SWITCH<n>}`, and publishes commands to `cmnd/<topic>/...`; it also clears retained discovery messages. It does not read `cmnd/`. |
| Everyone else       | nothing                                                      | nothing                                            | A login the file does not name has no rights at all.                                                                                                                                                                                                                                                                      |

The ACL below also keeps Home Assistant away from the two topics that carry a transfer, `stat/+/FILEDOWNLOAD` and
`stat/+/FILEUPLOAD`, although it may read the rest of `stat/`. A device also sends one empty message to its own
`cmnd/<topic>/POWER` after it connects (an old courtesy to ioBroker, `xdrv_02_9_mqtt.ino`); the ACL drops it, which
does no harm. Add `topic write cmnd/+/POWER` to the devices' block if you run ioBroker.

Tasmota repeats some arguments in its answer on `stat/<topic>/RESULT`, and Home Assistant reads that topic (its Tasmota
integration needs it), so the ACL does not keep these answers from it: an OtaUrl with a login in it, SSId, rule text,
and a new password set with `WebPassword`, `Password1`/`Password2` or `MqttPassword`, which Tasmota answers in clear.
Tasmota masks the answer only for `WebPassword2`, `Password3`/`Password4` and `MqttPassword2` (same effect, answer
`****`), so type those spellings in the console or a bulk command (Tasmota 16.0.0 source: `CmndWebPassword`,
`CmndPassword`, `CmndMqttPassword`).

## The ACL

The file below is what `make mqtt-acl-check` loads into a throwaway Mosquitto and tries line by line
(`tools/mqtt-acl-check.sh`). It uses the default topic layout (`cmnd`, `stat`, `tele`, FullTopic `%prefix%/%topic%/`).
With another layout, change the topic filters the same way.

<!-- The block below is read by tools/mqtt-acl-check.sh (the info string "acl") and by a test in internal/mqttbus. -->

```acl
# TasmoFleet: sends commands, reads what the devices answer and report.
user tasmofleet
topic write cmnd/#
topic read stat/#
topic read tele/#
topic read tasmota/discovery/+/config

# The Tasmota devices (all of them with one login): read their commands, report.
user tasmota
topic read cmnd/#
topic write stat/#
topic write tele/#
topic write tasmota/discovery/#

# Home Assistant: sends commands, reads state and discovery, never a command.
user homeassistant
topic write cmnd/#
topic read stat/#
topic read tele/#
topic deny stat/+/FILEDOWNLOAD
topic deny stat/+/FILEUPLOAD
topic readwrite tasmota/discovery/#
topic readwrite homeassistant/#
```

What each line does, and what happens without it:

- `user tasmofleet`: the rules below it belong to this login. A login that no `user` line names gets no rights.
- `topic write cmnd/#`: TasmoFleet publishes every command to `cmnd/<topic>/<Command>`. Without it nothing can be changed over MQTT; TasmoFleet then falls back to HTTP where it can.
- `topic read stat/#` and `topic read tele/#`: the device's answers (`stat/<topic>/RESULT`, `FILEDOWNLOAD`, `STATUS<n>`) and its state, online marker (`tele/<topic>/LWT`) and telemetry. Without them reads, backups and the device list over MQTT stop working.
- `topic read tasmota/discovery/+/config`: the retained discovery message of each device, which is how TasmoFleet finds new devices.
- `user tasmota` with `topic read cmnd/#`: each device subscribes to its own `cmnd/<topic>/#`, its group topics and its fallback topic. All devices share this login here, so each can read the commands of the others (see the stricter variant below).
- `topic write stat/#`, `topic write tele/#`: answers and telemetry, also the answers on the fallback topic (`stat/<MqttClient>_fb/`). `topic write tasmota/discovery/#`: the retained discovery messages (`config`, `sensors`).
- `user homeassistant`: the internal login of the Mosquitto app. `topic write cmnd/#` lets it switch things; there is deliberately no `topic read cmnd/#`.
- `topic read stat/#`, `topic read tele/#`, `topic readwrite tasmota/discovery/#`: what the Tasmota integration subscribes to, and the discovery messages it clears.
- `topic deny stat/+/FILEDOWNLOAD` and `FILEUPLOAD`: a `deny` beats every other rule of the login, so Home Assistant does not receive the dump of a backup although it reads the rest of `stat/`.
- `topic readwrite homeassistant/#`: Home Assistant's own MQTT discovery and its birth and will message (`homeassistant/status`). Add a line for every other thing that talks to the broker through this login (for example `topic readwrite zigbee2mqtt/#`); a topic the file does not allow is silently refused.

Passwords are not in this file. Give each login its own strong password.

### Check that it works

With `mosquitto_sub` and `mosquitto_pub` from any computer that reaches the broker. Replace `BROKER`. Mosquitto
answers a subscription to a topic the login may not read as _granted_ and simply never delivers anything, so the check
is whether a message arrives, not what the subscribe answer says.

1. In one terminal listen as a login that must not see commands (Home Assistant's login, then once more as a login
   the file does not name, or a Home Assistant person account):

   ```sh
   mosquitto_sub -h BROKER -u homeassistant -P '<its password>' -t '#' -v -W 20
   ```

2. In a second terminal send a command as TasmoFleet's login, and a device's answer as the devices' login:

   ```sh
   mosquitto_pub -h BROKER -u tasmofleet -P '<its password>' -t 'cmnd/test-device/WebPassword' -m 'secret-check'
   mosquitto_pub -h BROKER -u tasmota -P '<its password>' -t 'stat/test-device/FILEDOWNLOAD' -m 'dump-check'
   ```

3. The listener must print **nothing** for either message. If it prints `cmnd/test-device/WebPassword secret-check`
   or `stat/test-device/FILEDOWNLOAD dump-check`, that login can read your commands and backups: the ACL is not in force.
4. As a last step make sure the way TasmoFleet works is open: listen as `tasmofleet` on `stat/+/#` and publish
   `stat/test-device/RESULT` as `tasmota`; this one must arrive.

`make mqtt-acl-check` does all of this, and more, against a throwaway Mosquitto with the ACL blocks of this page.

## Mosquitto app in Home Assistant

> [!CAUTION]
> **The ACL does not work in the Mosquitto app 7.x at the moment.** Checked with app 7.1.3 (Mosquitto 2.1.2, with the
> documented `customize` recipe): the files load, the log says so, and a login with no rights still subscribes to `#`
> and reads every command. Even `topic deny #` for it changes nothing. The app's authentication plugin answers every
> permission check with "allowed" before Mosquitto's own `acl_file` is asked. This is a known problem of the app since
> 7.0.0 ([app-mosquitto #5](https://github.com/home-assistant/app-mosquitto/issues/5); a fix is proposed in
> [app-mosquitto #6](https://github.com/home-assistant/app-mosquitto/pull/6), open on 2026-11-15). Until a fixed
> version is installed, **a broker run by this app has no ACL**, whatever files you add. Run the check above after
> every app update; it is the only way to know.
> What you can do now: use another broker for the devices (the plain Mosquitto section below, or a second
> Mosquitto container beside Home Assistant), or an app version from before 7.0 (reported to enforce the ACL, not tried
> here).

The steps below are the ones the app documents ([DOCS.md of the app](https://github.com/home-assistant/app-mosquitto/blob/main/mosquitto/DOCS.md)).
They are correct for a version that enforces `acl_file`.

1. **Logins.** In the app's _Configuration_ add a login for the devices and one for TasmoFleet (the app names Home
   Assistant's own users `homeassistant` and `addons`; they are reserved and exist without configuration):

   ```yaml
   logins:
     - username: tasmofleet
       password: <a long password>
     - username: tasmota
       password: <another long password>
   ```

   A Home Assistant person account (Settings, People) can log in to the broker with its Home Assistant password too.
   The ACL gives such a login nothing unless you name it in the file.

2. **Enable `customize`** in the same configuration, then save and restart the app:

   ```yaml
   customize:
     active: true
     folder: mosquitto
   ```

3. **Two files in the `share` folder** (Samba share `share`, or `/usr/share/hassio/share` on the host), in a folder named like `customize.folder`:
   - `share/mosquitto/acl.conf`, one line:

     ```text
     acl_file /share/mosquitto/accesscontrollist
     ```

   - `share/mosquitto/accesscontrollist`: the ACL from above. The app's documentation says Home Assistant expects
     `homeassistant` and `addons` to have access to every topic (`topic readwrite #`) and that you run into problems
     otherwise. The ACL above restricts `homeassistant` to what the Tasmota integration needs; if something else breaks,
     add its topics, or give it `topic readwrite #` with the two `deny` lines kept (the deny lines still keep the
     transfers away from it, the commands not). Apps that take their MQTT login from the Supervisor (Zigbee2MQTT,
     Node-RED and others) connect as `addons`; add `user addons` and the topics those apps need, or `topic readwrite #`
     if you trust them with everything, commands included.

4. Restart the app, read its log (a line `Warning: File ... has world readable permissions` means set the file to
   mode 0600), then run the check above.

5. **Set the login on TasmoFleet and the devices.** System, MQTT in TasmoFleet: broker host, the `tasmofleet` user and
   its password. On every Tasmota: Configuration, Configure MQTT, user `tasmota` and its password (or in the console
   `Backlog MqttUser tasmota; MqttPassword <password>`). Change them device by device and keep a device's web page
   reachable until it is back on the broker: a device with a wrong login cannot be reached over MQTT.

### Stricter: one login per device

With one login for all devices every device can read the commands (and so the secrets) sent to the others, and a
stolen device login can read and write every `stat` and `tele` topic. Worth it when the devices are not all yours or
live on a network you do not control; it costs one login and four lines per device. The login name must be the
device's **Topic**; the `pattern` lines apply `%u` (the login's name) to every login:

<!-- Read by tools/mqtt-acl-check.sh (the info string "acl-strict"). -->

```acl-strict
# TasmoFleet and Home Assistant: as above.
user tasmofleet
topic write cmnd/#
topic read stat/#
topic read tele/#
topic read tasmota/discovery/+/config

user homeassistant
topic write cmnd/#
topic read stat/#
topic read tele/#
topic deny stat/+/FILEDOWNLOAD
topic deny stat/+/FILEUPLOAD
topic readwrite tasmota/discovery/#
topic readwrite homeassistant/#

# Every login, for its own name only: its commands in, its answers and telemetry out.
pattern read cmnd/%u/#
pattern write stat/%u/#
pattern write tele/%u/#

# One block per device (dev-1 is the device's Topic, MqttUser dev-1). Its own discovery messages (its MAC), the default
# group topic, and its fallback topic in both directions: commands in on cmnd/<MqttClient>_fb, answers out on stat/<MqttClient>_fb.
user dev-1
topic write tasmota/discovery/A4CF12000001/#
topic read cmnd/tasmotas/#
topic read cmnd/DVES_000001_fb/#
topic write stat/DVES_000001_fb/#

user dev-2
topic write tasmota/discovery/A4CF12000002/#
topic read cmnd/tasmotas/#
topic read cmnd/DVES_000002_fb/#
topic write stat/DVES_000002_fb/#
```

The device-specific lines are per device because Mosquitto accepts `%u` and `%c` only as a whole topic level, and
`_fb` is a suffix, not a level. They need two facts from each device:

- **The MAC** in `tasmota/discovery/<MAC>/#`: 12 upper-case hex digits, the topic is case sensitive. Take it from the
  device's retained `tasmota/discovery/<MAC>/config`. A device can then announce only itself: a stolen login can no
  longer forge the discovery message of another device (Tasmota 16.0.0, `xdrv_12_discovery.ino`: `config` and
  `sensors` under `tasmota/discovery/<MAC>/`).
- **The fallback name**: Tasmota builds the fallback topic from `MqttClient`, not from the MAC. `DVES_` plus the last
  six hex digits of the MAC is only its default. Take the name from the `FallbackTopic` the device reports in its
  `tele/<topic>/INFO1` message (or `MqttClient` from `Status 6`), and change the two lines when you change `MqttClient`.

The fallback topic works in both directions: a command to `cmnd/<MqttClient>_fb/` makes the device answer on
`stat/<MqttClient>_fb/` (Tasmota 16.0.0, `support_tasmota.ino` `GetTopic_P`, `support_command.ino`), so the login needs
the read of the one and the write of the other. With only `stat/%u/#` the answers to a fallback command are dropped
without a trace.

Limits: `%u` must not contain MQTT wildcards, so give logins plain names (the app 7.x sets
`auth_plugin_deny_special_chars false`, check the name you choose).

## Plain Mosquitto

Not the Home Assistant app: a package or container. `mosquitto.conf`:

```text
listener 1883
allow_anonymous false
password_file /etc/mosquitto/passwd
acl_file /etc/mosquitto/acl
```

```sh
mosquitto_passwd -c /etc/mosquitto/passwd tasmofleet   # asks for the password; without -c for the next logins
mosquitto_passwd /etc/mosquitto/passwd tasmota
mosquitto_passwd /etc/mosquitto/passwd homeassistant
```

Put the ACL from above in `/etc/mosquitto/acl`, restart, and run the check. The ACL file is read at start; send
`SIGHUP` to reload it. Home Assistant's MQTT integration then uses the `homeassistant` login you created. Verified with
Mosquitto 2.1.2: `make mqtt-acl-check` (below).

## Dynamic Security (Mosquitto 2.1)

Mosquitto's Dynamic Security plugin keeps logins and rights in a JSON file and changes them while the broker runs, with
`mosquitto_ctrl`. It is an alternative to the password file and `acl_file` above for a broker you run yourself; the
rights are the same as in the two ACL blocks. The commands below are for you to run against your broker: TasmoFleet
neither sets up nor changes the broker, and has no login for `mosquitto_ctrl`.

Four things differ from the file, and each one leaves an open broker when it is missed:

1. **Set the default access to deny.** After `mosquitto_ctrl dynsec init` delivery is open by default
   (`publishClientReceive` is `allow`, found with Mosquitto 2.1.2): a login receives whatever its `subscribePattern`
   lets it subscribe to, and a missing delivery rule closes nothing. The first block closes `publishClientSend`,
   `publishClientReceive` and `subscribe`, so a login has exactly the rights it is given and a client no role names has
   none.
2. **A deny needs a higher priority than the allow it overlaps.** Dynamic Security takes the ACL with the highest
   priority that matches; an ACL without a priority has priority 0. The file ACL lets a `deny` beat every other rule
   of the login whatever the order, Dynamic Security does not: the two `deny` lines for Home Assistant carry priority
   10 over the `stat/#` allows at 0.
3. **`%u` in a role needs Mosquitto 2.1.** The per-device variant uses it; the other blocks do not.
4. **The admin that `init` creates reads everything.** Its role has `#` for receive and subscribe, so it reads every
   command and every backup dump. The first block removes both and keeps `$CONTROL/dynamic-security/#`: without it
   `mosquitto_ctrl` gets no answer. Until you have run it, do not use that login for anything else.

Set up: `mosquitto.conf` loads the plugin instead of `password_file` and `acl_file` (the path of the plugin differs by
distribution), `mosquitto_ctrl dynsec init` writes the file with the first login, and you run the blocks below as that
admin. The listener below is plain. Put the connection options into `~/.config/mosquitto_ctrl`, one per line (`-h
localhost`, `-p 1883`, `-u admin`, `-P <password>`), and `chmod 600` it. `mosquitto_ctrl` reads that file by default, so
the lines below run as they stand. Delete the file when you are done. Do not put `-P` on the command line: it leaves the
admin's password in the shell history and the process list. Run them on the broker host itself: `mosquitto_ctrl` warns
that passwords cross the network in clear without TLS, so from another machine use a TLS listener (certfile, keyfile)
and put `--cafile` into the same file. `createClient` asks for the password; give each login its own strong one.
Quote the `#` as the lines do: an unquoted `#` starts a comment in a shell.

```text
listener 1883
allow_anonymous false
plugin /usr/lib/mosquitto_dynamic_security.so
plugin_opt_config_file /var/lib/mosquitto/dynamic-security.json
```

```sh
mosquitto_ctrl dynsec init /var/lib/mosquitto/dynamic-security.json admin   # asks for the admin's password
```

<!-- Read by tools/mqtt-acl-check.sh (the info strings "dynsec", "dynsec-devices", "dynsec-strict") and by a test in internal/mqttbus. -->

First, the defaults, the admin, TasmoFleet and Home Assistant (the same rights as the `acl` block):

```dynsec
# Close what init leaves open: a client no role names gets nothing, not even deliveries.
mosquitto_ctrl dynsec setDefaultACLAccess publishClientSend deny
mosquitto_ctrl dynsec setDefaultACLAccess publishClientReceive deny
mosquitto_ctrl dynsec setDefaultACLAccess subscribe deny

# The admin of init reads everything; keep only $CONTROL/dynamic-security/#.
mosquitto_ctrl dynsec removeRoleACL admin publishClientReceive '#'
mosquitto_ctrl dynsec removeRoleACL admin subscribePattern '#'

# TasmoFleet: sends commands, reads what the devices answer and report.
mosquitto_ctrl dynsec createRole tasmofleet
mosquitto_ctrl dynsec addRoleACL tasmofleet publishClientSend cmnd/# allow
mosquitto_ctrl dynsec addRoleACL tasmofleet subscribePattern stat/# allow
mosquitto_ctrl dynsec addRoleACL tasmofleet publishClientReceive stat/# allow
mosquitto_ctrl dynsec addRoleACL tasmofleet subscribePattern tele/# allow
mosquitto_ctrl dynsec addRoleACL tasmofleet publishClientReceive tele/# allow
mosquitto_ctrl dynsec addRoleACL tasmofleet subscribePattern tasmota/discovery/+/config allow
mosquitto_ctrl dynsec addRoleACL tasmofleet publishClientReceive tasmota/discovery/+/config allow
mosquitto_ctrl dynsec createClient tasmofleet
mosquitto_ctrl dynsec addClientRole tasmofleet tasmofleet

# Home Assistant: sends commands, reads state and discovery, never a command, never a transfer.
mosquitto_ctrl dynsec createRole homeassistant
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientSend cmnd/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientSend tasmota/discovery/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientSend homeassistant/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant subscribePattern stat/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive stat/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant subscribePattern tele/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive tele/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant subscribePattern tasmota/discovery/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive tasmota/discovery/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant subscribePattern homeassistant/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive homeassistant/# allow
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive stat/+/FILEDOWNLOAD deny 10
mosquitto_ctrl dynsec addRoleACL homeassistant publishClientReceive stat/+/FILEUPLOAD deny 10
mosquitto_ctrl dynsec createClient homeassistant
mosquitto_ctrl dynsec addClientRole homeassistant homeassistant
```

Then **one** of the two device variants. All devices with one login (the `acl` block's `user tasmota`):

```dynsec-devices
mosquitto_ctrl dynsec createRole tasmota
mosquitto_ctrl dynsec addRoleACL tasmota subscribePattern cmnd/# allow
mosquitto_ctrl dynsec addRoleACL tasmota publishClientReceive cmnd/# allow
mosquitto_ctrl dynsec addRoleACL tasmota publishClientSend stat/# allow
mosquitto_ctrl dynsec addRoleACL tasmota publishClientSend tele/# allow
mosquitto_ctrl dynsec addRoleACL tasmota publishClientSend tasmota/discovery/# allow
mosquitto_ctrl dynsec createClient tasmota
mosquitto_ctrl dynsec addClientRole tasmota tasmota
```

Or one login per device (the `acl-strict` block; read [Stricter: one login per device](#stricter-one-login-per-device)
for the MAC and the fallback name first). Do not run both: the shared `tasmota` role reads every device's commands and
would undo the strict variant. `tasmota-self` is the role of every device login (`%u` needs Mosquitto 2.1), the role of
each device holds what is its alone:

```dynsec-strict
# Every device login, for its own name only: its commands in, its answers and telemetry out.
mosquitto_ctrl dynsec createRole tasmota-self
mosquitto_ctrl dynsec addRoleACL tasmota-self subscribePattern cmnd/%u/# allow
mosquitto_ctrl dynsec addRoleACL tasmota-self publishClientReceive cmnd/%u/# allow
mosquitto_ctrl dynsec addRoleACL tasmota-self publishClientSend stat/%u/# allow
mosquitto_ctrl dynsec addRoleACL tasmota-self publishClientSend tele/%u/# allow

# One role and one client per device (dev-1 is the device's Topic, MqttUser dev-1): its discovery messages, the default
# group topic and its fallback topic in both directions.
mosquitto_ctrl dynsec createRole dev-1
mosquitto_ctrl dynsec addRoleACL dev-1 publishClientSend tasmota/discovery/A4CF12000001/# allow
mosquitto_ctrl dynsec addRoleACL dev-1 subscribePattern cmnd/tasmotas/# allow
mosquitto_ctrl dynsec addRoleACL dev-1 publishClientReceive cmnd/tasmotas/# allow
mosquitto_ctrl dynsec addRoleACL dev-1 subscribePattern cmnd/DVES_000001_fb/# allow
mosquitto_ctrl dynsec addRoleACL dev-1 publishClientReceive cmnd/DVES_000001_fb/# allow
mosquitto_ctrl dynsec addRoleACL dev-1 publishClientSend stat/DVES_000001_fb/# allow
mosquitto_ctrl dynsec createClient dev-1
mosquitto_ctrl dynsec addClientRole dev-1 tasmota-self
mosquitto_ctrl dynsec addClientRole dev-1 dev-1

mosquitto_ctrl dynsec createRole dev-2
mosquitto_ctrl dynsec addRoleACL dev-2 publishClientSend tasmota/discovery/A4CF12000002/# allow
mosquitto_ctrl dynsec addRoleACL dev-2 subscribePattern cmnd/tasmotas/# allow
mosquitto_ctrl dynsec addRoleACL dev-2 publishClientReceive cmnd/tasmotas/# allow
mosquitto_ctrl dynsec addRoleACL dev-2 subscribePattern cmnd/DVES_000002_fb/# allow
mosquitto_ctrl dynsec addRoleACL dev-2 publishClientReceive cmnd/DVES_000002_fb/# allow
mosquitto_ctrl dynsec addRoleACL dev-2 publishClientSend stat/DVES_000002_fb/# allow
mosquitto_ctrl dynsec createClient dev-2
mosquitto_ctrl dynsec addClientRole dev-2 tasmota-self
mosquitto_ctrl dynsec addClientRole dev-2 dev-2
```

A read in the ACL file is two things here: the `subscribePattern` (may subscribe) and the `publishClientReceive` (gets the
messages). Leave one out and the device or TasmoFleet silently receives nothing. Then run the check of
[the ACL section](#check-that-it-works) with the logins you created. `make mqtt-acl-check` runs these lines, as
they stand in this page, against a throwaway Mosquitto 2.1 with the dynsec plugin and tries the same cases as for the
file.

> [!NOTE]
> **Dynamic Security in the Home Assistant Mosquitto app is not verified.** The app's authentication plugin answers
> every permission check with "allowed" before the broker's own rules are asked (see the caution above), which may also
> bypass Dynamic Security. Nothing here was tried with it; do not assume the blocks work there. Use a broker you run
> yourself.

## EMQX

Not tried; the rules are the same, in EMQX's own syntax. In EMQX 5 the file-based authorization source
(`etc/acl.conf`) takes one rule per line, `{allow | deny, who, publish | subscribe | all, [topics]}.`; rules are
checked top to bottom and the first match decides, so end the file with `{deny, all}.`. In outline, for the
logins above (check the syntax against the documentation of your EMQX version before use):

```text
{allow, {username, "tasmofleet"}, publish, ["cmnd/#"]}.
{allow, {username, "tasmofleet"}, subscribe, ["stat/#", "tele/#", "tasmota/discovery/+/config"]}.
{allow, {username, "tasmota"}, subscribe, ["cmnd/#"]}.
{allow, {username, "tasmota"}, publish, ["stat/#", "tele/#", "tasmota/discovery/#"]}.
{deny, {username, "homeassistant"}, all, ["stat/+/FILEDOWNLOAD", "stat/+/FILEUPLOAD"]}.
{allow, {username, "homeassistant"}, publish, ["cmnd/#", "tasmota/discovery/#", "homeassistant/#"]}.
{allow, {username, "homeassistant"}, subscribe, ["stat/#", "tele/#", "tasmota/discovery/#", "homeassistant/#"]}.
{deny, all}.
```

## What was checked, and what was not

Checked on 2026-11-15:

- **The ACL blocks on a real Mosquitto 2.1.2** (the version the Mosquitto app ships): `tools/mqtt-acl-check.sh`
  (`make mqtt-acl-check`) extracts the `acl` and `acl-strict` blocks of this page, starts a throwaway broker on a free
  loopback port and tries every line of the tables above with `mosquitto_pub` and `mosquitto_sub`: what each login may
  subscribe to, which messages reach whom, and that a login without rights and Home Assistant never receive a command or
  a transfer. Since 2026-12-06 it also tries what the strict variant promises: a device login writes only its own
  discovery topic, and the fallback topic works in both directions. It needs `mosquitto` installed and is not part of
  `make check`.
- **The Dynamic Security blocks on a real Mosquitto 2.1.2** (2026-12-06): the same script starts a second throwaway
  broker with the dynsec plugin, runs the `dynsec`, `dynsec-devices` and `dynsec-strict` lines of this page as they
  stand through `mosquitto_ctrl` (the connection options and the passwords are added by the script), and tries the same
  cases as for the file, plus that the trimmed admin reads nothing. It needs `mosquitto_ctrl` and the plugin
  (`mosquitto_dynamic_security.so`) as well. A test in `internal/mqttbus` checks the shape of the blocks: the defaults,
  that each deny has a higher priority than the allow it overlaps, the admin's trim.
- **TasmoFleet's own topics** are read from the code: a test (`internal/mqttbus`) fails when the `tasmofleet` rules of
  the first block no longer cover the filters TasmoFleet subscribes to or the topics it publishes to.
- **The Mosquitto app 7.1.3**: its published container image, started with its own start scripts and the configuration
  above, against a stand-in for the Home Assistant Supervisor (login check only; no Home Assistant). The customize
  recipe loads and is not enforced (see the caution above); logins and a Home Assistant person account could log in.
- **Tasmota 15.1.0** (source: what a device subscribes to and publishes) and **`hatasmota` 0.10.2** (what Home
  Assistant's Tasmota integration subscribes to and publishes).
- **Which password commands Tasmota answers in clear** (`WebPassword`, `Password1`/`Password2`, `MqttPassword`) and
  which it masks: read in the Tasmota 16.0.0 source (`CmndWebPassword`, `CmndPassword`, `CmndMqttPassword`), not tried
  on a device.

Not checked: a real Home Assistant installation with the app (no Supervisor here), the app before 7.0, a fixed app
(none is released), **Dynamic Security in the Mosquitto app**, a Dynamic Security broker older than 2.1, EMQX, a real
Tasmota device or TasmoFleet connecting to a restricted broker, and the per-device variants on a device (that a device
sends its discovery to `tasmota/discovery/<MAC>/` and answers on `stat/<MqttClient>_fb/` is read in the Tasmota 16.0.0
source, not tried). Statements about them above say so.
