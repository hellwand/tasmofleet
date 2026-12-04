---
section: Fixed
---
A firmware version with a field too large to read (such as 17.0.0.99999999999999999999) is no longer compared by its readable part or as the oldest version: the decoder check keeps only the raw dump, a restore or Replace device refuses it as an unknown version, and the firmware page offers no update to such a device (#1054)
