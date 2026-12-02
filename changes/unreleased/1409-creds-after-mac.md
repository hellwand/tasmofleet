---
section: Fixed
---
The identity check of the background reads (network facts, broker, Settings and policy values) no longer sends a device's stored web password to whatever host answers at its address before the MAC is compared: it asks without the password first, as the identity probe does, and sends it only to a host that demands it; a device that answers without a password also gets none on the Wi-Fi read (Status 11) of the network facts that follows (#1409)
