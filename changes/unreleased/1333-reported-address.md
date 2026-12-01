---
section: Fixed
user: A device's header names both addresses when the IP the device last reported differs from the address TasmoFleet uses.
---
While the IP a device reported at its last identity read contradicts the stored address, the header of every device tab says so and how old that reading is ("Reports 10.0.0.28 (read 5m ago). TasmoFleet uses 192.168.1.111."). The note takes no side and can be old: after the address was changed it shows the reading from before the change until the next identity read that works (#1404), and Refresh identity reads at once. No device is read more often than before and nothing is looked up for the note: a device whose new IP was not read yet gets no note (#1333, thanks @Noschvie)
