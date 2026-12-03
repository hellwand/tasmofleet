---
section: Added
user: Scheduled backup runs now show up in Activity, each with a page that lists every device's result.
---
Scheduled backup runs appear in the Activity list as "Scheduled backup of N devices", started by "Scheduler", with their counts ("40 backed up · 8 skipped") and a result: Succeeded, Completed with warnings (devices skipped, none failed), N failed, or Cut short. Older stored runs show up too. Each run has its own page under Device backups, `/devices/backups/runs/{id}`, which lists the devices failed first, then skipped, then backed up, each with its reason, and works with Updates switched off; the last-run card on Device backups links to it. A device's Activity lists the runs that held it with that device's own result. Runs have no TX number, as they are not jobs, and there is no initiator or type filter yet (#1242, thanks @Noschvie)
