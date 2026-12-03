---
section: Changed
---
The ten-minute retries over MQTT after another device answered at a stored device's address now end 24 hours after the refusal that started them, instead of asking a silent topic for as long as TasmoFleet runs; afterwards only the regular daily identity read asks the device, and a later refusal opens no new retries until an identity read works (#1491, thanks @Noschvie)
