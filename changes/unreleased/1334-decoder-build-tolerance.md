---
section: Changed
user: Backups of development builds can be compared.
---
A new backup of a device whose firmware is newer than the decoder in the build part only, for example 16.0.0.7 with decode-config 16.0.0.0, is decoded now (with `--ignore-warnings`) instead of being kept as a .dmp only. Its row says "Decoded with older decoder (16.0.0.0 < 16.0.0.7)", and Compare and the restore preview say that values may be off. Both pages show its plain numbers only: a text or list of such a copy is hidden for every role, because a password could stand under the name of another setting, unless the other copy is exact and holds the same value. Every other gap stays "decoder outdated", and backups taken before are not decoded again. Nothing but these pages and the check after a restore (which says so in its result) uses such a copy: a restore still asks what it asks for a backup without a decoded copy, no MQTT password is taken from it, and the policy passes it over (#1334, thanks @Noschvie)
