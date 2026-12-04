---
section: Added
user: An optional builder service compiles Tasmota firmware with PlatformIO; TasmoFleet starts using it in a later step.
---
Firmware builder, first part: `tasmofleet-builder`, an optional service that builds one Tasmota release tag and PlatformIO env at a time with a profile's `user_config_override.h`, `platformio_tasmota_cenv.ini` and local CA headers, behind an HTTP API that needs a bearer token of at least 32 characters (`TASMOFLEET_BUILDER_TOKEN`; `_LISTEN`, `_JOBS`, `_TIMEOUT`). It hands out only the OTA image (`<env>.bin.gz` or `<env>.bin`, never a factory or safeboot image), kills the whole build on cancel or timeout and removes the profile files when a build ends. Profile code runs inside the builder; what that means is in `docs/security/firmware-builder.md` (#896, thanks @Noschvie)
