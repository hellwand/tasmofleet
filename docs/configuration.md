# Configuration reference

Every environment variable of tasmofleet is listed here, once. The table is checked against
`internal/config` by a test (`configdoc_test.go`), so it cannot drift from the code.

A fresh install needs **no** variable at all. Everything that is not a bootstrap setting is
configured on the System settings page after the first sign-in and stored in the database.

## How a variable is read

- Variables carry the prefix `TASMOFLEET_`. The same keys (prefix optional) may be written to
  `/data/tasmofleet.env` as `KEY=value` lines; a real environment variable wins over the file.
  Another file can be named with `TASMOFLEET_CONFIG_FILE`. In the environment the prefix is
  required: a sign-in variable without it (`AUTH_MODE`, `PUBLIC_URL`, `OIDC_*`, `ADMIN_GROUPS`,
  `OPERATOR_GROUPS`) is ignored, and the start log warns once per variable and names the key that works.
- **An empty value counts as not set.** `KEY=` (which is what Unraid passes for an unfilled
  template field) means: use the default and lock nothing.
- Secrets can also be given as `<KEY>_FILE`, the path of a file that holds the value (Docker
  secrets). Setting both the variable and the `_FILE` variant is an error. A file that is empty
  or holds only a newline counts as not set, like an empty variable.
- Every value is trimmed of surrounding white space. Durations use Go syntax (`90s`, `5m`, `2h`).
  Lists are comma separated.

## Kinds

| Kind          | Meaning                                                                                                                                            |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- |
| **bootstrap** | Environment (or env file) only. Needed before the database exists, or must never be changeable from the web. Shown read-only on the settings page. |
| **lock**      | Optional. Left unset, the setting is edited on the System settings page. Set, the variable wins and the field is read-only.                        |
| **legacy**    | Imported into the database once, at the first start that still sees it, and ignored afterwards. Remove it; the settings page owns the setting.     |

**Issuer and client secret: both as variables, or neither.** `TASMOFLEET_OIDC_ISSUER` and
`TASMOFLEET_OIDC_CLIENT_SECRET` (or its `_FILE`) lock together, so that a secret fixed by the operator only
goes to the issuer fixed by the operator. Set only the secret and the issuer is locked to an empty value: an
issuer saved on the settings page is ignored, stored single sign-on is off, and the start log says so in one
warning that names `TASMOFLEET_OIDC_ISSUER` as missing. The start does not fail and local sign-in works.
Set only the issuer and the secret field is locked the same way; a client secret saved on the page is ignored.
The page names the variable that is missing next to the locked field and in "Stored values that are ignored".

New settings get a page field, not a variable.

## Variables

| Variable                                  | Kind      | Default                        | Secret        | Purpose                                                                                                                                                                                                                 |
| ----------------------------------------- | --------- | ------------------------------ | ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `TASMOFLEET_DATA_DIR`                     | bootstrap | `/data`                        | no            | Database, `secret.key`, firmware cache, backups, generated certificate. Back it up as a whole.                                                                                                                          |
| `TASMOFLEET_CONFIG_FILE`                  | bootstrap | `<DATA_DIR>/tasmofleet.env`    | no            | The env file to read. A missing default file is ignored; a missing explicit one is an error.                                                                                                                            |
| `TASMOFLEET_LISTEN`                       | bootstrap | `:8080`                        | no            | UI and API listener. One port in every mode; containers do not set it (see [TLS](#how-tls-is-chosen)). For installs outside a container.                                                                                |
| `TASMOFLEET_FIRMWARE_LISTEN`              | bootstrap | `:80`                          | no            | Device-facing firmware server (plain HTTP). Containers do not set it: map the host port instead.                                                                                                                        |
| `TASMOFLEET_PUBLIC_URL`                   | bootstrap |                                | no            | External URL of the UI, e.g. `https://tasmofleet.example.com`. Required for OIDC (redirect and logout target).                                                                                                          |
| `TASMOFLEET_BASE_PATH`                    | bootstrap |                                | no            | Static URL prefix, e.g. `/tasmofleet` (starts with `/`, no trailing `/`).                                                                                                                                               |
| `TASMOFLEET_TRUSTED_PROXIES`              | bootstrap |                                | no            | Comma separated CIDRs of the reverse proxy. Forwarded headers and header sign-in are trusted only from these peers. Also switches the listener to HTTP.                                                                 |
| `TASMOFLEET_INGRESS_LISTEN`               | bootstrap |                                | no            | Home Assistant ingress listener (plain HTTP), e.g. `:8099`. Empty: off; the Home Assistant profile sets `:8099`. Only `INGRESS_PEER` may connect; every request is signed in from the Supervisor's `X-Remote-User-*` headers, and only Home Assistant administrators get in. `BASE_PATH` does not apply to it (the base path is `X-Ingress-Path`). `LISTEN` never reads those headers.|
| `TASMOFLEET_INGRESS_PEER`                 | bootstrap | `172.30.32.2`                  | no            | The one address allowed to connect to `INGRESS_LISTEN`: the Supervisor's ingress proxy. Any other peer gets 403. One IP address, not a network.                                                                         |
| `TASMOFLEET_TLS_CERT_FILE`                | bootstrap |                                | no            | Certificate for the UI listener (with `TLS_KEY_FILE`, both or neither). Re-read on SIGHUP.                                                                                                                              |
| `TASMOFLEET_TLS_KEY_FILE`                 | bootstrap |                                | no            | Private key for `TLS_CERT_FILE`.                                                                                                                                                                                        |
| `TASMOFLEET_TLS_SANS`                     | bootstrap |                                | no            | Extra DNS names or IPs for the self-signed certificate (localhost, loopback, the hostname and the `PUBLIC_URL` host are always included).                                                                               |
| `TASMOFLEET_ALLOW_INSECURE_HTTP`          | bootstrap | `false`                        | no            | Plain HTTP without a reverse proxy. An explicit opt-in for a trusted LAN.                                                                                                                                               |
| `TASMOFLEET_LOG_FORMAT`                   | bootstrap | `json`                         | no            | `json` or `text`.                                                                                                                                                                                                       |
| `TASMOFLEET_LOG_LEVEL`                    | lock      | `info`                         | no            | `debug`, `info`, `warn` or `error`. Leave unset to change it live on the settings page.                                                                                                                                 |
| `TASMOFLEET_UI_MODE`                      | lock      | `full`                         | no            | `simple` or `full`. Simple hides Policy, GPIO templates, Locations, the firmware Builder, TasmoFleet backup, the Audit log and the Sign-in and Advanced settings tabs; every page and check works the same. Leave unset to switch it on the settings page (General, Mode).|
| `TASMOFLEET_AUTH_MODE`                    | lock      | `local`                        | no            | Primary sign-in: `local`, `oidc` or `header`.                                                                                                                                                                           |
| `TASMOFLEET_OIDC_ISSUER`                  | lock      |                                | no            | OIDC issuer URL, exactly as the provider publishes it (Authentik's ends with a slash, Keycloak's realm URL `https://host/realms/name` has none). Locks together with the client secret.                                                                                           |
| `TASMOFLEET_OIDC_CLIENT_ID`               | lock      |                                | no            | OIDC client id.                                                                                                                                                                                                         |
| `TASMOFLEET_OIDC_CLIENT_SECRET`           | lock      |                                | yes (`_FILE`) | OIDC client secret. Locks together with the issuer.                                                                                                                                                                     |
| `TASMOFLEET_OIDC_SCOPES`                  | lock      | `openid,profile,email`         | no            | Requested scopes (`offline_access` is always added, for the refresh token). Authentik puts `groups` into the profile scope; in Keycloak a Group Membership mapper on the client's own scope adds it (see [the Keycloak guide](../deploy/keycloak/README.md)).                                                                                                                                                       |
| `TASMOFLEET_OIDC_GROUPS_CLAIM`            | lock      | `groups`                       | no            | Claim that carries the groups.                                                                                                                                                                                          |
| `TASMOFLEET_OIDC_USERNAME_CLAIM`          | lock      | `preferred_username`           | no            | Claim used as the user name.                                                                                                                                                                                            |
| `TASMOFLEET_OIDC_NAME_CLAIM`              | lock      | `name`                         | no            | Claim with the full name, shown instead of the user name; users can override it on their Account page. |
| `TASMOFLEET_OIDC_DISPLAY_NAME`            | lock      | `Single sign-on`               | no            | Login button text: "Sign in with ...".                                                                                                                                                                                  |
| `TASMOFLEET_OIDC_POST_LOGOUT_URL`         | lock      | `PUBLIC_URL` plus base path    | no            | Where the identity provider sends the browser after sign-out.                                                                                                                                                           |
| `TASMOFLEET_ADMIN_GROUPS`                 | lock      |                                | no            | Comma separated groups that map to the admin role.                                                                                                                                                                      |
| `TASMOFLEET_OPERATOR_GROUPS`              | lock      |                                | no            | Comma separated groups that map to the operator role.                                                                                                                                                                   |
| `TASMOFLEET_HEADER_USER`                  | bootstrap | `X-authentik-username`         | no            | Header with the user name (`AUTH_MODE=header`).                                                                                                                                                                         |
| `TASMOFLEET_HEADER_NAME`                  | bootstrap | `X-authentik-name`             | no            | Header with the display name.                                                                                                                                                                                           |
| `TASMOFLEET_HEADER_EMAIL`                 | bootstrap | `X-authentik-email`            | no            | Header with the e-mail address.                                                                                                                                                                                         |
| `TASMOFLEET_HEADER_GROUPS`                | bootstrap | `X-authentik-groups`           | no            | Header with the groups.                                                                                                                                                                                                 |
| `TASMOFLEET_HEADER_GROUPS_SEPARATOR`      | bootstrap | `\|`                           | no            | Separator inside the groups header.                                                                                                                                                                                     |
| `TASMOFLEET_HEADER_LOGOUT_URL`            | bootstrap |                                | no            | Sign-out URL of the forward-auth outpost.                                                                                                                                                                               |
| `TASMOFLEET_LOCAL_LOGIN`                  | bootstrap | `true`                         | no            | Local accounts on the login page next to OIDC or header sign-in (always on in `local` mode). The break-glass access.                                                                                                    |
| `TASMOFLEET_SESSION_IDLE`                 | bootstrap | `2h`                           | no            | Idle time after which a session ends.                                                                                                                                                                                   |
| `TASMOFLEET_SESSION_MAX`                  | bootstrap | `12h`                          | no            | Maximum session age (not below `SESSION_IDLE`).                                                                                                                                                                         |
| `TASMOFLEET_OIDC_RECHECK`                 | bootstrap | `15m`                          | no            | How often the OIDC refresh token and the groups are re-evaluated.                                                                                                                                                       |
| `TASMOFLEET_INITIAL_ADMIN_PASSWORD`       | bootstrap |                                | yes (`_FILE`) | Password of the first local admin on a fresh install (changed at the first sign-in). Empty: a random one is written to `initial-admin-password` in the data directory. Either way a one-time setup link is printed to the log until the admin has a password. |
| `TASMOFLEET_DECODER_PATH`                 | bootstrap | `/usr/local/bin/decode-config` | no            | decode-config binary for decoded backups. A file `decode-config` in the data folder is used instead of it ([your own backup decoder](installation.md#your-own-backup-decoder)). Empty disables decoding.                                                                                                                                                      |
| `TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE`   | bootstrap |                                | no            | Replaces all firmware sources with one upstream URL. Tests and development only.                                                                                                                                        |
| `TASMOFLEET_METRICS_TOKEN`                | lock      |                                | yes (`_FILE`) | Bearer token for `/metrics`. Leave unset to set it on the settings page (System, Settings, General, Prometheus metrics); a value here locks the field. Without any token only local scrapes are answered. See [metrics](metrics.md).                  |
| `TASMOFLEET_DEVICE_NETWORKS`              | legacy    |                                | no            | CIDRs devices may live in. Set on the settings page; no device is contacted until set.                                                                                                                                  |
| `TASMOFLEET_FIRMWARE_BASE_URL`            | legacy    |                                | no            | URL devices use to fetch firmware, e.g. `http://192.168.1.10`. Required for updates; bulk backup, commands and Make compliant work without it.                                                                      |
| `TASMOFLEET_FIRMWARE_SOURCES`             | legacy    | `github,ota.tasmota.com`       | no            | Firmware sources to cross-check.                                                                                                                                                                                        |
| `TASMOFLEET_FIRMWARE_ALLOW_SINGLE_SOURCE` | legacy    | `false`                        | no            | Accept files only one source offers.                                                                                                                                                                                    |
| `TASMOFLEET_FIRMWARE_REFRESH_INTERVAL`    | legacy    | `6h`                           | no            | Background refresh of the upstream index (`0` = only at start).                                                                                                                                                         |
| `TASMOFLEET_FIRMWARE_KEEP_RELEASES`       | legacy    | `3`                            | no            | Cached releases kept; older ones are deleted after an index refresh and once a day, except files a queued or running update needs and uploads (`0` = never delete). Applies at once.                                  |
| `TASMOFLEET_BUILDER_URL`                  | legacy    |                                | no            | Address of the optional firmware builder, `https://`, or `http://` only to a local builder (a single name such as `tasmofleet-builder`, `localhost`, or a loopback, private or link-local IP address such as `http://192.168.1.20:8095`); any other host, a name with a dot included, needs `https://` through a TLS proxy. Empty = off, TasmoFleet works as without it. Changing it needs a step-up and the token entered again. Applies at once. |
| `TASMOFLEET_BUILDER_TOKEN`                | legacy    |                                | yes (`_FILE`) | Bearer token of the firmware builder (the builder's own `TASMOFLEET_BUILDER_TOKEN`). Write-only, bound to the address it was entered for. Applies at once.                                                            |
| `TASMOFLEET_MQTT_URL`                     | legacy    |                                | no            | Broker URL such as `tcp://host:1883`. Empty disables MQTT.                                                                                                                                                              |
| `TASMOFLEET_MQTT_USER`                    | legacy    |                                | no            | MQTT user.                                                                                                                                                                                                              |
| `TASMOFLEET_MQTT_PASSWORD`                | legacy    |                                | yes (`_FILE`) | MQTT password.                                                                                                                                                                                                          |
| `TASMOFLEET_MQTT_CA`                      | lock      |                                | no            | CA certificates (PEM) for an `ssl://` broker with your own CA. Unset: paste it on the settings page; a value here locks the field. A single-line env file cannot hold it; a multi-line variable can.                    |
| `TASMOFLEET_MQTT_FULLTOPIC`               | legacy    | `%prefix%/%topic%/`            | no            | Tasmota FullTopic pattern.                                                                                                                                                                                              |
| `TASMOFLEET_MQTT_ACL_WARNING_HIDDEN`      | legacy    |                                | no            | Set by the checkbox "Hide the broker ACL warning" on System, MQTT: the broker (host:port and user) whose broker ACL warning stays hidden. A change of host, port or user brings the warning back. It was `MQTT_ACL_CONFIRMED` until 0.41. |
| `TASMOFLEET_MQTT_PASSWORD_FROM_BACKUPS`   | legacy    | `true`                         | no            | Take each device's MqttPassword from its newest decoded backup (#609); set on System, MQTT. Off: nothing more is learned; learned passwords stay.                                   |
| `TASMOFLEET_DEVICE_DEFAULT_PASSWORD`      | legacy    |                                | yes (`_FILE`) | The fleet's usual Tasmota web password; prefills the add-device forms.                                                                                                                                                  |
| `TASMOFLEET_TELEPERIOD`                   | legacy    | `300s`                         | no            | TelePeriod expected from devices.                                                                                                                                                                                       |
| `TASMOFLEET_POLL_INTERVAL`                | legacy    | `5m`                           | no            | HTTP poll interval for devices without MQTT.                                                                                                                                                                            |
| `TASMOFLEET_OTA_PARALLEL`                 | legacy    | `2`                            | no            | Devices updated at the same time. An update waiting for its scheduled start takes no slot until it starts.                                                                                                                                                                                       |
| `TASMOFLEET_OTA_RESTORE_OTAURL`           | legacy    | `true`                         | no            | Restore the device's OtaUrl after an update: after success, and after a failed download update once the device is back on its own full image (#1546).                                                                         |
| `TASMOFLEET_CR_WARN_PERCENT`              | legacy    | `90`                           | no            | A device's Identity card warns when its settings text area (StatusFWR CR) is fuller than this percentage, 50 to 100.                                                                                                    |
| `TASMOFLEET_BACKUP_KEEP`                  | legacy    | `10`                           | no            | Backups kept per device.                                                                                                                                                                                                |
| `TASMOFLEET_BACKUP_MAX_AGE`               | legacy    | `720h`                         | no            | Backups younger than this are never pruned.                                                                                                                                                                             |
| `TASMOFLEET_BACKUP_DAYS`                  | legacy    |                                | no            | Weekdays of the scheduled device backup, comma separated: `mon,tue,wed,thu,fri,sat,sun`. Empty = manual only. Set on Devices, Device backups.                                                                                  |
| `TASMOFLEET_BACKUP_TIME`                  | legacy    | `03:00`                        | no            | Time of day (`HH:MM`) of the scheduled device backup, on the container clock (`TZ`). A run missed while TasmoFleet was down starts late within 60 minutes, else it is skipped and a notification is sent. A run never starts at TasmoFleet start or when the schedule is saved, nor when `TZ` changed (see [Time zone](#time-zone)). |
| `TASMOFLEET_SNAPSHOT_DAYS`                | legacy    |                                | no            | Weekdays of the scheduled snapshots of the TasmoFleet database into `<data dir>/snapshots` (`tasmofleet-YYYYMMDD-HHMMZ.db`, UTC regardless of `TZ`, see [Time zone](#time-zone)), comma separated: `mon,tue,wed,thu,fri,sat,sun`. Empty = off. System, TasmoFleet backup. |
| `TASMOFLEET_SNAPSHOT_TIME`                | legacy    | `03:00`                        | no            | Time of day (`HH:MM`) of the scheduled snapshot, on the container clock (`TZ`). A snapshot missed while TasmoFleet was down is taken late within 60 minutes, else it is skipped and a notification is sent. A snapshot is never taken at TasmoFleet start or when the schedule is saved, nor when `TZ` changed (see [Time zone](#time-zone)). |
| `TASMOFLEET_SNAPSHOT_KEEP`                | legacy    | `7`                            | no            | Scheduled snapshots kept; the oldest are deleted first. Download and restore: [Backing up TasmoFleet](backing-up.md). |
| `TASMOFLEET_DISCOVERY_MQTT`               | legacy    | `true`                         | no            | Listen for Tasmota discovery messages (needs MQTT).                                                                                                                                                                     |
| `TASMOFLEET_DISCOVERY_SCAN`               | legacy    | `false`                        | no            | Scheduled network scan.                                                                                                                                                                                                 |
| `TASMOFLEET_DISCOVERY_SCAN_INTERVAL`      | legacy    | `24h`                          | no            | Scan interval.                                                                                                                                                                                                          |
| `TASMOFLEET_DISCOVERY_SCAN_CIDRS`         | legacy    |                                | no            | Ranges to scan (inside `DEVICE_NETWORKS`, each at most a /22, at most 1024 addresses in all).                                                                                                                                                               |
| `TASMOFLEET_POLICY_LIVE_INTERVAL`         | legacy    | `1h`                           | no            | Background reads for the policy view (`0` = off).                                                                                                                                                                       |
| `TASMOFLEET_POLICY_RULES`                 | legacy    |                                | no            | Policy rules as inline JSON or a file path. Imported once as the managed rules; format: [Policy rules file](#policy-rules-file).                                                                                        |
| `TASMOFLEET_METRICS_ENABLED`              | legacy    | `true`                         | no            | Master switch for `/metrics` (off: 404).                                                                                                                                                                                |
| `TASMOFLEET_METRICS_DEVICE_LABELS`        | legacy    | `false`                        | no            | Device names in metric labels.                                                                                                                                                                                          |
| `TASMOFLEET_AUDIT_RETENTION`              | legacy    | `8760h`                        | no            | How long the audit log is kept.                                                                                                                                                                                         |
| `TASMOFLEET_NOTIFY_UPDATE`                | legacy    | `true`                         | no            | Notify when an update has finished, and when a scheduled update was not started because TasmoFleet was down past its start (Settings, Notifications).                                                                                                                                               |
| `TASMOFLEET_NOTIFY_UPDATE_WHEN`           | legacy    | `any`                          | no            | `any` or `problems` (failed or partial updates, and scheduled updates that were not started).                                                                                                                                                              |
| `TASMOFLEET_NOTIFY_BACKUP`                | legacy    | `true`                         | no            | Notify when a scheduled device backup run had failures.                                                                                                                                                                 |
| `TASMOFLEET_NOTIFY_SNAPSHOT`              | legacy    | `true`                         | no            | Notify when a scheduled database snapshot failed.                                                                                                                                                                       |
| `TASMOFLEET_NOTIFY_WEBHOOK`               | legacy    | `false`                        | no            | Send notifications to a webhook.                                                                                                                                                                                        |
| `TASMOFLEET_NOTIFY_WEBHOOK_FORMAT`        | legacy    | `json`                         | no            | `json`, `homeassistant` (the same JSON body), `ntfy` (plain text to the topic address; `Title`, `Click`, `X-Priority` headers) or `gotify` (JSON for `POST /message`; put the app token in a secret header `X-Gotify-Key`).                                                                                                                               |
| `TASMOFLEET_NOTIFY_WEBHOOK_URL`           | legacy    |                                | no            | `http://` or `https://` address that receives the POST.                                                                                                                                                                 |
| `TASMOFLEET_NOTIFY_WEBHOOK_AUTH`          | legacy    | `none`                         | no            | `none` or `header` (one secret header).                                                                                                                                                                                 |
| `TASMOFLEET_NOTIFY_WEBHOOK_HEADER`        | legacy    | `Authorization`                | no            | Name of the secret header.                                                                                                                                                                                              |
| `TASMOFLEET_NOTIFY_WEBHOOK_SECRET`        | legacy    |                                | yes (`_FILE`) | Value of the secret header. Write-only.                                                                                                                                                                                 |
| `TASMOFLEET_NOTIFY_SMTP`                  | legacy    | `false`                        | no            | Send notifications by e-mail.                                                                                                                                                                                           |
| `TASMOFLEET_NOTIFY_SMTP_HOST`             | legacy    |                                | no            | SMTP server host name.                                                                                                                                                                                                  |
| `TASMOFLEET_NOTIFY_SMTP_PORT`             | legacy    | `587`                          | no            | SMTP server port.                                                                                                                                                                                                       |
| `TASMOFLEET_NOTIFY_SMTP_SECURITY`         | legacy    | `starttls`                     | no            | `starttls`, `tls` (implicit TLS) or `none`.                                                                                                                                                                             |
| `TASMOFLEET_NOTIFY_SMTP_USER`             | legacy    |                                | no            | SMTP user; empty if the server needs no login.                                                                                                                                                                          |
| `TASMOFLEET_NOTIFY_SMTP_PASSWORD`         | legacy    |                                | yes (`_FILE`) | SMTP password. Write-only.                                                                                                                                                                                              |
| `TASMOFLEET_NOTIFY_SMTP_FROM`             | legacy    |                                | no            | Sender address, e.g. `TasmoFleet <tasmofleet@example.com>`.                                                                                                                                                             |
| `TASMOFLEET_NOTIFY_SMTP_TO`               | legacy    |                                | no            | Recipient addresses, comma separated.                                                                                                                                                                                   |

Not prefixed with `TASMOFLEET_`: `TZ`, see [Time zone](#time-zone).

## Policy rules file

`TASMOFLEET_POLICY_RULES` (inline JSON or a file path), the file the Policy page exports and the file `settings import` reads are one format: a JSON array of rules, in the order of their precedence. A rule says what the page says: `level` is `required` or `advisory`, and `expected` is the value the setting should have.

```json
[
  {
    "name": "Flash wear",
    "command": "SaveData",
    "expected": "0",
    "level": "required",
    "families": ["esp32*"],
    "except": ["lamp"],
    "note": "Keeps flash writes low"
  },
  { "command": "SetOption0", "expected": "1", "level": "advisory", "tags": ["kitchen"] }
]
```

Rules stored by `tasmofleet settings import` while the server runs apply at its next check (the next Run now, page view or background read), without a restart. Files written before 0.46.1 keep working: `severity` (`warn` is Required, `info` is Advisory) and `want` are read as `level` and `expected`. A rule that gives both spellings with different values (`"level": "advisory"` and `"severity": "warn"`) is refused, naming the rule, rather than taking one of them. Rules saved in TasmoFleet keep their stored form; only the file changed. A file exported by 0.46.1 or later cannot be imported by 0.46.0 or older, which only know `severity` and `want`.

## How TLS is chosen

The UI listens on **container port 8080 in every mode**. Whether that port speaks TLS or plain
HTTP is decided by the mode, never by the port or a variable:

| Set                                | Result                                                         |
| ---------------------------------- | -------------------------------------------------------------- |
| nothing (a fresh install)          | TLS with a self-signed certificate (kept in `<DATA_DIR>/tls`)  |
| `TRUSTED_PROXIES`                  | plain HTTP, the reverse proxy terminates TLS                   |
| `TLS_CERT_FILE` and `TLS_KEY_FILE` | TLS with that certificate (it wins over trusted proxies)       |
| `ALLOW_INSECURE_HTTP=true`         | plain HTTP without a proxy (explicit opt-in for a trusted LAN) |

Switching between TLS and plain HTTP means adding or removing "Trusted proxies" (or a
certificate). The port mapping never changes. These stay environment settings on purpose: TLS has
to be decided before the first request, before any sign-in.

`TASMOFLEET_LISTEN` is still read, for installs outside a container and for containers saved
with an explicit value (a saved `:8443` keeps working). New container setups leave it out.

## Home Assistant app

Inside a Home Assistant app (the Supervisor sets `SUPERVISOR_TOKEN`) TasmoFleet runs in the *Home
Assistant profile*; without that variable nothing below applies and Docker, Compose and Unraid
installs behave as described above.

- The Supervisor writes the options of the app page to `/data/options.json`. That path is fixed, it does not follow `TASMOFLEET_DATA_DIR`.
  The file must exist and may contain only the options below; a missing, malformed or unknown
  entry stops the start with an error that names the file. An unset, empty or `null` option counts as
  not set.
- Order of precedence: environment variable, then the env file, then the app option, then the profile
  default.
- Profile defaults: `TASMOFLEET_LISTEN=:8080`,
  `TASMOFLEET_FIRMWARE_LISTEN=:80` (the container ports the app maps), `TASMOFLEET_INGRESS_LISTEN=:8099`
  (the app's ingress port: the Home Assistant sidebar) and `TASMOFLEET_LOG_FORMAT=text`
  (the app's Log tab shows plain text).
- Ingress sign-in: the ingress listener accepts connections from `TASMOFLEET_INGRESS_PEER` only and signs
  every request in from the Supervisor's `X-Remote-User-Id`, `X-Remote-User-Display-Name` and
  `X-Remote-User-Groups` headers (Supervisor 2026.10.4 or later; an older Supervisor forwards a groups header
  the client sent, so TasmoFleet asks the Supervisor for its version and lets nobody in through the sidebar
  when it is older or does not answer; a listener you switch on yourself with `TASMOFLEET_INGRESS_LISTEN` outside a
  Home Assistant app has no such check). Only Home Assistant administrators (group
  `system-admin`) get in, as TasmoFleet admins with the subject `ha:<user id>`; every other user gets a page
  that says so. There is no sign-in page, session or cookie on this listener. The direct listener keeps its
  own sign-in (`TASMOFLEET_AUTH_MODE`) and ignores these headers.
- Options are bootstrap settings only. Everything else is set on the System settings page.

| Option                   | Sets                                | Purpose                                                                  |
| ------------------------ | ----------------------------------- | ------------------------------------------------------------------------ |
| `initial_admin_password` | `TASMOFLEET_INITIAL_ADMIN_PASSWORD` | Password of the first local admin on a fresh install. Optional, a secret. |

## Removed variables

| Variable                                                                                                       | Since | What happens                                                                                                                                                |
| -------------------------------------------------------------------------------------------------------------- | ----- | ----------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `TASMOFLEET_MQTT_ACL_CONFIRMED` | 0.41  | Ignored, with a warning at start. The checkbox on System, MQTT is "Hide the broker ACL warning" and its setting is `MQTT_ACL_WARNING_HIDDEN`, written by the checkbox. A value stored in the database was carried over, still bound to its broker. Delete the variable. |
| `TASMOFLEET_BACKUP_INTERVAL`                                                                                   | 0.33  | Ignored, with a warning at start. Device backups run on chosen weekdays at a time of day (`BACKUP_DAYS`, `BACKUP_TIME`, set on Devices, Device backups). A stored interval became every day at 03:00; no interval stayed manual only. Delete the variable. |
| `TASMOFLEET_SNAPSHOT_INTERVAL`                                                                                 | 0.34  | Ignored, with a warning at start. Database snapshots are taken on chosen weekdays at a time of day (`SNAPSHOT_DAYS`, `SNAPSHOT_TIME`, set on System, TasmoFleet backup). A stored interval became every day at 03:00; no interval stayed off. Delete the variable. |
| `TASMOFLEET_TLS_SELF_SIGNED`                                                                                   | 0.17  | Ignored, with a warning at start. The self-signed certificate is the mode when no certificate, proxy or insecure opt-in is configured. Delete the variable. |
| `TASMOFLEET_ADMIN_LISTEN`, `_ADMIN_NETWORKS`, `_ADMIN_TLS_CERT_FILE`, `_ADMIN_TLS_KEY_FILE`, `_ADMIN_TLS_SANS` | 0.4   | Ignored, with a warning at start. The direct admin listener is gone; use a local admin on the login page and `tasmofleet user passwd`.                      |

## Time zone

`TZ` (for example `Europe/Berlin`) sets the container's time zone. It works the same for
`docker run`, Compose and Unraid (Unraid sets it on its own). Without it the container runs in UTC.

- **It changes**: log timestamps, the no-JavaScript fallback text of absolute times, the
  relative texts ("Today 09:41", "Yesterday ...") and plain sentences such as restore banners.
- **It does not change**: absolute times in the UI are shown in the browser's time zone.
- **It does not change**: the times in the names of scheduled snapshots. They are always UTC, which the trailing `Z`
  marks, so the names stay unique and in order when the clocks change in autumn: `tasmofleet-20261106-0800Z.db` was
  taken at 09:00 in Central European Time (10:00 in summer time). `SNAPSHOT_TIME` itself is on the container clock;
  the list on System, TasmoFleet backup shows each snapshot on your browser's clock.
- **Changing it moves the time of day**: `BACKUP_TIME` and `SNAPSHOT_TIME` are read on the container clock, so
  `03:00` is another moment after a change of `TZ` (02:00 UTC in Central European winter time, 03:00 UTC without
  `TZ`). TasmoFleet remembers the clock it read its schedules on and treats a change like saving the schedule: the
  first start under the new clock starts no run, skips nothing and sends no "missed" notification, and the next run
  is the next `03:00` on the new clock. Without this a recreated container would report today's run as missed
  and could repeat it (#884). Winter and summer time are not a change.

```sh
docker run -d --name tasmofleet -p 8443:8080 -p 80:80 -e TZ=Europe/Berlin -v tasmofleet-data:/data ghcr.io/hellwand/tasmofleet:latest
```

The same image is also on Docker Hub as `nofuturekid/tasmofleet`. It is published for linux/amd64 and linux/arm64; both include the backup decoder (see [Images and architectures](installation.md#images-and-architectures)).

See also the example env file [deploy/unraid/tasmofleet.env.example](../deploy/unraid/tasmofleet.env.example).
