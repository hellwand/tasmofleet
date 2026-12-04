---
section: Changed
---
One Tasmota version order behind the update decision, the firmware list, the decoder check, the command catalogues and the file backup; in the firmware list a pre-release such as 16.0.0-rc1 now sorts before 16.0.0. Upstream releases carry no pre-release, so nothing changes today. A firmware version with a field too large to read is no longer taken as the oldest version: the decoder check keeps only the raw dump, a restore or Replace device refuses it as an unknown version, and the firmware page offers no update to such a device (#1054)
