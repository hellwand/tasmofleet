---
section: Fixed
user: Replace device refuses to start when a board other than the one the preview showed answers at the address.
---
Replace device is bound to the replacement board the preview showed: the confirmation carries its MAC, and the start is refused before anything is backed up or written when another device answers at the address by then (a lease change, a second spare board); the job checks the MAC again before it backs up the new board. Such a board no longer receives the old device's configuration with its Wi-Fi and MQTT credentials. A confirmation page opened before this update shows the preview again to confirm (#1417)
