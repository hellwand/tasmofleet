---
section: Changed
user: The Backups tab says which backups can be compared.
---
A backup that cannot be compared says why on its row before anything is ticked ("Can’t be compared: newer than the decoder", or that the decoder could not read it, or that it has no decoded copy; where no backup of the device can be compared, the reason is in its Details fold instead). Its box stays enabled, because Delete selected uses the same boxes and devices on development firmware pile up exactly these backups; while such a backup is ticked, Compare is off and the selection bar says why. Comparing two backups that cannot be compared used to end on a page about the decoder; when the decoder is older than the firmware, that page now names both versions (#1125)
