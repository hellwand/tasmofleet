# MQTT ingest: threat model and bounds

Scope: everything tasmofleet accepts from the MQTT broker (`internal/mqttbus`, the
known-device index in `internal/app/mqttknown.go`, consumers health and discovery).
Further findings are judged against this document. A finding is valid if it breaks a
claim below or shows a residual risk worse than stated.

## Attacker model

- **M1, any IoT host.** It can publish to the broker. Tasmota devices share broker
  credentials, so one compromised device, or anyone with the `tasmota` password, can
  publish any topic and set the retained flag. It cannot read tasmofleet's memory or the
  database.
- **M2, a spoofing device.** An M1 attacker publishes on the topics of a managed device
  (`tele/<topic>/LWT`, `stat/<topic>/STATUS*`, `tasmota/discovery/<MAC>/config`).
- MQTT carries no authenticity. tasmofleet never treats an MQTT message as proof of
  identity or as permission: discovery only creates proposals, and address moves of
  credentialed devices need an admin ([discovery D8](discovery.md), [system-settings S12](system-settings.md)).

## Mechanism

1. **Payload cap**: messages over 256 KiB are dropped before any parser
   (`payload_too_large`).
2. **Bounded topic grammar**: only the suffixes tasmofleet uses are decoded (LWT, STATE,
   SENSOR, INFO1-3, RESULT, UPGRADE, STATUS + 0-2 digits, POWER + 0-2 digits, FILEDOWNLOAD,
   FILEUPLOAD, command replies (one upper-case name up to 32 characters that does not end
   in a digit, #632), discovery config). Everything else is ignored. The number of
   decodable suffixes is bounded by the name pattern and by the per-key and unknown-pool
   caps, not by a short list.
3. **Retained replay cache** (the cache only serves consumers that subscribe after the
   retained burst; live dispatch to handlers never depends on it). Tasmota publishes its
   LWT retained, but the broker clears the flag when it delivers the message live to a
   connected subscriber, so **every LWT is cached, retained flag or not** (an empty
   payload clears it; no other kind is cached live) and replayed as retained. Live LWTs
   use the same budgets and reservations as retained ones. A subscriber's replay runs
   under its own mutex, so a live message is never delivered before the replay finishes
   (#161). Handlers must not block:
   - sizes count **topic + payload** bytes; every path (new, overwrite, clear,
     reclassify) goes through one remove+add routine;
   - **one canonical key**: classification and storage both use `mqttbus.DeviceKey`
     on the decoded message (exact bytes; inventory values are mapped with
     `TopicKey`/`MACKey`). Decoding is injective: only canonical topics decode;
   - **per-device reservations**: a message the known-device index attributes to an
     inventory device is accounted under that device's key (`topic:<topic>`, or
     `mac:<MAC>` for discovery). Each key holds at most 32 topics and 256 KiB. Known
     entries are never evicted. A known message beyond its key's reservation is treated
     as unknown (`device_reservation_full`). There are at most 4096 keys
     (`known_keys_full`, far above any homelab fleet);
   - **unknown pool**: 1024 topics / 4 MiB shared, oldest evicted first
     (`unknown_evicted`); an entry larger than the pool is refused (`unknown_too_large`);
   - drops and evictions are counted in `tasmofleet_mqtt_dropped_total{reason}`
     (Grafana panel).
4. **Known-device index** (app): an in-memory set of inventory topics and MACs. It is
   rebuilt at start, on every inventory change event and every minute, and then the bus
   re-classifies all cached entries (`Reclassify`), so removed devices lose and added
   devices gain their reservation. **Fail closed**: if the inventory cannot be read, the
   index becomes empty, and every topic competes in the unknown pool until the next
   successful refresh.

## Claims (each with a test)

| # | Claim | Test |
|---|---|---|
| Q1 | junk topics (1e5) never evict a managed device's cached LWT | `TestJunkTopicsCannotEvictInventoryDevices` |
| Q2 | spoofed topics on one device's prefix use only that device's reservation | `TestSpoofedKnownTopicsStayInOneReservation` |
| Q3 | accounting is exact after overwrite, clear and class-change churn; no pool exceeds its budget | `TestAccountingSurvivesOverwriteChurn` |
| Q4 | topic length counts against the budget | `TestTopicLengthCounts` |
| Q5 | reservations follow the inventory (removed loses, added gains) | `TestReclassifyFollowsInventory` |
| Q6 | handlers receive every message regardless of cache state | `TestDispatchUnaffectedByCacheLimits` |
| Q7 | oversized payloads reach no handler and are counted | `TestOversizedPayloadIsDropped` |
| Q8 | unbounded digit suffixes are not decoded | `TestSuffixDigitsAreBounded` |
| Q9 | an unreadable inventory yields an empty index (no stale reservations) | `TestKnownIndexEmptyKnowsNothing` |
| Q10 | discovery messages are attributed by MAC, others by topic | `TestKnownIndex` |
| Q11 | one key function: classification (Options.Known via `TopicKey`/`MACKey`) and storage (`DeviceKey`) use the same canonical key; every decoded topic re-encodes to exactly the raw topic under all FullTopic patterns | `FuzzDecodeIsCanonical` |
| Q12 | non-canonical spellings (lower-case MAC in discovery, empty/extra levels, case-changed suffix) do not decode, so one logical device cannot hold several reservations | `TestDiscoveryMACMustBeCanonical`, `FuzzDecodeIsCanonical` |
| Q13 | a live (non-retained) LWT is replayed to a later subscriber; an empty one clears; other live kinds are not cached; budgets unchanged | `TestLiveLWTIsReplayedToLateSubscriber`, `TestEmptyLiveLWTClearsTheCache`, `TestLiveNonLWTIsNotCached`, `TestLiveLWTsKeepTheSpoofingBudgets` |
| Q14 | the replay precedes concurrent live messages | `TestReplayPrecedesConcurrentLiveMessages` |

## Accepted residual risks

- **R1, spoofed content.** M2 can publish a false LWT/STATE for a managed device. Health
  may then show a wrong state until the next HTTP poll or genuine message. This cannot be
  fixed without broker-side authorization. Identity read over MQTT is bounded by R6 (#682); OTA decisions run
  `Guard` on the update job's own read.
- **R2, reservation squatting on a device's own topics** (includes spoofing *within* one
  device's reservation: any publisher can write `tele/<victim>/...`; covered by R1 until
  broker ACLs exist). M2 can fill its victim device's
  32-topic / 256 KiB reservation with junk. The genuine messages then fall into the
  unknown pool and can be evicted from the replay cache. This affects only that device's
  replay after a consumer restart; live dispatch and HTTP polling are unaffected.
- **R3, unknown pool churn.** M1 can keep the unknown pool full, so proposals for genuinely
  new devices may arrive only live (no replay). Discovery still sees live messages.
- **R4, message rate.** There is no rate limit per publisher (the broker does not tell
  tasmofleet who published). CPU per message is bounded (payload cap, cheap index lookup
  without database access).
- **R5, spoofed firmware version (#87).** M2 can publish a false `tele/<topic>/INFO1` (also
  retained) or answer tasmofleet's `Status 2` question over MQTT before the device does.
  Effect: the version, and for a Status 2 answer the hardware, shown for a device that no
  HTTP probe has identified. Bounds: MQTT only writes a device with `identity_at` unset (the
  store refuses otherwise; an OTA preflight and every HTTP probe set it), takes only the
  version from an INFO1 and only when the hardware is unknown, never an image or variant, and
  refuses minimal/safeboot images in a Status 2 answer. A Status 2 answer counts only within
  30 s after our question. Nothing flashed depends on it: the OTA engine probes the device
  over HTTP before it plans, and `Guard` checks that identity. The first HTTP probe replaces
  whatever MQTT said. Broker ACLs (below) close it at the source. Since #686 one more read
  trusts an INFO1: a device whose address answers `Status 2` with Unknown (minimal or safeboot
  firmware, which have no `Status 4` and no `Status 5`) is named by the INFO1 seen on its topic
  since its last boot, when the device is usable over MQTT and no other device answers on its
  topic (T19, #852), before its main page is read. Bounds: the INFO1's version must equal the
  version of the address's bare `Upgrade` reply (every probe requires a readable reply), and inside an update
  job an image that is not the intermediate image of the chip family the job read at its
  preflight stops the job (`ErrFamilyMismatch`). Outside a job a forged INFO1 with the right
  version can name minimal (ESP8266) for a device in ESP32 safeboot or the reverse; `Guard`
  checks the stored family against the artifact's header and file name, not against the chip
  itself, so this is the same trust as an update pinned to MQTT, which reads its INFO1 the
  same way. Broker ACLs close it at the source.
- **R6, spoofed identity answers (#91, #682).** The identity probe of a device the router reads over MQTT (Refresh
  identity, the background identity refresh, discovery's follow-up) asks `Status 5`, `Status 2`, `Status 4` and its
  facts on the device's topic (mqtt-transport.md T20). M2 can answer. Bounds: the `Status 5` check hears every reply
  within 1.5 s and goes on only on exactly one reply with a stored MAC, so M2 answering beside the device marks the
  topic and the probe goes to the address; M2 answering alone, with a MAC of the stored set, or leaving the `Status 5`
  to the device and answering a later `Status 2` or `Status 4` first (each read after the check hears one reply), can
  feed a false version, chip, flash size or language, which the update page selects firmware by. That gives M2 nothing new: a
  client with write access to `cmnd/<topic>/` can send `OtaUrl` and `Upgrade` to the device directly, and the broker
  ACL closes both at the source. Only a live answer on the device's own `stat/<topic>/STATUSn` counts (retained ones
  never); the probe binds no MAC, never takes the topic from an answer, refuses an answer that names a minimal or
  safeboot image, and the store writes only while the device still has the topic that was asked. The DeviceName
  follows the answer under the rule of an HTTP refresh (#125); a false one shows as the "Name on the device" notice,
  or renames a device whose name TasmoFleet filled in itself. `Guard` runs before every flash on the update job's own
  read. Low with a broker ACL; without one, as low as the direct `Upgrade` it adds nothing to.

## Recommendation (operations)

Configure **broker ACLs** so each Tasmota device can only publish under its own topic,
and only tasmofleet/Home Assistant can read everything. That removes M1's ability to
spoof other devices (R1, R2) at the source. Mosquitto: one user per device, or pattern ACLs
with `%u`/`%c` (a tested rule set: [broker ACL guide](../mqtt-broker-acl.md)). Until then, treat MQTT as untrusted input; tasmofleet does.
