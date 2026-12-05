---
section: Fixed
user: The builder address info names every allowed plain http:// form, and Changes since skips an unreadable device version
---
The info text of the firmware builder address on System > Settings > Advanced now names both forms that may use plain http://: a Docker service name such as http://tasmofleet-builder:8095 and a private IP address such as http://192.168.1.20:8095; any other host still needs https:// through a TLS proxy. "Changes since" on the firmware and release pages no longer starts at a device version that cannot be read (such as a custom build's text): it starts at the oldest readable version, as the device list does, instead of listing every release in the feed (#1545)
