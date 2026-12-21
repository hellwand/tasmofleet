# Tasmota over MQTT: file transfer, Type 1, Backlog, LWT on restart

Source of every claim here: Tasmota **v16.0.0** (tag `v16.0.0`, arendst/Tasmota), read 2026-10-30, plus the live
test of the same day on `balcony-windowsill` (ESP8285 1 MB) and `office-monitor-example` (ESP32). Line numbers refer
to the files at that tag. The simulator (`internal/simulator/mqttfile.go`) follows this document; a difference
between the two is a simulator bug.

Paths are under `tasmota/`: `F` = `tasmota_xdrv_driver/xdrv_02_1_mqtt_file.ino`, `M` = `tasmota_xdrv_driver/xdrv_02_9_mqtt.ino`,
`C` = `tasmota_support/support_command.ino`, `T` = `tasmota_support/support_tasmota.ino`, `W` = `tasmota_support/support_wifi.ino`,
`E32` / `E8266` = `tasmota_support/support_esp32.ino` / `support_esp8266.ino`, `S` = `tasmota_support/support.ino`,
`PSC` = `lib/default/TasmotaPubSub/src/PubSubClient_311.cpp`.

## 1. Framing and state (shared by both commands)

- One shared state struct `FMqtt` for download and upload (`F` `struct FMQTT`, lines 36-48). Answers go to
  `stat/<topic>/FILEDOWNLOAD` and `stat/<topic>/FILEUPLOAD` (`MqttFilePublish`, `F` 68-81; `MqttPublishPrefixTopic_P(STAT, command)`),
  not to `RESULT`: the response buffer is cleared at the end, and a command publishes `RESULT` only if the buffer is
  non-empty (`C` `ExecuteCommand`, 518-525).
- `FileTransferHeaderSize = 21` (`{"Id":116,"Data":""}<null>`), `F` 50.
- Errors (`MqttFileValidate`, `F` 52-66): `{"FileUpload":"Error N"}`, or `"Aborted"` for 4. Codes: 1 invalid password, 2 no
  room / buffer, 3 invalid type, 4 aborted, 5 group topic, 6 no buffer.
- JSON keys are matched upper-case (`ID`, `TYPE`, `SIZE`, `MD5`, `DATA`, `PASSWORD`, `BINARY`; `F` 218-229, 460-465). The
  `File` name is **not** parsed. A payload of 8 characters or fewer is not parsed (`F` 214, 456).
- `file_id` is a `uint8_t` (`F` 46): an Id above 255 is truncated at the start, the next message then has `file_id != rcv_id` and
  aborts with Error 4 (`F` 162).
- Password: `strcmp(file_password, SettingsText(SET_MQTT_PWD))`; a missing `Password` key is Error 1 (`F` 93, 336). The Error
  reply is not special: nothing is leaked, but an `Unknown` reply (minimal build, section 3) echoes the whole command
  including the password in `Input` (`C` 503-516). **TasmoFleet must never log a payload of these commands, nor a RESULT
  `Input` of an Unknown reply to them.**
- Group topic (`cmnd/tasmotas/...`): Error 5 (`F` 88, 331).

## 2. FileDownload (Type 2, settings dump)

- Start `{"Password":"..","Type":2}`: validate sets `file_id = (UtcTime() & 0xFE) + 1` (`F` 340), builds the dump, publishes
  `{"FileDownload":"Started"}` (`F` 364-366), then the response `{"File":"Config_<name>_<ver>.dmp","Id":N,"Type":2,"Size":4096}` (`F` 352). The
  header is the answer to the start; the client's first `?` is the first chunk.
- **One step per command.** Each following command (any data) sends the next chunk `{"Id":N,"Data":"<base64>"}` (`F` 395-438); after the
  last chunk the next one sends `{"Id":N,"Md5":".."}` and `{"FileDownload":"Done"}` (`F` 440-453). A client must send one `?` per reply.
  A stray `?` makes the device run one step ahead; this is the mechanism behind the live anomaly (a truncated file and an MD5 mismatch).
  What the source does not explain is the garbage `_1` message seen once live; it is not simulated.
- Chunk size: `((ResponseSize() - 21) / 4) * 3 - 2` raw bytes (`F` 404). `ResponseSize()` is `MAX_LOGSZ` (`S` 1343-1345) =
  `LOG_BUFFER_SIZE - 96` (`tasmota.h` 232-242): 4000 on ESP8266 (chunk 2980, live: 2980 + 1116 = 4096) and 6000 on ESP32 (chunk 4480, so 4096 B in one message).
- `FileDownload 0` while a transfer runs: the chunk is published **first** (`F` 418-439, `payload != 0` is the only early return),
  then the abort path answers `{"FileDownload":"Aborted"}` (`F` 370-376). Clients must drain one chunk after an abort.
- Not simulated: `"Binary":1` (raw 4096 B chunks, `F` 398, 418-421).

## 3. FileUpload

- Start `{"Password":"..","File":"..","Id":116,"Type":1|2,"Size":N}` -> `{"FileUpload":"Started"}` (`F` 140-141), then `{"Id":116,"MaxSize":M}` (`F` 286).
- `M`: `chunk_size = MqttClient.getBufferSize() (1200) - 5 - topic_size - 1` (`F` 151) where `topic_size = strlen(topic of the command)` (`M` 925-927), then
  `((chunk_size - 21) / 4) * 3 - 2` (`F` 283). Topic `cmnd/balcony-windowsill/fileupload` (34 characters) gives 850, which is what the device announced live.
  The conversion runs again on **every** message while `file_pos == 0` (`F` 282-284), so empty-data messages shrink MaxSize each time.
- Data `{"Id":116,"Data":"<base64>"}`: each is acknowledged with `{"Id":116,"MaxSize":M}`. Finish `{"Id":116,"Md5":"<32 hex>"}`: MD5 mismatch -> `"MD5 mismatch"`, no restart (`F` 289-291); match -> `"Done"`, then
  Type 2 `SettingsConfigRestore` (Failed on a bad dump) or Type 1 `Update.end(true)` (Failed when the bootloader rejects the image) and `restart_flag = 2` (`F` 295-309).
- Buffer limit: PubSubClient closes the connection (stops the socket, **no DISCONNECT**) for an incoming packet with `1 + remaining-length bytes + remaining length >= 1200`
  (`PSC` 414-433, `bufferSize` 1200 and `maxIncomingPacketSize` 1200 set in `M` 270-271). With QoS 0 that is `5 + len(topic) + len(payload) >= 1200`
  for payloads above 125 bytes. The 850-byte chunk of a 34-character topic is 1156 payload bytes and 1195 on the wire: 4 bytes of slack. The broker then fires the will.
  (`MqttDataHandler` also ignores `data_len >= 1200`, `M` 914, which the readPacket check makes unreachable.)
- Group topic: Error 5 (`F` 88).
- Type 2 (settings): `SettingsBufferAlloc(size)` failing is Error 2 (`F` 98-101); it takes 2 to 16 KiB, so only more than 16 KiB is refused. A dump that `SettingsConfigRestore` rejects ends in `Failed`, an accepted one restarts (`F` 295-299). The simulator accepts only 4096-byte dumps at the end.
- Type 1 (OTA firmware), the order in `MqttFileUploadValidate` (`F` 97-130):
  1. password (Error 1);
  2. `head_room = (FlashWriteMaxSector() - FlashWriteStartSector()) * 4096`, `rounded = round_up_4k(Size)`; `rounded > head_room` is **Error 2** and happens
     before `Update.begin`, so it is predictable and nothing is sent or touched (`F` 102-108; live: ESP32 safeboot layout, Size 2234912, `Error 2`, no restart);
  3. a type other than 1 or 2 is Error 3, but only after step 2;
  4. `Update.begin(Size)`; `SettingsSave(1)` frees flash (`F` 116-122).
- `head_room` per layout:
  - **ESP8266** (`E8266` 213-219): start = `sketch_size / 4096 + 2` sectors, end = `(_FS_start - 0x40200000) / 4096 - 2`. Status 4 `Free` is the room from the sketch (rounded up to a sector)
    to the file system start, so `head_room = ceil4k(sketch) + Free - floor4k(sketch) - 16 KiB`. Example from the capture (ProgramSize 651 KB, Free 352 KB): 340 KB.
  - **ESP32, one app partition (safeboot layout)** (`E32` 253-255, 305-321, 527-537): `EspSingleOtaPartition()` is true, base = running partition address + sketch size (`E32` 306-309);
    start = `floor64k(base + 128 KiB)`, end = `floor64k(partition end)`. Status 4 `Free` is partition size minus sketch (`E32` 478-486). Roughly Free minus 128 KiB
    (the floor makes it up to 64 KiB larger). Example from the capture (2182 KB, Free 697 KB): 512 KiB; a 2.2 MB image can never fit.
    (The live note says "rounded UP"; the source divides and multiplies, i.e. rounds **down**.)
  - **ESP32, two app partitions**: base = the other partition's address (`E32` 310-314), end = its end: `floor64k(size) - 128 KiB`. Status 4 `Free` is `ESP.getFreeSketchSpace()`,
    the other partition's size (`E32` 486). The synthetic profile `esp32-dual` reports 2880 KB: head_room 2752 KiB.
- **FIRMWARE_MINIMAL excludes both commands**: `M` 63-65 and 90-92 sit inside `#ifndef FIRMWARE_MINIMAL` (48-70, 82-97), so the minimal ESP8266 image and the ESP32 safeboot image
  (built with `FIRMWARE_MINIMAL`, `tasmota_configurations_ESP32.h`, not re-read here; see the live note of 2026-10-30) answer `{"Command":"Unknown","Input":"FILEUPLOAD ..."}` (the input includes the password, see 1). The second stage of a staged
  ESP8266 update therefore cannot come over Type 1, and neither can a push into safeboot.
- Type 8 (a file, only with `USE_UFILESYS_MQTT`, arendst/Tasmota#25278, read in the development branch on 2026-12-21): the
  password first (Error 1), then Error 2 without a file system or when the file is larger than its free space, Error 6 when
  the temporary file cannot be opened. The data goes to `/.fileupload`, which replaces `File` only after the MD5 matched
  (LittleFS renames over the old file, FAT removes it first); a rename that fails, such as into a missing folder, ends in
  `Failed`. No restart. A start with Size 0 is ignored. A build without the option treats Type 8 like Type 1 up to step 3
  above: Error 2 when Size exceeds `head_room`, else Error 3.
- `FileUpload 0` (or any non-matching Id): abort, `{"FileUpload":"Aborted"}` (`F` 162-182); for Type 1 `Update.end(true)` runs.
- Not simulated: binary uploads (`FileUpload<index above 299>`, `F` 211).

## 4. Backlog over MQTT

`CmndBacklog` (`C` 530-579) queues the commands and calls `ResponseClear()` (569): **the Backlog command itself publishes nothing** (`ExecuteCommand` only publishes a non-empty
response, `C` 518-524). The queue is processed by `ExecuteCommand(cmd, SRC_BACKLOG)` (`tasmota.ino` 770-786) after `backlog_timer` (SetOption34, default 200 ms between commands; `Backlog0`
no delay); every command publishes **its own** `stat/<topic>/RESULT` (or its own `STATUSn`/`POWERn`). `Backlog2` and `Backlog3` publish no results at all (`C` 538). An empty `Backlog`
answers `{"Backlog":"Empty"}` or `"Aborted"` (`C` 572-577). A client must wait for one result per queued command, matched by content; a merged reply does not exist. (HTTP `/cm` is
different: it returns the merged JSON, which the simulator still does.) The simulator publishes the results back to back, without the 200 ms.

## 5. LWT on restart

`restart_flag = 2` (set by `Restart 1`, FileUpload Done, topic changes, ...) is counted down once per second (`T` 1633-1641): at 2 `FUNC_ABOUT_TO_RESTART` and `SettingsSaveAll()`,
then `EspRestart()` (`W` 1741). `EspRestart` calls `WifiShutdown(true)` (`W` 1638), which calls `MqttDisconnect()` (`W` 1650) -> `MqttClient.disconnect()` (`M` 535-538) with no argument.
Tasmota's PubSubClient declares `disconnect(bool disconnect_package = false)` (`PSC.h` 186) and sends the MQTT DISCONNECT packet only when it is true (`PSC` 866-872), so the TCP
connection is closed without one. **The broker therefore publishes the will `tele/<topic>/LWT = Offline` (retained, QoS 1; `M` 1631-1638) on every software restart**, about 2 s after the
command (the restart_flag countdown) and just before the device goes dark.

Live 2026-10-30 agrees: Offline ~2 s after `FileUpload` Done (08:48:30 -> 08:48:32), Online ~5 s later, and Offline before each reboot of the staged OTA. Earlier notes in this
repository (`docs/research/tasmota-minimal-and-ota.md` section 6, spec 9) said "clean disconnect, no Offline"; they were an inference from MQTT 3.1.1 semantics, not from this library.
The simulator now drops the connection uncleanly in `reboot()` (every restart, OTA reboots included).

Consequences: health sees Online -> Offline -> Online for every restart; "went offline" alone is not a failure; an Offline during a transfer or an OTA is expected. `Device.Close` (test shutdown) still
disconnects cleanly so that closing a fleet does not fire wills.

## 6. What stays unverified

- Type 1 success on a real device (no ESP32 with a dual-OTA layout was tested); only Error 2 on the safeboot layout was seen live.
- The empty `?` after a finished transfer: `MqttFilePublish` always publishes (`F` 79), so an empty message arrives on `stat/<topic>/FILEDOWNLOAD`; the simulator does the same (not seen live).
- The `_1` garbage message of the stray-`?` run (not explained by the source read).
- Whether `Update.begin()` can fail for reasons other than size; the simulator assumes it succeeds when head_room is enough.

## 7. WebGetConfig and an unreachable firmware server

`WebGetConfig <url>` downloads synchronously in the web command handler (`xdrv_01_9_webserver.ino` 4510-4588, status texts at 4264). When the device cannot reach the server it answers `{"WebGetConfig":"Connect failed"}` after the connect timeout and neither restarts nor changes settings. The simulator does this under `fw_unreachable` (the default wait is the 66 s of the OTA connect attempt, scaled).

## 8. Which RESULT answers which command (mqttcmd)

`mqttcmd` accepts a `stat/<topic>/RESULT` as the answer when a top-level key names the command (case-insensitive, same index; `POWER` counts as index 1, index 0 takes any). Read against `support_command.ino` at v16.0.0:

- `CmndModule` answers with the command name as key (`S_JSON_COMMAND_NVALUE_SVALUE`, `Module2` for index 2), `CmndModules` with `"Modules"`, `CmndGpio` with `GPIOn` or `GPIO` keys (`Gpio`, `Gpio 1`, `Gpio 10`, `Gpio 255`). All match by name.
- `CmndTemplate` answers `TemplateJson()`: `{"NAME":..,"GPIO":[..],"FLAG":..,"BASE":..}`, without the command name. `CmndGpios` publishes its lines through `ShowGpios` and then `ResponseClear()`s. A bare `Template` read is matched by its shape (`NAME` and `GPIO`; `templateShape`, #327), and a refused write answers `{"Template":"Invalid JSON or Bad Chip Type"}`. `Gpios` cannot be read automatically over MQTT; only `DoLoose` (console) takes its first RESULT.
- Light writes (#813): `Color`, `Color1`, `Color2`, `Channel<n>`, `Dimmer` and `Dimmer0` to `Dimmer4` (an index above 4 counts as 1), `HSBColor` and `HSBColor1` to `HSBColor3`, `White` and `CT`, each with an argument, publish no answer of their own. Their handlers end in `LightPreparePower` -> `ResponseLightState(0)` (v16.0.0 `xdrv_04_light.ino`: `CmndSupportColor` 2774, `CmndWhite` 2800, `CmndChannel` 2850, `CmndHsbColor` 2885, `CmndColorTemperature` 2965, `CmndDimmer` 3068-3077; the same in 12.5.0, 13.4.0, 14.4.1 and 15.6.0), which writes the whole light state: `POWER`, `Dimmer`, `Color`, `HSBColor`, `White`, `CT` and `Channel` as an array (1460-1540; with `SetOption68` one `Channel<n>` key per channel, unlinked RGB and white `Dimmer1`/`Dimmer2`). Every light change publishes that same message: another client's command, a rotary encoder (`support_rotary.ino` 202), the end of a `Wakeup` (1863-1866). So it proves nothing about the write, and for `Channel2`, `Color2`, `HSBColor2`/`3` and `Dimmer2`/`3` it does not even carry the command's key. `mqttcmd.Reply` names these writes `LightState`; the channel publishes `Status 11` after such a write, on the same topic and after the Gap, and takes only that STATUS11 as the answer (its `StatusSTS` holds the light state: `MqttShowState`, `support_tasmota.ino` 887-888), or a `Command` Error/Unknown for the write itself (a `Channel5` on a light with three channels: the handler writes nothing, `support_command.ino` 504-517). In a Backlog the `Status 11` is appended as the last part (the parts run in order, `CmndBacklog` 530-575). The bare reads (`Dimmer`, `Channel2`), `"?"` as the argument (a read, `support_command.ino` 460), `Color3` to `Color6` (`ResponseCmndIdxChar`, own key, 2771) and every other light command (`Scheme`, `Fade`, `Speed`, `Wakeup`: `ResponseCmnd*`) keep their own answer.
- `CmndGroupTopic` (`xdrv_02_9_mqtt.ino` 2029-2079 at v16.0.0, 1526-1576 at 12.5.0, the same in 13.4.0, 14.4.1 and 15.6.0) answers every form with `ResponseCmndAll` (`support_command.ino` 326-335): `{"GroupTopic1":"..","GroupTopic2":"..","GroupTopic3":"..","GroupTopic4":".."}`, the key built from the table's command name and the index, MAX_GROUP_TOPICS being 4 (`tasmota.h` 153). A bare `GroupTopic` is index 1 and matches `GroupTopic1`; `GroupTopic3` matches its own key. It writes only with an argument (`data_len > 0`), then compacts the four from index 1 without duplicates and restarts the device (`restart_flag = 2`); index 0 and above 4 answer nothing. TasmoFleet reads all four with the bare form (#1005).
- A failed command answers `{"Command":"Unknown"|"Error","Input":"<COMMAND> <args>"}` on RESULT. `Input` is compared with the command (first word, index stripped) so another poller's failure is not taken as ours; it is never returned or logged (for `WebPassword`, `MqttPassword` and the file commands it holds the secret).
- `Input` is the command in upper case, its index unless the index is 1, then a space and the argument (`CommandHandler`, `support_command.ino` 446-520 at v16.0.0): `STATUS 9` for `Status 9`, `STATUS9` for `Status9`, `STATUS` for a bare `Status`. A Status the device has no data for (Status 9 without energy monitoring) is such a failure, published on RESULT like every other (capture of 2026-10-18, `testdata/fixtures/mqtt/samples/stat-RESULT.txt`), never on `STATUS9`, which carries `StatusPTH` on energy devices. With `SetOption4 1` the failure goes to the command's name without its index, `stat/<t>/STATUS` (the naming rule of `support_command.ino` 517; derived, not captured). `mqttcmd` takes a Command object on a STATUS topic as a failure, never as data, and a Status failure answers a Status only when `Input` names that Status (the first word's index, else the second word), on RESULT, on `stat/<t>/STATUS` or on its own `STATUSn`; a Status 8 failure never answers a Status 9, and a failed `Status1` (its `Input` reads `STATUS`) times out instead, which is accepted because Status 1 always answers (#1209).
- `WebPassword` and `MqttPassword` echo the new password in clear in their RESULT: the reply of any command `cmdpolicy` marks `Redact` is scrubbed before it leaves the channel.
- A failure reply (`Command` Unknown or Error) without an `Input` is accepted as the answer of the command in flight (nothing says whose it is); with an `Input` it must name the command, so another poller's failure is not taken as ours.
- `Delay` answers when it runs (`CmndDelay` ends in `ResponseCmndNumber`, `support_command.ino` 655-670 at v16.0.0, the same in 12.5.0 to 15.6.0), but the part behind a `Delay N` runs N x 100 ms later (N from 2 to 3600; `Delay -1` waits for the next full second). The channel ends a Backlog 600 ms after the last reply, so such a Backlog, or one with a part whose answer the channel cannot match (`State`, `Gpios`), may return a partial merge. Callers that need every effect read it back. The channel then keeps the topic while the parts that still owe their reply run: it drops every message that matches a part, for 600 ms plus the Backlog's Delay sum after each one while a part still owes its reply and 600 ms after that, 10 s (`BacklogMax`) at most, so a late reply (or the `stat/<t>/POWERn` that follows a Power part's RESULT) cannot answer the next command (#1362). That plain `ON`/`OFF` echo (`MqttPublishPowerState` with SetOption90 0, after the JSON reply on RESULT or, with SetOption4 1, on the same topic) never counts as a part's answer, so in `Backlog Power1 OFF; Delay 10; Power1 ON` the echo of the first part does not stand in for the second. A Backlog whose parts have all answered is released at once, unless it has a Power part: then the channel holds the topic 600 ms after the last reply the same way, because the echo of the last Power part comes after its RESULT (#1696). A Delay longer than `BacklogMax` is not covered, on purpose: `Delay` accepts up to 3600 (6 minutes), and a hold that long would block every other command to the device, so the hold stays bounded by `BacklogMax`.
- Commands that can run other commands (`Json`, `Publish`, `Publish2`, `Rule` with a rule text, `RuleTimer`, `If`, `WebSend`, `WebQuery`, `DevGroupSend`, `LoRaCommand`, `Br`, `Script`, `UfsRun`, and a `Template` with `CMND`) are refused by the channel, because they could send `Status 0` (`executors` and `ruleSwitch` in `internal/mqttcmd/correlate.go`). The console keeps them only for devices reached over HTTP, where `cmdpolicy` asks an admin to confirm.
- `CmndBacklog` strips leading `Backlog` words from every part (case-insensitive, no space needed; `support_command.ino` 550-557). `cmdpolicy` classifies a part after the same stripping; `mqttcmd` refuses any part that starts with `backlog`.
