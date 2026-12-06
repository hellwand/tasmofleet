---
section: Fixed
user: The Last restart column and its "N min ago" text no longer jump back and forth between two readings of a device that did not restart
---
The restart instant of a device is now kept by the health tracker: it is taken from the first uptime reading (the reading time minus the uptime) and replaced only when the uptime fell by more than 30 s or the new estimate is more than 45 s away, so a one-second rounding, an HTTP poll and an MQTT STATE arriving out of order, or any other message of the device (which moved the last-seen time the column used to count from) no longer move it or flip the sort order; the restart row stored for an uptime drop now carries the instant of the reading instead of the later time of the Status 1 answer (#1601)
