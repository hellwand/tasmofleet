# Safety rules that must never regress

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

1. `fwselect.Guard` runs immediately before every `OtaUrl` and `Upgrade`. It refuses on
   unknown hardware, chip-family mismatch (device vs artifact header vs file name), safeboot
   images, variant changes without explicit user choice, a release after 16.0.0 for a device
   below 10.0.0.3, and a release after 8.5.1 for a device below 8.1.0 (settings migration, #892).
   Never bypass it, never "guess".
   Guard covers what TasmoFleet sends on its own (update jobs, restore, Make compliant). The one
   exception is `restore_ota_url`, which writes the device's own OtaUrl from before the job back, never a firmware
   URL: Guard checks a TasmoFleet artifact and has nothing to check there. After a failed update (#1546) it writes
   only after a fresh identity read shows the same hardware on a full image (never minimal or safeboot). An
   `Upgrade`/`OtaUrl` typed in the console or sent as a bulk command is the person's
   responsibility after the confirmation (`cmdpolicy.whyFirmware`); the one hard rule there is
   that it is refused while a TasmoFleet update job holds the device (`cmdpolicy.StartsFirmware`).
2. `Status 0` is never sent by automated code (heap bursts corrupt ESP8266 replies). Use
   individual `Status N` queries, one at a time per device.
3. `Upgrade 1` is never retried blindly. After a lost response the engine probes first.
4. Device credentials never reach the browser, logs, errors or audit details.
5. Local accounts are managed by the CLI or by admins in the UI (`/users`) with step-up: the
   current password for local admins, the IdP re-authentication for OIDC admins. Header
   principals and Home Assistant admins (ingress) have no step-up and only view. Operators can never
   create accounts or raise roles. Listing needs no step-up, every change does.
6. Forwarded headers are trusted only from `TRUSTED_PROXIES` (checked on `RemoteAddr`). The one
   other source is the Home Assistant ingress listener (`INGRESS_LISTEN`, #443): it answers only
   `INGRESS_PEER` (checked on `RemoteAddr`, 403 for every other peer), takes `X-Ingress-Path` and the
   Supervisor's `X-Remote-User-*` identity from that peer alone, and admits only Home Assistant
   administrators (`system-admin`). The direct listener never reads `X-Remote-User-*`, and the ingress
   code is never mounted on it. On the ingress listener nothing else signs a request in: no session
   cookie, no pre-session login cookie, no header-mode identity, not even on the anonymous paths. An
   ingress event stream ends at every re-check (`auth.ErrIngressRecheck`) and reconnects through the
   Supervisor, because its headers cannot change while it is open; the same holds for a header principal
   from `TRUSTED_PROXIES`, whose stream ends at every re-check (`auth.ErrHeaderRecheck`, #1599) and
   reconnects through the proxy, which checks the user again. The Supervisor caches each Home
   Assistant user record until the panel is opened again or it restarts (Supervisor 2026.12.0, its
   `Ingress.users` cache), so that is when a demotion in Home Assistant takes effect. "Only
   administrators" holds only behind Supervisor 2026.10.4 or later, which strips a client's copy of
   `X-Remote-User-Groups` and sets its own. An older Supervisor forwards that header as the client sent
   it, and before 2026.10.2 it has no `panel_admin` check either, so a non-admin Home Assistant user can
   claim `system-admin`. So inside a Home Assistant app the ingress listener asks the Supervisor for its
   version (`internal/hassupervisor`, `auth.Options.IngressGate`) and answers every user with 503 until it
   is 2026.10.4 or later; a version it cannot get or read counts as too old. Only the anonymous paths
   (health checks, static files) stay open.

`internal/builder` is in `SAFETY` (#895, #896) because it carries secrets and makes firmware (rules 1 and 4). Build
profiles, with their Wi-Fi and MQTT passwords, and the builder token go only to `BUILDER_URL`, which an admin sets
with step-up; the connection rules are in [architecture.md](architecture.md) (outbound HTTP) and the package doc of
`internal/builder`. A built image enters only through `firmware.Custom.AddCustom`, which refuses an image for another
chip family than the profile's, and from there it passes `fwselect.Guard` like an upload (rule 1).
