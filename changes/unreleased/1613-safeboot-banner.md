---
section: Fixed
user: The safeboot banner on the device overview no longer says that only an upload or an update leaves safeboot; it names Restart in the device's own web UI as the way back that needs no upload, if the normal firmware is intact
---
The Overview banner of a device on safeboot firmware claimed that a plain restart always starts safeboot again and that only a firmware upload or an update brings the normal firmware back. In Tasmota 16.0.0 Restart in the device's own web UI switches back to the normal firmware if it is intact (it prepares the boot partition before restarting; ESP-IDF refuses an invalid image and safeboot starts again), while the TasmoFleet Restart (`Restart 1`) changes no partition and does start safeboot again. The banner, its code comment, the design spec and the research note now say so; the minimal-firmware banner is unchanged (#1613)
