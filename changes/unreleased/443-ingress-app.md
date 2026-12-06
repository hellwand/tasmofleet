---
section: Added
user: The Home Assistant app opens from the Home Assistant sidebar, for Home Assistant administrators only (experimental, not published yet)
---
Home Assistant app: `config.yaml` now turns on ingress (the sidebar entry "TasmoFleet", port 8099, administrators only through `panel_admin`) and the watchdog asks `/healthz` of the ingress listener. The direct web interface port `8080` is no longer published by default; turn it on in the app's Network tab to sign in with a local TasmoFleet account (the firmware server port stays mapped to 8081). The app needs Home Assistant Supervisor 2026.10.4 or later; the app's documentation says how to open the direct port and what is still manual. The Supervisor test in the nightly run now also covers the ingress path (an administrator gets in, a non-administrator is refused by the Supervisor) and the direct port opt-in (#443)
