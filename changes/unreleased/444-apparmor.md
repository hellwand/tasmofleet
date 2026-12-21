---
section: Security
user: The Home Assistant app has its own AppArmor profile and can write only to its own data folder.
---

Home Assistant app: an AppArmor profile (`apparmor.txt`) limits the app to its own programs, its data folder and the network (#444)
