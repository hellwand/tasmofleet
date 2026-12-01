---
section: Fixed
user: A device that TasmoFleet reaches only over MQTT can take its New address, after you confirm it.
---
Discovered, New address: Apply no longer fails for a device that TasmoFleet cannot reach over HTTP at the new address. It asks the device for its MAC and addresses on its MQTT topic and then asks you, with or without a stored web password: "Apply" when the device proved itself over MQTT, "Apply without proof" when it did not. The question says what was found at the address and what goes there later. Nothing is applied without your confirmation, the audit marks such a move `mac_unverified`, and another MAC at the address, another device on the topic or another address reported over MQTT refuses it, with a link to the device's Edit page. "Last seen" of a New address row shows when the device was last heard, not when the proposal was made (#1338, thanks @Noschvie)
