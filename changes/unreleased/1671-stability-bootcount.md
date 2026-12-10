---
section: Fixed
---
The Stability card no longer shows a boot loop that did not happen: a BootCount jump between two restarts only counts as restarts TasmoFleet missed when the time between them can hold that many (each needs at least 10 seconds), and the restart check's `Status 1` reply is used only when the device shows it is the one that answered; otherwise the restart still counts once. Restarts are judged as caused by TasmoFleet (an update and its second reboot, the Restart button) at the moment they happened, not minutes later when they are stored, and "Longest uptime" counts only the part of a run inside the last 24 hours (#1671, thanks @Noschvie)
