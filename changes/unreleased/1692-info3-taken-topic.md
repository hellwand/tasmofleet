---
section: Fixed
---
A restart announced by an INFO3 on a topic that another device also answers on is counted once but no longer stores that device's boot count and restart reason, so a foreign restart cannot add a step to the restart history or make a crash look deliberate (#1692)
