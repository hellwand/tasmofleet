---
section: Fixed
user: A Power command sent right after a Backlog that switched the same relay is no longer answered by the Backlog's echo.
---

A Power command sent over MQTT right after a Backlog whose parts had all answered (for example `Backlog TelePeriod 60; Power2 ON`, then `Power2 OFF`) is no longer answered by the plain `stat/<topic>/POWER2` echo that a default Tasmota publishes right after the Power part's reply, which showed the relay in the wrong state: the channel now keeps the device's topic 600 ms after the last reply of a Backlog with a Power part and drops that echo; a Backlog without a Power part still gives the topic back at once (#1696)
