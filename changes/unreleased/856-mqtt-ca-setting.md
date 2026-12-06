---
section: Added
---
MQTT over TLS with your own CA: paste the CA certificate on System, Settings, MQTT, or set `TASMOFLEET_MQTT_CA` in the container (a multi-line value locks the field), and a broker whose certificate comes from your own CA connects; the host name is still always checked. The stored broker password is bound to the CA, so a changed CA asks to type the password again, remove it or keep it. The Broker card and the connection test name an untrusted certificate or a wrong host name (#856)
