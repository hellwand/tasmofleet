---
section: Fixed
user: A device that moved to another address while another device took its old one now shows its new IP within about ten minutes.
---
After another device answered at a device's stored address, its identity is read again every ten minutes over MQTT alone until a read works, instead of waiting for the daily read; nothing of that retry goes to the old address, and restart messages forged inside its ten minutes no longer move identity reads there (#1410, #1333, thanks @Noschvie)
