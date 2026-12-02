---
section: Changed
user: The GPIO templates tab and its apply preview speak plainly
---
GPIO templates in plain words (#1143): the tab leads with "Devices of the same model should have the same pin layout.", says Model layout, Same and Different pins instead of Reference, Matches and Differs, and offers "Make 2 devices match tpl-1…". FLAG and BASE show in the pin table only when they differ, devices that cannot be compared are one "Nothing to compare" card, the refresh on open is a ring beside Read again, the tick column is labelled "Include" and each box names its device, and New rule is no longer in this tab's header. The apply preview now says first that the devices restart, then lists what changes on each ("GPIO2: Led_i1 → Relay1"), keeps the exact Template command behind "Show the exact command", names one power-on sentence per device, and is confirmed once with "Apply and restart N devices" instead of a tick box plus a long button.
