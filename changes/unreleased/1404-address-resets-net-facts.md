---
section: Fixed
user: Changing a device's address no longer leaves the network facts of the old address in the device page.
---
Changing a device's address or port (the Edit form, Discovery's address change, Replace device) makes its network facts (IP, gateway, Wi-Fi) count as unknown until the background reader has read them again at the new address (until then the Overview shows no IP or gateway from an older backup either); before, the device header compared the new address with facts read at the old one. The "The device reports ..." note therefore states the direction (the device reports one address, TasmoFleet uses the other) and links admins to "Change the address". Devices whose address was changed before this release keep their facts until the next read (#1404)
