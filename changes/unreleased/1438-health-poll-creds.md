---
section: Fixed
---
The health poll, and the HTTP check before a change of a device's MQTT connection or a backup only MQTT can carry, no longer send the stored web password to a host at the device's address that asks for none: they ask without it first and send it only after the host demands a password (#1438)
