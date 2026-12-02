---
section: Fixed
user: A change sent over HTTP now goes only to the device it is meant for
---
A write over HTTP (a Settings save, a console command, Make compliant, a GPIO template job, a power switch over HTTP) first asks the host at the device's address for its MAC, without the web password first, and is not sent when that host reports another MAC or none, or when no MAC is stored for the device; the page says why, and Refresh identity stores a missing MAC. Writes over MQTT, reads and backups are unchanged; firmware updates and the recovery commands of a device on minimal or safeboot firmware (Restart, OtaUrl, Upgrade, Upload, SerialLog, one at a time) go without that check, and without the web password unless the host at the address asks for one (#1395)
