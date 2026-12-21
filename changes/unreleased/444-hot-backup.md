---
section: Changed
user: A Home Assistant backup no longer stops the TasmoFleet app, so it does not interrupt a firmware update.
---

Home Assistant app: `backup: hot`. The Supervisor calls `tasmofleet db snapshot` before it packs the app's data, and the first start after a restore uses that consistent copy of the database (#444)
