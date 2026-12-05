---
section: Fixed
user: Checking for new releases on the Firmware page now also starts the rebuild of build profiles that follow Tasmota releases.
---
Firmware builder: the manual "Check for new releases now" refreshed the release index but did not run the follow-releases check, so a profile with "Rebuild for each new Tasmota release" on was only rebuilt after the next background refresh (up to `FIRMWARE_REFRESH_INTERVAL`) or the end of another build. A successful manual check now runs the same check as the background refresh, in the background so the page answers at once; a failed check starts nothing. A click and a background refresh at the same time start one build between them. The firmware builder guide (`docs/firmware-builder.md`) lists which triggers start a rebuild (#1585)
