---
section: Added
user: The broker ACL guide has a Dynamic Security section with mosquitto_ctrl commands
---
The broker ACL guide has a section for Mosquitto's Dynamic Security plugin (Mosquitto 2.1): the same rights as the ACL file as `mosquitto_ctrl` commands, with the three traps spelled out (default access set to deny, a deny needs a higher priority than the allow it overlaps, `%u` needs Mosquitto 2.1) and the admin that `dynsec init` creates trimmed to the control topic; `make mqtt-acl-check` runs the commands against a throwaway Mosquitto 2.1 and tries the same cases as for the file. Dynamic Security in the Home Assistant Mosquitto app is not verified (#1607, thanks @Noschvie)
