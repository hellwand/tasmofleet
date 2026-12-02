---
section: Fixed
---
The check that hears every device on an MQTT topic no longer misses a second device when many other messages arrive on the topic at the same time: when it had to drop messages it now learns nothing (the topic stays marked, a restore over MQTT is refused) instead of reporting the device alone on its topic (#1407)
