---
section: Changed
user: An available firmware update no longer turns a location to Warning, and its tile says what is wrong.
---
The tile names each reason, for example "2 differ from policy · 5 updates available", and opens the device list filtered to the devices it counts. The list shows the reasons as badges, now also "Off location" and "Backup failed". `tasmofleet_status`, `tasmofleet_location_status` and `tasmofleet_location_devices` follow the same rule (#1768, thanks @Noschvie)
