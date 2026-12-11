---
section: Added
user: Each device can be marked as production, development or lab on its Edit page.
---
The Edit page has an Environment select (Production, Development, Lab). Every device starts as production; a scan, the MQTT discovery or an import never changes the mark, and a change is audited as an edit of the environment (#1335, thanks @Noschvie)
