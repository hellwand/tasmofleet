---
section: Fixed
user: Two relays of one device can be switched one right after the other; the answer for the first no longer frees the switch of the second too early.
---
The answer for one relay no longer replaces the switch of another relay whose command is still on its way, in the device list and on the device page. The switch was enabled too early, and pressing it again turned that relay back (#1749)
