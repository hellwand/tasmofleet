---
section: Fixed
user: Devices added by a name with a domain or on a port other than 80 keep their HTTP API with the next Tasmota release.
---
Devices added by a name with a domain (for example `plug.home.internal` for the Tasmota hostname `plug`) or on a port other than 80 keep working over HTTP with the next Tasmota release instead of showing "HTTP API off (SetOption128 0)": that release accepts a request only when the device's own hostname or IP is followed by `/` in the Referer (GHSA-v6w4-vfv4-g4jr). TasmoFleet now sends `http://` plus the device's IPv4 address, looked up from the stored name for every request, never with a port or credentials. One setup that worked until now is refused from this version on: a device reached through NAT or a reverse proxy at an address that is not its own and stored by its Tasmota hostname; there the device's own Referer check has to be switched off (SetOption128 1, with a web password) (#1456)
