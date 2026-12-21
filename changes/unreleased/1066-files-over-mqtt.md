---
section: Added
user: A restore over MQTT also writes the device's files over MQTT when its Tasmota was built with USE_UFILESYS_MQTT, so a device without a reachable web page gets its files back too.
---

A restore over MQTT writes the files of the backup with `FileUpload` Type 8 when the firmware was built with `USE_UFILESYS_MQTT` and no SD card is mounted; stock firmware gets them over HTTP as before. The confirmation page and the result name the way. A restore over MQTT also no longer waits for a timeout when the device's HTTP is already known to fail (#1066)
