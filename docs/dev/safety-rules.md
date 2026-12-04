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
   principals have no step-up and only view. Operators can never create accounts or raise
   roles. Listing needs no step-up, every change does.
6. Forwarded headers are trusted only from `TRUSTED_PROXIES` (checked on `RemoteAddr`).
