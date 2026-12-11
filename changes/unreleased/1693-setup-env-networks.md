---
section: Fixed
user: A new installation whose container sets the device networks now leads its first admin to the setup and starts in Simple mode.
---
An installation with no setup marker and no device is new, whatever sets its device networks: the dashboard sends its admin to the setup, and finishing the setup stores Simple mode (a mode fixed by the container still wins). Before, `TASMOFLEET_DEVICE_NETWORKS` only kept the dashboard from sending an admin who signs in by trusted header, OIDC, the initial admin or Home Assistant ingress to the setup, which stayed reachable by its address or first-start link. An installation that already holds devices and has device networks is not sent into the setup, and finishing it by its address no longer changes its mode. The setup page no longer ticks the scan when the field holds a range wider than one scan covers, and says when the field holds the stored value instead of a suggestion (#1693)
