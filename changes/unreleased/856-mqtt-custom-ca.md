---
section: Added
---
The MQTT connection can trust a private CA for a TLS broker in addition to the system CAs, and the connection test now says when the broker's certificate does not chain to a trusted CA or is not valid for the broker's host name instead of "no MQTT broker reachable"; the live client now sets the server name itself, so verification also works behind an `all_proxy` proxy (#856)
