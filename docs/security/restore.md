# Config restore and backup diff

Scope: restoring a stored `.dmp` onto a device through the device's own restore upload (HTTP)
or `FileUpload` (MQTT), and the diff / drift views of backups. Code:
`internal/restore/`, `internal/tasmota/configrestore.go`, `internal/transport/files.go`
(`RestoreConfig`), `internal/backup/diff.go`, `internal/web/{restore,backupdiff}.go`,
`internal/store/restore.go`, `internal/simulator/restore.go` (test stand-in).

Setting names are given without the `TASMOFLEET_` prefix, which the environment requires (the env file accepts both; see [configuration](../configuration.md)).

Review findings are judged against this document. Every claim has a test.

## Model

Restore = automatic backup of the current config, identity check, the upload, wait for the
restart, fresh backup, diff. Over HTTP the upload is what the web UI's "Restore configuration"
does: `GET /rs` (sets the device's upload type to settings), then the multipart `POST /u2?fsz=<n>`
of the dump in the field `u2` (Tasmota v16 `xdrv_01_9_webserver.ino` 3035-3053, 3465-3510,
3545-3800). The device checks the dump (`SettingsConfigRestore`: CRC and the chip's
`config_version`), answers its success page and restarts, or answers "Upload Failed" with a reason
and keeps running.

Until 0.26.0 the HTTP restore sent `WebGetConfig <url>` so that the device pulled the dump from a
one-time token on the firmware listener. No official Tasmota build compiles `WebGetConfig`
(`USE_WEBGETCONFIG`), so that path never worked on official firmware (#430). It is gone, and with it
the token, the `/restore/` route on the firmware listener and the need for `FIRMWARE_BASE_URL`.

## Restore over MQTT

Since #607 a device usable on TasmoFleet's broker for a transfer (`transport.Choose`: the strict rule of writes and
a usable MQTT password) is restored with `FileUpload` Type 2 (`mqttcmd.Upload`) first, also while HTTP works; the
restore upload over HTTP when MQTT cannot carry it. What crosses the broker and the broker ACL advice:
`docs/security/mqtt-transport.md`, "Backups and restores over MQTT". R1 to R6 and R16 concern the HTTP path only.
The rest holds unchanged: R7 (one confirmation page: one box, and a second one for an unchecked chip family), R8 (safety backup first, over the same path), R13 (identity from
Status 5 right before the upload), R14 (the address is resolved once and used only for the files and the HTTP checks
of R28 and R36; a name that does not resolve to one IP leaves them out), R15, R9, R10, R11 and R26.

| ID  | Invariant |
| --- | --------- |
| R23 | The path is chosen once, at the start, from `transport.Choose` (MQTT first, #607) and recorded on the job (`transport`); the safety backup, the checks and the upload are pinned to it. A restore never falls back to the other path for the upload, and a restore pinned to MQTT never uses the HTTP restore upload (`Router.RestoreConfig` refuses it before anything is sent). Only the files (R29), when the firmware cannot take them over MQTT, and, after a restore that changes the MQTT connection, the wait for the restart and the verification (R36) may use HTTP. |
| R24 | The dump goes to the topic of this device only, with the device's own MQTT password (sealed in the store, never in an error, log, audit record or page). `Error 1` marks the password bad; a bad mark makes `Choose` refuse the path until the password is saved again. |
| R25 | The device applies the dump only after the MD5 matched (v16 `xdrv_02_1_mqtt_file.ino`, Type 2). A wrong password, a refusal, a lost chunk or an abort therefore leave the settings unchanged and the device running; the job fails at the upload step. A lost final "Done" is an unknown outcome: the job checks the device and does not upload again. |
| R26 | Over both paths the restart is proven by a larger `BootCount` in a fresh `Status 1` and a `Status 11` uptime shorter than the time since the upload began, within 3 minutes. An upload that returns while the boot count is unchanged fails at the restart step. A restore does not reset the count: `bootcount` sits in the first 16 bytes of the settings, which `SettingsConfigRestore` does not copy (v16 `settings.ino` 557, `tasmota_types.h` 490; live 2026-11-01: a backup with 145 restored onto a device at 147 gave 148). That the settings were applied is the verification's job (R11), which also catches a restart with nothing applied (`TestRestartWithoutTheSettingsIsNotVerified`). |
| R27 | The identity check and the upload are bound to one target. The restore passes the identity it checked (topic, FullTopic, GroupTopic, MQTT capability, stored MAC set) into `UploadConfig`; the router re-reads the device and sends nothing if any of it changed, and asks `Status 5` over the same topic right before the `FileUpload` start: another MAC answering there is refused with "the device on this topic is not <name> any more" (`ErrIdentityChanged`), nothing uploaded. |
| R28 | A restore over MQTT cannot silently cut TasmoFleet off. Over MQTT the service compares the decoded backup with the device in every setting a write counts as changing the MQTT connection (`cmdpolicy.CutsMQTTOff`; one list, `connCutOffs`, kept equal by a test): Topic (read live from the device over MQTT and compared raw against raw, like MqttClient: the backup holds the setting with its placeholders, `tasmota_%06X`, the inventory the topic the device runs under, and the device answers `Topic` with its setting, #844; the same setting is the same topic on the same device, except through `%hostname%`, so with it in the backup's Topic the backup's Hostname is compared with the device's `Hostname` answer too, every value with a `%` counting as the `WIFI_HOSTNAME` the firmware puts in its place at boot; a backup without a Hostname or an unanswered `Topic` or `Hostname` counts as not reported), FullTopic, GroupTopic, MqttHost and MqttPort (read live from the device over MQTT when the inventory has no broker for it), MqttPassword against the password the device's transfers send (`model.FilePassword`: the stored own one, the broker password, or `""` in the "No password" mode, #609), and, read live from the device over MQTT, MqttUser (from `Status 6`: the bare `MqttUser` is secret and its reply masked, #809), MqttClient, Prefix1-3, TLS (SetOption103), the fingerprint check (SetOption132; both read as numbers from the SetOption words of `Status 3`, since `SetOption<n>` answers in the device's own StateText1/2, `AUS`/`AN` on a German device, #845) and, when both are on in the backup, MqttFingerprint1/2; a backup with MQTT off (SetOption3 0) always counts. TLSKey is not in a config dump. Any difference, a value the device does not report, or a backup that cannot be decoded, needs the admin's own acceptance (`AllowMQTTLockout`, part of the one confirmation, a sentence naming the fields, never the values) **only while the device's HTTP API does not answer** (#607): HTTP must answer `Status 5` with the device's MAC right then, at the start and again right before the upload; an answer on record does not count. HTTP that went silent before the upload without that acceptance fails the job at the upload step with nothing uploaded. A copy decoded by an older decoder (spec 12.2) counts as not decoded here. HTTP is asked right before the upload also when the admin accepted the risk; an upload that HTTP was proven for marks the device (`MarkMQTTConnChanged`): its next commands go over HTTP for a while (mqtt-transport T10, T16). Over HTTP the device stays reachable and the check does not apply. |
| R36 | After a restore over MQTT that changes the MQTT connection (R28), the wait for the restart (R26) asks HTTP whenever the old topic gets no answer: the device comes back under the restored connection, so a silent topic is no proof that it did not restart. It asks HTTP only when HTTP answered `Status 5` with the device's MAC right before the upload (R28): after an accepted lockout without that proof, or with another device at the address, the wait asks MQTT only, because `Status 1` and `Status 11` over HTTP carry the stored web credentials, which never go to a host not shown to be the device (R13). The transport that proved the restart carries the identity check and the verification backup. Other restores wait on their own path only. A poll of the wait that the restarting device leaves unanswered is not remembered as an HTTP failure (`transport.WithRestarting`, #854): it says nothing about the HTTP API, and remembered it kept HTTP "failing" for ten minutes, so the verification backup and every backup in that window left the files out. Only a poll left unanswered: a refused web password, a refused API or an outside address is an answer a restart does not explain and is remembered as before. |

## Invariants

| ID  | Invariant                                                                                                                                                                                                                                                                |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| R1  | The HTTP restore is the device's own restore upload: `GET /rs`, then the multipart `POST /u2?fsz=<size>` (field `u2`, file `Config.dmp`, exact `Content-Length`), both inside **one device slot** of the HTTP client, so no other TasmoFleet request to the device comes between them. `WebGetConfig` is never sent (`TestRestoreRoundTripAgainstSimulator`, `TestRestoreConfigAppliesTheDumpAndTheDeviceRestarts`). |
| R2  | Nothing is posted unless `GET /rs` answered the upload form. A `POST /u2` without the settings upload type answers "Successful" and **restarts the device with nothing applied** (observed live, 2026-11-01); the minimal firmware has no `/rs` (404). Such a device fails at the upload step with "nothing was sent" (`TestRestoreConfigWithoutRestorePageSendsNothing`). |
| R3  | The upload type is one global on the device, and a `POST` the Referer check drops leaves it armed (live, 2026-11-01). Every TasmoFleet upload therefore sends its own type-setting `GET` first, in the same device slot: firmware `/up` before `/u2`, restore `/rs` before `/u2`, files `/ufsd` before `/ufsu`. An armed settings type never turns a firmware push into a restore, nor the reverse (`TestArmedUploadTypeNeverLeaksIntoTheNextUpload`). |
| R4  | The reply is read without the language: the success page carries the reload script (`HTTP_SCRIPT_RELOAD_TIME`), the failure page the coloured heading and the reason. "Upload Failed" is **certain** for the settings block: it was not applied, the device keeps running, the job fails at the upload step with the device's reason. On an ESP32 with a file system, a dump whose settings block fails its CRC ("File invalid") can still have written the driver settings files it carries (`/.drvsetNNN` with a valid own CRC, `settings.ino` 572-600); TasmoFleet only uploads the device's own backups, whose CRC is valid, and the safety backup holds those files for a rollback. An upload that never left TasmoFleet (refused connection, 401, no `/rs`) is certain too. |
| R5  | The dump goes only to the one IP resolved at `Start` (R14), after the identity check (R13), with the Referer Tasmota's `SetOption128 0` demands and the device's web password as Basic auth, like `/dl`. Every backup of a restore that goes over HTTP (the safety and verification backups (R8) of a restore over HTTP, and the verification backup of a restore over MQTT whose restart HTTP proved, R36) fetches `/dl`, with the same web password, from that IP too, so the credentials never reach another host; a backup over MQTT goes by device ID (#1530; T25 in `docs/security/mqtt-transport.md`). The Referer is `http://<that IP>/`: since GHSA-v6w4-vfv4-g4jr the firmware wants its own IP or hostname followed by `/`, so it never carries the port, a user or a password (`TestRefererHeader`, #1456). A device behind NAT or a proxy is reached at an address that is not its own and refuses. |
| R6  | TasmoFleet never serves a dump: the firmware listener has no `/restore/` path and plays no part in a restore (`TestServerKnowsNoRestorePath`). A restore works without `FIRMWARE_BASE_URL`. |
| R7  | A restore starts only for a **config dump** backup, by an **admin** (behind the admin guard and the CSRF check, no password step-up since 0.8.0: over-restriction audit #1) after **one confirmation page** (CSRF-bound form). The page runs the read-only live checks first and lists what happens: the device restarts, its settings are replaced, the Wi-Fi, MQTT and web passwords of that time come back; over MQTT it also says, outside the closed fold, that the broker hands the configuration to every client subscribed to the device's topics. One box, "Replace the settings and restart" (`confirm=1`), stands beside those consequences and covers the risks named in the warn and danger banners above it: a firmware major change, an MQTT lockout and an unknown MAC (sent as the hidden fields `major_ok`, `lockout_ok` and `expect_mac`). When the chip family could not be checked, a second box of its own (`family_ok`) is shown above it, never pre-ticked and never hidden. A post without `confirm=1`, or without `family_ok` when the family could not be checked, is refused (the handler, and `restore.Start` for the family). A restore the checks refuse shows no form (`TestRestoreConfirmAsksOneBoxAndAChipFamilyBoxOnlyWhenItIsNeeded`, `TestRestoreRefusesAPostWithoutTheChipFamilyBox`). |
| R13 | Before anything is changed the service reads the **live device**: Status 5 must report the MAC the inventory holds (a missing stored MAC is read from the live device, asked without credentials first and with them only after a 401, and stored in the empty slot only; a MAC that belongs to another entry refuses; the adoption is audited as `device.mac_adopted`), Status 2 must give a known firmware version (the device's and the backup's: a version with a field too large to read is unknown, #1054), the backup must not come from newer firmware, and its chip family (from the decoded header) must match. A family mismatch is final; a different **major** version and an uncheckable family each need the admin's own tick; a copy decoded by an older decoder (spec 12.2) counts as not decoded here, so its family is uncheckable. The identity is checked again right before the upload and again after the restart. |
| R14 | The device address is resolved **once**; more than one distinct IP refuses. That one IP is used for the identity checks, every safety and verification backup that goes over HTTP (R5) and the upload. |
| R15 | One **per-device operation lock** (`internal/devlock`) is held from `Start` to the end of the job; a held lock or an active OTA job refuses the restore. Console/power and settings writes take the same lock and refuse while an OTA job is active; OTA Submit holds the locks of all its devices while it creates the jobs, after which the active job excludes the others (`internal/app/devicelocks.go`, `TestWritersExcludeEachOther`, `TestActiveOTAJobBlocksWriters`). A lock held by TasmoFleet's own background read (broker and identity, about two seconds) is waited for up to five seconds before the restore or Replace device is refused (`Options.Acquire`, #670); the restore still starts only after the read has let go. |
| R16 | An upload error after the body may have reached the device (timeout, lost connection, a reply that is neither page) is an **unknown outcome**: the job checks the device (restart, fresh backup, diff) instead of failing. The upload is never sent again (`TestLostUploadReplyStillVerifies`). |
| R8  | The safety backup comes first. If it fails the run stops with the device untouched. Its ID is recorded on the job so the restore can be undone.                                                                                                                          |
| R9  | At most one unfinished restore per device (unique index, not only a check). A restart of TasmoFleet fails orphaned jobs (nobody watches their device any more). |
| R10 | Every step is audited (`restore.start`, `restore.finish`, plus the backups). Audit detail carries the job ID and counts, never values. |
| R12 | Limits are atomic: the check and the reservation of the drift throttle are one critical section; the one-active-restore rule is decided by a unique index, so parallel requests admit exactly one (tested with concurrent callers under `-race`). |
| R11 | Verification compares the restored backup with a fresh one. Checksums, counters and the decoder header are ignored (`backup.IsVolatile`); anything else makes the job "restored, but N settings differ". Without a decoded twin only byte-identical dumps count as verified. A copy decoded by an older decoder (spec 12.2) is compared here, on either side; the result then adds that decoder's version and that settings it does not know were not compared (`TestTheVerificationComparesACopyOfAnOlderDecoderAndSaysSo`). |

## Accepted residual: trust on first use of the MAC

Only for a device with **no stored MAC** (never for one that has it): the
confirmation page reads the MAC the device at the address reports (asked without
credentials first) and shows "Device at <address> reports MAC <mac>, chip
<family>: this will be recorded as its identity". The admin's one confirmation
covers exactly that MAC (`expect_mac`); the start refuses when the host now
reports another one, and without it nothing is recorded. A MAC that belongs to
another entry refuses. The address must be inside `DEVICE_NETWORKS` (the client
refuses otherwise). Once stored, the MAC is what is re-checked right before the
upload and after the restart, so nothing can be swapped in between
confirmation and send. The record is audited as `device.mac_adopted` ("identity
recorded on first restore"). Residual: if the wrong device sits at the address
and the admin confirms it, its MAC becomes the entry's identity; that is the
accepted trade-off of the over-restriction audit (#22).

## Replace device (0.8.0)

A wizard for a dead board: the entry's backup goes onto new hardware through the
same restore upload (HTTP only: the new board is not on TasmoFleet's broker yet), then the entry
takes over the new hardware's MACs. The board's address is resolved once when the job starts (one IP, more than one
refuses, like R14). The job talks only to IPs resolved when it starts: the board's IP, bound to the MAC the preview
showed (R21), for the backup, the MAC checks and the upload, and, while it waits for the restart, the IP of the entry's
old address (R20). The name is never dialled again (#1530). Code:
`internal/restore/replace.go`, `internal/web/replace.go`,
`internal/store/replace.go`.

| ID  | Invariant |
| --- | --------- |
| R18 | The replacement hardware must be **online, inside the device networks (the client's SSRF guard), and bound to no inventory entry**: none of its MACs and not its address belongs to an entry. The entry itself is refused as a candidate (that is a plain restore). The candidate is probed **without credentials**; one that asks for a password is refused, so no stored password goes to a host that is not in the inventory. |
| R19 | **The chip family must match, and that is final**: the stored family of the old entry and the family in the header of the backup's decoded twin are both compared with the live family of the new device; a mismatch refuses, no tick helps. A backup from newer firmware refuses; a different firmware **major** version, or a family that cannot be checked at all (no decoded twin and no stored family), each need the admin's tick, which is part of the one confirmation. A copy decoded by an older decoder (spec 12.2) counts as not decoded here, and the preview does not say what the dump carries. |
| R20 | **The old device must be silent.** Replace refuses while the stored address still answers as the old device (its MAC, or any answer when no MAC is stored, or an answer that cannot be classified, such as a 401). Something else on that address, including the new board itself, does not count. Two identical devices would clash (hostname, MQTT topic, static IP). |
| R21 | Preview binding (#1417): the confirmation form carries the MAC the preview showed (`expect_mac`), and the start compares it (normalised) with the MAC of the board that answers at the address now, before the MAC claim, the job and any backup. Another MAC is refused ("another device answers at this address now", nothing changed); a form without the MAC shows the preview again for a fresh confirmation, or the refusal of that preview when it fails (`TestReplaceIsBoundToTheMACThePreviewShowed`, `TestReplaceWithoutThePreviewedMACAsksToPreviewAgain`, `TestReplaceConfirmationCarriesThePreviewedMAC`, `TestReplaceReconfirmationNamesTheRefusalWhenThePreviewFails`). Order: 1) re-read the new device's MAC and require the one recorded at the preview (another board there fails the job at the backup step with no backup, `TestReplaceTakesNoBackupOfABoardThatTookTheAddressAfterTheStart`), then back up the **new** hardware (filed under the entry, marked `replacement hardware, before replace`; "newest" and an explicit choice never use such a dump as the old device's configuration), 2) re-read the new device's MAC and require the one recorded at the preview, then upload the old dump to the new device's IP (R1 to R5), 3) wait for the reboot and find the board again by its **own** MAC (at the candidate address, where the restart must be proven like a restore's: a larger `BootCount` than before the upload and an uptime shorter than the time since it began, a failed poll is no proof (`TestReplaceWithoutAProvenRestartNeverSwaps`); or at the entry's old address if the restored configuration moved it), fresh backup and diff, 4) swap the entry in **one transaction** (`store.SwapHardware`): primary MAC, MAC set, address, port and identity change together or not at all. A MAC bound to another entry (UNIQUE), an address taken by another entry, or an entry whose MAC set changed in the meantime refuses and rolls back; the job then fails with the hardware restored and the entry untouched. Name, tags, notes, topic, credentials, history and backups stay. A verification that cannot complete does not stop the swap (the board answered with its own MAC). |
| R22 | Audit: `replace.start` (backup, new MAC, address) and `replace.finish` with the **old MACs**, the new MAC and the address; credentials are never part of a record. One replace per old entry (the restore job table's unique index) and one per replacement MAC at a time. |

Known limit: if the restored configuration puts the board on an address that is
neither the one it had nor the entry's old address (a new static IP), it is not
found again; the job fails after the timeout and the entry is not changed. Add
the board's real address to the entry by hand (or repeat the replace with the
board at the entry's address).

## Files of the backup (0.26.0, #324)

Restore and replace write the files of a backup's files archive (spec 12.1) to the device's flash file
system before the settings. Code: `internal/restore/files.go`. The archive is secret like the `.dmp`.

| ID  | Invariant |
| --- | --------- |
| R29 | Files go to the flash file system, never to the SD card. A restore over HTTP writes them over HTTP (`GET /ufsd` + `POST /ufsu` under one per-device lock hold, Basic auth as for `/dl`). A restore over MQTT writes them with `FileUpload` Type 8 when the firmware was built with `USE_UFILESYS_MQTT` and no SD card is mounted (#1066, mqtt-transport T15); the device is asked once, before anything is written, and once the first transfer began nothing moves to HTTP. Otherwise it writes them over HTTP (#607), to the address resolved at the start; when HTTP cannot be used (no single address, the device's HTTP is known to fail or does not answer, another MAC at the address) it restores the settings only and says why, without failing. The identity check over HTTP comes before the first file call (the confirmation page and the run alike) and asks without the stored credentials first, so a host that is not the device sees them only if it demands a password. A device without a flash file system or with firmware older than 14.6.0 restores settings only. The confirmation page says so before the confirmation. |
| R30 | The identity (Status 5) is checked right before the first file, after the safety backup, the way the files go: over HTTP before the first file (also for a restore over MQTT that writes its files there), over MQTT on the topic before every upload (exactly one device may answer, R27): files of one device never go to another one. The archive is verified before use (`backup.ParseFilesArchive`: manifest first, every path through `tasmota.CheckFSPath`, size and SHA-256 per file); a damaged archive writes nothing and is said on the page. |
| R31 | Nothing on the device is deleted. Only files in the archive are written; a file is replaced only after its current content was read (at most 1 MiB) and kept, and a file whose content already equals the archive's is not written. A file that cannot be read first is not overwritten. **A differing file is overwritten only when the backup taken just before holds exactly its current content (SHA-256 in that backup's manifest)**; otherwise it is skipped, said loudly, and the job is not verified: a restore must be undoable. |
| R32 | Every upload is a flash write: files go one after the other, an upload is never retried in a loop, and the finished job states the number of flash writes (put-backs included). A failed upload is followed by exactly one put-back of the old file, unless the old file is provably still there (nothing was sent over HTTP; over MQTT the device swaps a file in only after its MD5 matched, and after an unclear end the file is read back, asked again while the device is away). A device that stays away leaves the content unknown: the job says so and writes nothing over it. When the put-back fails the job says "FILE LOST" with the name. |
| R33 | A failure of the files step sends no settings: the job ends "files partly written, settings unchanged" with the step marked. A folder missing on the device skips its files with a stated reason and does not fail the job. |
| R34 | File contents are never in a log line, an error, a job detail, an audit record or a page; only names, sizes, counts and badges (`tlskey` is marked "private key"). |
| R35 | The confirmation is bound to the file plan it showed (`files` in the form, `StartOptions.ConfirmedFiles`): a page that showed no files never turns into one that writes files. After files were written, a later failure before the settings go over says so ("files written, settings unchanged") and offers the rollback; the put-back of an old file runs even when the restore was cancelled. |

## Diff and drift views

| ID  | Invariant                                                                                                                                                                                                                                                                           |
| --- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | A **secret** setting is never rendered, in either role. Secret = any key of the path is secret by the one rule the console's redaction uses too (`cmdpolicy.SecretName`, command-policy P4, #809): Wi-Fi, web, MQTT (with `mqtt_user`), range extender (`rgx_ssid` too), Telegram (`telegram_chatid`), InfluxDB (`influxdb_org`), KeeLoq, PN532, Zigbee keys and the network names (`sta_ssid`, `wifi_bssid`). TLS fingerprints (`mqtt_fingerprint1/2`, `telegram_fingerprint`) are compared and shown: each is the SHA-1 of a server's public certificate. `TestDiffAndCommandPolicyAgreeOnEverySecret` holds the two sides together. In a copy decoded by an older decoder (spec 12.2) the name proves nothing, so no value of it, of any type, is rendered, for both roles, in Compare and in the preview of a restore, unless the other copy is exact and holds the identical value; the masks of D1 to D4 come first (`backup.HideMisread`, `TestAMisreadPasswordIsNeverRendered`, `TestHideMisreadShowsOnlyWhatAnExactCopyHolds`, `TestAnIdenticalSecretIsNotShownBecauseTheExactCopyHoldsIt`). |
| D2  | The row of a secret setting says only that it changed (no old, no new value, no length). A key present on one side only is still a secret row.                                                                                                                                       |
| D3  | A string value in which **any** credential pattern matches (URL userinfo up to the last `@`, `user:pass@`, parameters with prefixed names such as `*_token`/`*_password`/`sig`, quoted values, headers incl. `X-API-Key`, Bearer/Basic, JSON members, Tasmota password/token commands, bot/webhook tokens in URL paths) is **never shown**: the row says only that a secret changed. Policy: when in doubt the whole value is a credential. |
| D4  | Rules, scripts, Berry code, **`mems`** (Mem1..16, the API keys rules use) and **`rf_code`** (replayable RF codes) can hold secrets no pattern knows. **Operators see only that they changed; admins see them** (unless a credential pattern matches, see D3).                                                                                                                                           |
| D5  | Device text is HTML-escaped by `html/template`; both backup IDs must be decoded backups of the device in the URL.                                                                                                                                                                  |
| D6  | The drift page reads Status 1..11 one by one (never Status 0), is throttled to once per 15 s per device, writes nothing, and ignores clocks, uptime, memory and sensor readings. A section either side could not read is left out of the comparison (and named in a banner when only one side failed); a failed read never shows its error text, only a class sentence.                                                                                                   |
| D7  | Backup **downloads** stay admin-only and audited (unchanged).                                                                                                                                                                                                                       |

## Known limits

- A credential in a shape no scrubber knows, outside rules and scripts, would
  be shown (for example a bare token in a friendly name). The explicit field
  list and the key regex cover the settings decode-config v16.1.0 defines.
- A copy decoded by an older decoder (spec 12.2) can hold a value under the name of another setting when the
  layout changed inside the release, so its values are not shown (D1), only which settings differ. "Changed or
  not" is still told, as for every secret row (D2): who can set a setting and take an exact backup can test one guess
  per backup against a misread copy, and in a list of numbers one guess per element. An exact copy cannot be
  taken while the device runs firmware newer than the decoder, but after a downgrade or a decoder update it can. An
  operator cannot choose such a value through TasmoFleet: a command that sets one needs an admin, and of the stored
  values only the relay states are theirs to set (command-policy P5).
  And a value with the shape of a credential is marked as a secret (D3), which tells its shape. Layout changes inside a
  release do happen: of the 136 pairs of neighbouring builds of one release that decode-config v16.0.0 knows, the last that
  moved a known setting is 14.4.1.1 to 14.4.1.2. The list of texts, which holds the passwords, only grew, with one
  exception (9.2.0.4 to 9.2.0.5 on ESP32 moved the shutter parameter). Both pages say "values may be off" and that
  only confirmed values are shown, and the preview takes no warning away: those of the newest exact copy stay.
- The mark compares versions only. A custom build that changed the text list under a version the decoder knows decodes
  without a mark, its values count as exact, and a secret can be shown under another name.
- The upload type is device state that the person at the web UI shares: a person who opens
  "Firmware upgrade" in the device's web UI between TasmoFleet's `GET /rs` and its `POST` (a few
  milliseconds) turns the restore into a firmware upload, which the device refuses ("Invalid file
  signature", nothing applied, the job fails at the upload step). Opening the device's file manager
  in that moment (`GET /ufsd`) is worse: the dump is written as the file `Config.dmp` into the
  device's file system (secrets included), the device answers "Successful" and restarts with its
  settings unchanged, and the verification reports the differences. Delete that file in the
  device's file manager. The device lock covers TasmoFleet only.
- A language build answers in its language; the reply is read by the reload script and the
  heading colour, not by the words (R4).

## Residual risk: plain HTTP on the IoT network

The dump travels unencrypted from TasmoFleet to the device. Tasmota offers no encrypted config
import (the `/u2` upload is plain HTTP, `FileUpload` plain MQTT), so there is no better transport
without custom firmware. Over MQTT (the first transport since #607) the broker also delivers the dump to every
client subscribed to the device's topics: restrict them with a broker ACL (`docs/security/mqtt-transport.md`, [broker ACL guide](../mqtt-broker-acl.md)).
The confirmation of a restore over MQTT says so in a line of its own that stays outside the closed fold "How it reaches the
device" ("without a broker ACL that is every client of the broker"); it carries no broker ACL notice of its own (#1078, T18).

- The dump holds the Wi-Fi PSK, the MQTT and web passwords and, depending on
  the setup, Zigbee, KeeLoq and PN532 keys and API tokens. On switched Ethernet
  nobody can read it without ARP or port spoofing. On Wi-Fi with WPA2-PSK, an
  attacker who knows the IoT PSK (every IoT device does) and captures the
  handshake can decrypt it.
- What this adds over normal operation: the web password and the MQTT password
  already travel in clear text (Basic auth, MQTT without TLS). The additional
  exposure is the keys and tokens that are not normally on the wire.

Recommendations:

1. Enable **protected management frames (802.11w / PMF)** on the IoT SSID, so a
   deauthentication cannot force a new handshake.
2. Reach the devices over a wired or management path where possible.
3. **Rotate the secrets the dump holds** (MQTT and web passwords, tokens) after
   restoring on a network you do not trust, and after restoring an old backup:
   its credentials come back, even if they were rotated since (the confirmation
   page says so).
