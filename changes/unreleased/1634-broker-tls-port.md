---
section: Fixed
---
A device on the broker's plain listener (port 1883) now counts as on TasmoFleet's broker from its first probe when TasmoFleet connects to the same broker over TLS on port 8883, and the other way round; before, it was shown as "Other broker" until its first message arrived on TasmoFleet's broker (#1634)
