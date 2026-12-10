---
section: Fixed
user: A command sent right after a Backlog with a Delay is no longer answered by the Backlog's late reply.
---

A command sent over MQTT right after a Backlog with a `Delay` (for example `Backlog Power1 ON; Delay 10; Power2 ON`, then `Power2 OFF`) is no longer answered by the late reply of the part behind the Delay, which showed the relay in the wrong state: the channel keeps the device's topic until the parts that still owe their reply have answered, for the Backlog's Delay plus 600 ms, and drops their late replies, 10 s at most. This also holds when the same relay is switched before and after the Delay (`Backlog Power1 OFF; Delay 10; Power1 ON`). A Backlog that failed on one part covers a Delay behind it the same way (#1362)
