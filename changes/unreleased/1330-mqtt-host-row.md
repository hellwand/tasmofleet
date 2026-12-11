---
section: Added
user: The device page shows which MQTT broker host a device reports to, and flags it when it is not TasmoFleet's.
---
The Identity card has an MQTT host row (`host:port`, port 0 shown as 1883) and a neutral "Differs from broker host" badge when the host shares no name or address with the broker host configured in TasmoFleet; the 1883 and 8883 ports of one broker count as the same. The flag compares with the configured broker host alone, not with the aliases heard on the broker (#597), and it stays off while MQTT is off. Known limit: every device is flagged whenever the MQTT_URL host shares no address with the host the devices use (loopback or co-located brokers, container or add-on service names, the devenv itself) (#1330, thanks @Noschvie)
