---
section: Security
user: A restore over HTTP now takes its safety and verification backups from the device it checked, too.
---
A restore over HTTP resolves a hostname once when it starts and sends its identity checks and the configuration upload only to that one IP (Replace device: to the board's IP bound to the MAC the preview showed). Its safety backup and its verification backup resolved the stored hostname again for each request, so a DNS answer that changed during the run could send the backup download, with the stored web login, to another host; they now go to the same IP. This holds for every restore backup that goes over HTTP, also the verification backup of a restore over MQTT whose restart was proved over HTTP; a backup over MQTT still goes by device ID. Other backups (scheduled, manual) still resolve a hostname per request (#1687). `docs/security/mqtt-transport.md` (T25) and `docs/security/restore.md` (R5, R14) describe the binding (#1530)
