# Discovery: untrusted candidates and the admin's confirmation

Scope: `internal/discovery`, `internal/store/discovery.go`, `internal/web/discovery.go`.
Review findings are judged against this document. Every claim has a test.

Setting names are given without the `TASMOFLEET_` prefix, which the environment requires (the env file accepts both; see [configuration](../configuration.md)).

## Model

A **candidate** is a claim from the network: an MQTT message on
`tasmota/discovery/<MAC>/config`, a `stat/<topic>/STATUS5` reply to discovery's own
query (spec 11.3a), or the answer to a scan probe. Any host in the
device networks (and any MQTT publisher) can claim any MAC, name, topic or IP.
A **proposal** is a stored candidate. It never carries credentials.
A **version** is a SHA-256 digest (full length) over everything an admin sees and `Accept` applies
(kind, MAC, address, port, existing device, name, topic, full topic).

## Invariants

| ID  | Invariant                                                                                                                                                                                                                                                 |
| --- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | Discovery never creates a device. Only `Accept` (admin) does, through `inventory.Create`.                                                                                                                                                                 |
| D2  | An existing device changes only through `inventory.Upsert` (its identity rules decide) or through `Accept`. Candidate topic, full topic and name are never merged into a record matched by MAC.                                                           |
| D3  | What `Upsert` refuses becomes a proposal: `ErrNeedsVerification` is `address-change`, `ErrIdentityMismatch` is `conflict`. A conflict cannot be accepted.                                                                                                |
| D4  | Fields are sanitised before storing (control characters, length, topic charset, MAC format, topic MAC equals payload MAC, payload at most 16 KiB). Addresses outside `DEVICE_NETWORKS` (per the dialer rule) never become proposals; such a claim is kept in the in-memory topic table (bounded, D12) and evaluated again when `DEVICE_NETWORKS` changes, only if it is at most 1 h old and no newer sighting of its MAC is stored (#45).                                   |
| D5  | A scan checks every CIDR against `DEVICE_NETWORKS` and the 1024 address cap before any packet. Loopback and link-local are skipped unless a device network names them explicitly. Probes carry no credentials, 16 in flight, 2 s, one retry on timeout.  |
| D6  | MQTT work is bounded: payloads over 16 KiB are dropped before queueing, messages are coalesced per MAC, at most 4096 messages and 8 MiB queued, one evaluation per MAC per 15 s (the rate table never resets: entries expire, a full table refuses new MACs), one worker. Proposals are capped at 500 visible **per class** (unknown devices versus address-change and conflict, so fake MACs cannot hide the spoofing signal) and expire after 30 days without a sighting. |
| D7  | `Accept` of a proposal applies only the version the admin saw (`AcceptVersion`). A newer sighting with other content has another version and the old confirmation fails with `ErrStale`. Accept and the evaluation of sightings share one lock, so the proposal cannot change between the check and the write. The web form always sends the shown version and refuses a POST without it. `Dismiss` and `Undismiss` (Ignore, Ignore selected, Show again) check the same version under the same lock and refuse a missing or stale one (#745): proposal numbers are reused after a row is deleted, so the number alone can name another device than the one on the admin's screen. |
| D7a | **Superseded 2026-10-20** (over-restriction audit #13): accepting an address change no longer asks for an "I checked that this is the device" checkbox. The server decides: Accept probes the new address itself. If it answers with the device's MAC and the device has no web password, the move is applied; everything else asks for the confirmation of D8, and D7 still ties the accept to the shown version. | `TestAddressChangeNeedsNoCheckbox` |
| D8  | An address change is applied only by an admin's `Accept`, and discovery never binds a MAC to a device that has none (`MoveRefusal`, `ErrNotAcceptable`, no Apply button, the page says why). Accept probes the new address without credentials right before the write. **Applied without a question** is only a device without a web password whose new address answers over HTTP with the MAC of the candidate and of the device. **Everything else asks the admin** (`UnprovenMoveError`, #1338): a device with a web password always (a genuine one cannot answer a credential-less probe, so an answer carrying the MAC is no proof but a sign of another host, and the move hands it the stored password), and a device without one whose new address HTTP did not prove (timeout, no connection, 401, commands off, an answer without a MAC, any other error; an unknown error is read as the one that says least). Each of them is asked over MQTT, a device with a web password whatever HTTP answered (the host that is checked must not decide whether the topic can refuse): `Status 5` on its stored topic through the check that hears every reply (`MQTTVerifier`, `Prober.VerifyMACOverMQTT`, T19 of [mqtt-transport](mqtt-transport.md)), at most 15 s. **A proof over MQTT never applies an address by itself**: it shows who is on the topic, not which host TasmoFleet reaches at the address. It is a proof only when exactly one device answered, with the candidate's MAC, and reports the address on any of its interfaces (compared as addresses without a zone, unset ones dropped, MAC and address not paired per interface: discovery may announce the Wi-Fi MAC with the Ethernet address); the question then says so and offers "Apply"; otherwise it says that there is none and offers "Apply without proof", also when a host answers with the MAC of a device that has a web password and asks for none. The question names the device, the target (`address:port`) and what goes there: the stored web password, or, without one, the settings and passwords written over HTTP later. **The confirmation** is a token the server holds, bound to the proposal, its version (D7), the target, the kind of device, whether its question showed the proof over MQTT, and the stored device it was about. The stored device (`UnprovenMoveError.Record`, `WithRecordShown`, which only restricts): an HMAC-SHA256 with a random key of this process over ID, name, address, port, MACs, topic, full topic, web user and web password, so an answer given after any of them was edited, or after discovery moved the device, asks again, unless the address needs no question (no password, proven over HTTP); keyed, because the token must hold nothing a password can be guessed against. A token without it is no confirmation. A restart forgets every question; an answer to one, or to an expired one, counts as no answer: the page asks again and says why, unless the address needs no question (no password, proven over HTTP). The kind: for a device with a web password only `inventory.WithUnverifiedMoveConfirmed` counts, for one without only `discovery.WithMoveConfirmed`, never either; the kind is fixed in the token when it is asked, so a password stored or removed meanwhile asks again. The proof: an answer to the question that showed it does not count when it is gone in the confirmed request (`WithProofShown`, which only restricts), and the question without it is asked; an answer to that one covers both. What HTTP found is not bound (a timeout and no connection alternate). Every check runs again in the confirmed request, and its audit row carries `mac_unverified`, also after a proof over MQTT. **No confirmation overrides a refusal**: another MAC over HTTP (`ErrOtherMAC`, also from the second check that the inventory does for a device with a password), another device on the stored topic (`ErrTopicShared`: a second reply and one reply with another MAC or none cannot be told apart), another address reported over MQTT (`ErrOtherAddress`), a device that changed since Accept read it (`ErrStale`, the snapshot whose topic was asked included), an address outside the device networks, no `Verifier` at all (`ErrNotAcceptable`: no verifier means no discovery move). The audit of a refusal carries the fixed sentence, nothing a device reported; the page shows reported addresses only parsed and without a zone (which is free text), and links the Edit page, the way that stays open to the admin. A request that ended (also by its deadline, which looks like a timeout of the device) neither asks nor moves; the end of the 15 s is "nothing learnt". Tests: `internal/discovery/acceptmove_test.go`, `internal/discovery/acceptrecord_test.go`, `internal/web/discovery_move_test.go`, `TestADeviceReachableOnlyOverMQTTIsMovedOnConfirmationAfterItsProof`. |
| D9  | The write is a compare-and-set (`inventory.UpdateIf`): if the device changed after Accept read it (rebound, edited, deleted), nothing is written (`ErrStale`). When discovery moved a device to an address that proved its MAC, the device's other open address-change proposals are dropped; one that still holds is proposed again by the next sighting. `inventory.UpsertExisting` never creates, so a device deleted between lookup and write is not resurrected (D1). |
| D10 | Admin only. Scan start/cancel/end, accept and dismiss are audited; refused ranges too. The lookup of the Add page (`?why=`, #713) is admin only and read only: it sends nothing to a device or the broker and stores nothing.                                                                                                                                                                  |
| D11 | A dismissed proposal stays hidden while its content is unchanged (retained messages replay at every reconnect) and reappears when it changes. The Add page says so at "Show ignored" and in the lookup, with the 30 days after which an unseen proposal is deleted.                                                                                                            |
| D12 | MQTT-only sightings (LWT, STATE, INFO) never become a proposal: they carry no MAC. Discovery asks such a topic for its MAC with one `Status 5` over MQTT (never `Status 0`, safety rule 2) only while the topic is unresolved and online, at most once per topic per 10 min, one command at a time and at least 1 s apart for the bus, after 30 s online. Each query is audited (`discovery.identify`) and `DISCOVERY_MQTT` off stops them. At most 1024 unresolved topics are kept (oldest dropped). A fake LWT flood therefore costs at most one small command per second. |
| D13 | A `STATUS5` reply is used only for the exact topic discovery asked, within 30 s of the question, while it is still unresolved; it is a claim like a discovery config (D4 sanitising, D2/D3 identity rules). Replies to tasmofleet's own HTTP probes of inventory devices (Tasmota mirrors them on MQTT) are ignored. |
| D14 | A scan sighting never overwrites the topic or full topic a MQTT sighting stored for the same MAC (topic and online state of a device seen on MQTT come from MQTT); a MQTT sighting keeps the port a scan found. |
| D15 | Accepting a proposal whose topic's last LWT is `Offline` skips the MAC check (nothing is sent anywhere). The fleet default password still needs a proven MAC, so for such an accept it is withheld: the device is stored without it and the audit row carries `default_password_withheld`. Every accept without MAC proof carries `mac_unverified` in its audit row. A check answered with 401 (`tasmota.ErrAuth`) adds nothing: Accept returns `ErrNeedsPassword` with the address only, the proposal stays, no probe starts and the default password is not sent (#1110; pinned by `TestAcceptOfADeviceThatAsksForItsPasswordCreatesNothing` and `TestAcceptWithoutPasswordOfAnUnansweredCheckStaysUnverified`). Before the first probe of a device without identity that comes online (an MQTT trigger anyone can publish; the probe carries the stored credentials) its stored address is asked the credential-less Status 5: another MAC than the stored one refuses the probe (`discovery.identify_refused`); a device with a stored MAC **and a stored password** whose address cannot prove the MAC (refusal, 401, timeout) does not get the password on this trigger (`discovery.identify_unverified`, retried every 10 min; acceptMove rule, audit row 14); without a password the probe runs. A device without a stored MAC is probed at the address the admin bound with its password (add form, import, edit; the health poller sends them there as well), and the probe binds no MAC (an automatic `Prober.Refresh`, actor "", never writes one; only a person's refresh binds, #65; pinned by `TestRefreshBindsTheMACOnlyForAnAdmin`); `discovery.reprobe` records the MAC that answered. Re-probing a stored device that comes online without identity uses the stored record, at most once per device per 10 min, and never changes its MAC; its topic follows the device only under the refresh rules (spec 5, Refresh identity). |
| D16 | A discovery config that names a stored device's topic with a MAC outside that device's set (main and Ethernet MACs; a device stored without a MAC has nothing to compare) is an unverified claim, and marks nothing (`Options.OnTopicClaim`, #876): any publisher on the discovery topics can make it, and under a strict per-device ACL one device's login could otherwise push every other device off MQTT. It only flags the device for the broker reader (a non-blocking queue; the discovery worker never waits and sends nothing), whose next pass asks the topic once through the router's own check, `Status 5` over MQTT hearing every reply (T19 of [mqtt-transport](mqtt-transport.md)): only a second reply or another MAC heard there marks the device. At most one check per device per 10 min. The MAC comparison here only keeps every device's own boot config from costing a check; it decides nothing. It runs before the claim is judged, so an address outside `DEVICE_NETWORKS`, or a MAC that belongs to another stored device, does not hide it. The proposal logic is unchanged; the conflict proposal stays the visible record. |

## Residual risks (MQTT-first, review 2026-10-26)

- **Topic claims.** Any broker publisher can claim a topic for a MAC (as with
  `tasmota/discovery` before). Since D14 the MQTT topic of a proposal wins over a
  scan sighting, so a spoofed claim for a MAC that a scan found can put a wrong topic
  into the proposal, and an accept stores it; MQTT health would then follow the wrong
  topic until an admin fixes it. Accept shows the topic before it is applied, and a
  broker ACL (below) removes the risk. Low.
- **Unverified accept.** A device accepted while offline is bound to the claimed MAC
  without proof (`mac_unverified`); nothing secret is sent, and the first probe checks
  the MAC first. A device whose check answers 401 is not accepted at all (D15, #1110).
  A host that answers no Status 5 without credentials (a
  password-protected impostor) is probed with the stored password only if the admin set
  one for it. Low. Since #65 every `Prober.Refresh` (manual, accept, reprobe) sends `Status 5`
  first, without credentials, and refuses a device with another MAC before any further command.
  Only a device that asks for a password (401) gets that one `Status 5` again with the stored
  password before its MAC is known (as with the health poller, which also sends it to the
  stored address). A device stored without a MAC (import) has nothing to compare and is probed at the
  address the admin set; a person's refresh then binds the reported MAC, an automatic one
  (reprobe) does not (D15). Minimal firmware answers no Status 5: a refresh of a device with a
  stored MAC that runs it is refused and keeps the stored identity, right after its `Status 2` (which goes
  out with the password if the device asked for one). Low.
- **Topic table eviction (L2, review of #66).** Past 1024 tracked topics the oldest is
  dropped, and a dropped topic that reappears can be asked again before its 10 minutes are
  up; the bus-wide limit of one query per second still holds. A spoofed discovery config
  that names a real topic marks it as resolved, so that topic is not asked (its own
  discovery config or a scan still finds it). Low.
- **Kept outside-networks claims (review of #82, #45).** A claim refused only for its
  address is re-evaluated when the device networks grow. Its address can be stale: the
  claim is used only up to 1 h after it was seen (older: the topic is asked again with
  Status 5), a newer stored sighting of the MAC wins, and the claim is dropped when the
  topic becomes an inventory device. Within that hour a device that moved without a new
  message can still be proposed at its old address; Accept checks the MAC there (D8,
  D15 for offline topics). The re-evaluation sends no MQTT command, but the inventory
  rules may probe the claimed address without credentials for a known MAC, as for any
  sighting. Low.
- **Synchronous MAC check (L4, review of #66).** The credential-less Status 5 before a
  reprobe runs on the discovery loop; at Attach, many devices without identity coming
  online at once delay the processing of queued messages by up to one HTTP timeout each
  (bounded by once per device per 10 minutes). Nothing is lost, the queue is bounded. Low.
  `Accept` of an address change holds the lock of the evaluation of sightings during its
  checks (D7, #1338): up to 10 s over HTTP and 15 s over MQTT, and for the confirmed move of a
  device with a web password up to 10 s over HTTP once more (the inventory's own check), about
  35 s in all. Meanwhile the discovery loop waits with the next sighting, and so do the Accept,
  Ignore and Show again buttons of other admins. The reply over MQTT does not pass that loop,
  so the wait cannot turn into a deadlock. The request survives it (the server has no write
  timeout). Low.
- **A move that HTTP did not prove (#1338).** A move confirmed without proof, or after a proof
  over MQTT, means that later HTTP traffic for this device goes to a host whose MAC was never
  proven over HTTP: whoever holds that address. With a web password that is the password (the
  question says so). Without one, "it sends nothing secret" holds for the web password only:
  the restore upload and the backup of files over HTTP check the MAC at the address first, but
  every other write over HTTP (the Settings form, the console, bulk commands, Make compliant,
  templates) does not, so a secret it writes over HTTP while MQTT is not usable (an
  `MqttPassword`, say) reaches that host. This holds for every stored address (a DHCP lease
  handed on), not only for one that came from here, and is #1395. The question says it for a
  device without a password. Medium.
- **A forged reply blocks Apply (#1338).** Whoever may publish on `stat/<topic>/STATUS5` (or
  answers on the topic) can make the check hear a second reply or another address, and no
  confirmation overrides that. Accepted: it moves nothing, the refusal names the cause, and the
  admin can set the address on the device's Edit page. A broker ACL (below) removes it. The
  same publisher can forge the proof, not only of a device that does not answer itself: a flood of
  junk replies can push the genuine reply out of what the check hears, and with it a refusal. That is
  why a proof over MQTT only changes the question. A forged LWT `Offline` before the first reply ends
  the check as "nothing learnt" and turns a refusal into "Apply without proof": "no confirmation
  overrides a refusal" (D8) holds only for a check that was heard. Low.
- **A forged move hides the genuine proposal (#1338).** A forged announcement together with a host that
  proves the MAC over HTTP can remove the open proposal row of the genuine address (D9). Low.

## Deployment

- **Broker ACL.** Only Tasmota devices should be allowed to publish
  `tasmota/discovery/#`. Without an ACL, any host that can reach the broker can
  publish discovery messages: it can fill the proposal list, and it can trigger
  the documented automatic move of a credential-less, MAC-bound device
  (`inventory.Upsert` accepts an address whose probe answers with the device's
  MAC; any host can answer so). Set `message_size_limit` (for example 64 KiB) on
  the broker as well.
- A device with a web password is never moved without an admin's confirmation that names the
  address its password goes to (D8), so the automatic move above affects only devices without
  a WebPassword; consider setting one.
