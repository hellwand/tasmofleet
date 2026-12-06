---
section: Changed
---
The MQTT connection test now says when the broker's certificate does not chain to a trusted CA or is not valid for the broker's host name instead of "no MQTT broker reachable", and the live client sets the server name itself, so certificate verification also works behind an `all_proxy` proxy (#856)
