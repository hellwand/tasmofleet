---
section: Fixed
---
The strict variant of the broker ACL guide no longer lets a device login write every device's discovery message and no longer drops a device's answer to a command sent to its fallback topic: each device block now names its own MAC (`tasmota/discovery/<MAC>/#`) and its fallback topic in both directions (`cmnd/<MqttClient>_fb/` in, `stat/<MqttClient>_fb/` out); the guide's claim that Mosquitto cannot tie a MAC to a login was wrong (#1607, thanks @Noschvie)
