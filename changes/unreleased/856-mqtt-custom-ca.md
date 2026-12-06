---
section: Added
---
MQTT over TLS with your own CA: paste the CA certificate on System, Settings, MQTT, or set `TASMOFLEET_MQTT_CA` in the container (a multi-line value locks the field), and a broker whose certificate comes from your own CA connects; the host name is always checked. The stored broker password is bound to the CA, so a changed CA asks to type the password again, remove it or keep it. The Broker card and the connection test now say when the certificate is not from a trusted CA or is not valid for the broker's host name instead of "no MQTT broker reachable", and the live client sets the server name itself, so certificate verification also works behind an `all_proxy` proxy (#856)
