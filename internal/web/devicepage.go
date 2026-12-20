package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The device overview (#145, mockups in docs/design/device-overview): a row of live tiles, the
// relay box, Identity next to Connection and one Activity list. The live part (tiles, relay box,
// Activity, header, offline banner) is rebuilt by GET /devices/{id}/live whenever the device
// changes (#126); the Identity card is never swapped because it holds answers and notices.

// deviceOverview is the view of GET /devices/{id}.
type deviceOverview struct {
	Tabs     deviceTabs
	Base     string
	CSRF     string
	Updating *jobView // an operation holds the device: it is silent on purpose
	Live     liveView
	Stab     *stabCard // nil without the stability store
	Ident    identCard
	Loc      *locCard // what the device's location expects (#1342); nil when it expects nothing
	LocGone  bool     // live refresh: the page shows a Location card that is no longer wanted, so its slot goes back empty
	Conn     connCard
	// Addr is the top of the Connection card: the address TasmoFleet uses and the IP the device reports. Shown even
	// when the paths could not be read (Paths nil).
	Addr     []ui.KVRow
	Paths    *pathCard // nil without the transport service
	Activity devActivity
}

// liveView is the part of the overview that follows the device: tiles and the relay box.
type liveView struct {
	ID   model.DeviceID
	Base string
	CSRF string
	// Off dims the region: the device does not answer, what shows is its last reported state.
	Off bool
	// ReadsOff is the reason Refresh identity is disabled (the device's HTTP API is off and nothing else reads
	// it), "" otherwise. The live refresh swaps the Identity card only when what it shows changed (#1003), not for
	// this, so live.js follows this (#659).
	ReadsOff string
	// Limited is the variant ("safeboot" or "minimal") of a device on limited firmware: the banner at the top of the
	// region says so (#1328). The region is swapped on every live refresh, so the banner goes when the device runs a
	// regular build again. "" while an operation holds the device: the Updating banner explains the silence then.
	// UpdateHref is the banner's link to the update wizard, "" when Updates are off.
	Limited, UpdateHref string
	Tiles               []tile
	Box                 *relayBox // nil: the device has no relays
	// Sensors replaces the relay box on a device without relays
	Sensors *sensorBox
	// ActSig is devActivity.Sig of the same answer: the next refresh sends it back.
	ActSig string
	// LocSig says that the page has a Location card (#1342), whose signature the next refresh sends back too.
	LocSig bool
}

// tile is one stat tile of the top row. A tile that does not apply is not built at all, so the
// row never has holes.
type tile struct {
	Key, Label, Value, Sub string
	Tone                   ui.Tone // colour of the value
	Word                   bool    // the value is a word, not a number (ui.InfoTileData.Word)
	Bar                    int     // Wi-Fi signal quality 0..100; 0 draws no bar
	BarTone                ui.Tone
	SubPrefix              string    // "Last restart ": the sub line is this text and the time At
	At                     time.Time // zero: the sub line is just Sub
	AtText                 string    // the fallback text of At (StampRelative), for a page without JavaScript
	Fix                    bool      // "Make compliant…" for this device
	Mask                   bool      // a reading the pixel comparison cannot reproduce
}

// info is the tile as ui.InfoTile draws it; stale says the values are what the offline device last reported.
func (t tile) info(stale bool) ui.InfoTileData {
	d := ui.InfoTileData{Key: t.Key, Label: t.Label, Value: t.Value, Tone: t.Tone, Word: t.Word, Mask: t.Mask,
		Bar: t.Bar, BarTone: t.BarTone, Hint: t.Sub, HintPrefix: t.SubPrefix, HintAt: t.At, HintAtText: t.AtText}
	if stale {
		d.Note = staleLabel(false)
	}
	return d
}

// relayBox is the box of relay switches. Right is the metering line of the box header.
type relayBox struct {
	Why     string // the switches are disabled for this reason: the HTTP API is off and nothing else carries a change (#645)
	Right   string
	Rows    []relayRow
	Enabled bool   // the switches can be used now
	Err     string // why the last switch failed (htmx switches show it in place)
}

// sensorBox is the Sensors box of a device without relays.
type sensorBox struct {
	Right string
	Cells []sensorCell
}

// sensorCell is one reading: "Temperature · BME280" and "12.4 °C".
type sensorCell struct{ Label, Value string }

// relayRow is one relay switch. Line is what shows under the name: the channel's watts when the
// device meters each channel, else On/Off.
type relayRow struct {
	N            int
	Name, Cmd    string
	Line         string
	On           bool
	Action, Aria string
}

// devActivity is the Activity box: the newest state changes and transactions of the device,
// merged. All is the complete, paged list.
type devActivity struct {
	Base string
	Rows []devActRow
	All  string
	// Sig identifies the rows. The live region names it in its refresh request, and a refresh whose
	// answer would carry the same rows leaves the box out (Unchanged), so the table is not redrawn
	// and does not flicker while nothing in it changed (#308).
	Sig       string
	Unchanged bool
}

// activitySig is a short fingerprint of what the Activity box shows.
func activitySig(rows []devActRow) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(strconv.FormatInt(r.At.UnixNano(), 10))
		if e := r.Event; e != nil {
			b.WriteString("|e|" + string(e.From) + "|" + string(e.To) + "|" + string(e.Source) + "|" + e.Detail)
		}
		if j := r.Job; j != nil {
			b.WriteString("|j|" + strconv.FormatInt(int64(j.ID), 10) + "|" + strconv.FormatInt(int64(j.BatchID), 10) + "|" + string(j.State) + "|" + j.LastError + "|" + j.Target() + "|" + r.Note)
		}
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// devActRow is one state change or one transaction. Exactly one of Event and Job is set.
type devActRow struct {
	At    time.Time
	Event *store.HealthEvent
	Job   *model.Job
	// Note is what a succeeded backup job says about itself (#882: the way it travelled and what it
	// holds), read from the job's last event when the row is shown; empty for every other row.
	Note string
}

// connCard is the Connection card: how TasmoFleet reaches the device and how the device is
// connected.
type connCard struct {
	Title string // "Wi-Fi" or "Ethernet": the card is the medium's; the paths card is "Connection" (#1112)
	Rows  []ui.KVRow
	// History is the signal of the last 24 hours and the Wi-Fi drops, with a sparkline: rows of a Wi-Fi device only.
	// Read at page load like the rest of the card (the live refresh swaps Stability, not this card).
	History []stabRow
}

// overviewRows is how many entries the Activity box shows; the complete list is one link away.
const overviewRows = 10

// historyView is the page of all activity of one device.
type historyView struct {
	Tabs  deviceTabs
	Base  string
	Rows  []devActRow
	Pager ui.PagerData
}

// identCard is the Identity card. "Refresh identity" swaps the whole card, so the rows show what
// the probe found and a failed probe leaves the button where it was.
type identCard struct {
	Base     string
	ID       model.DeviceID
	Rows     []ui.KVRow
	CanProbe bool // not while an operation holds the device
	Off      bool // dimmed: the device does not answer, so Refresh identity is disabled too
	// Why disables Refresh identity with a reason: the device's HTTP API is off and nothing else reaches it (#645).
	Why    string
	Notice string
	Error  string
	// NameOffer is the DeviceName the device reports while the stored name differs (#125);
	// "" shows nothing. Admins get the two answers, KeepOK says Keep can be saved.
	NameOffer string
	CanAnswer bool
	KeepOK    bool
	// FWR are the StatusFWR fields of Status 2 as the device sent them, Reading what TasmoFleet
	// derives from them (#289). FWRRead says the probe stored them at all.
	FWR     []fwrRow
	Reading []ui.KVRow
	FWRRead bool
	// CRWarn is the warning that the settings text area is nearly full; "" shows nothing.
	CRWarn string
	// Topic is the hint that MQTT writes to the device are held back by a topic collision (#1047); nil shows
	// nothing. It sits under the Group topics row (or the MQTT topic row): Rows[:TopicAt] above it, the rest below.
	Topic   *topicHint
	TopicAt int
	// Sig names what the card shows from the stored device (identSig); Changed: the live refresh carries the card out
	// of band (hx-swap-oob), because the page shows another Sig (#1003).
	Sig     string
	Changed bool
}

// whyText is why Refresh identity cannot act now, "" when it can: the reason the HTTP API gives, else the offline one.
func (c identCard) whyText() string {
	switch {
	case c.Why != "":
		return c.Why
	case c.Off:
		return reasonOffline
	}
	return ""
}

// probeAttrs are the htmx and script attributes of Refresh identity. While it cannot act (whyText) it carries
// aria-disabled and hx-disable: htmx never binds the probe, so the markup sends nothing by click, Enter or Space, not
// only while the click guard of select.js runs first; live.js lifts both when the device is back.
func (c identCard) probeAttrs() templ.Attributes {
	a := templ.Attributes{
		"hx-post":           c.Base + devPath(c.ID, "/probe"),
		"hx-target":         "#identity",
		"hx-swap":           "outerHTML",
		"hx-disabled-elt":   "this",
		"data-needs-device": true,
		"aria-describedby":  "ident-why",
	}
	if c.whyText() != "" {
		a["aria-disabled"] = "true"
		a["hx-disable"] = true
	}
	return a
}

// identSig is a short fingerprint of what the Identity card shows from the stored device. It leaves out the answer of
// a Refresh identity (Notice, Error), which only that answer carries, and the dimming and the reason the button is
// disabled (Off, Why), which live.js follows from the live region: neither is a reason to swap the card.
func identSig(c identCard) string {
	var b strings.Builder
	for _, r := range c.Rows {
		b.WriteString("r|" + r.Key + "|" + r.Value)
		if r.Badge != nil { // the flag of the MQTT host row (#1330): a changed broker host must reach an open page
			b.WriteString("|" + r.Badge.Label)
		}
		b.WriteString("\n")
	}
	for _, r := range c.FWR {
		b.WriteString("f|" + r.Name + "|" + r.Value + "\n")
	}
	for _, r := range c.Reading {
		b.WriteString("g|" + r.Key + "|" + r.Value + "\n")
	}
	for _, f := range []bool{c.CanProbe, c.CanAnswer, c.KeepOK, c.FWRRead} {
		b.WriteString(strconv.FormatBool(f) + "|")
	}
	b.WriteString(c.CRWarn + "|" + c.NameOffer + "|" + c.Topic.sig())
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// policyCard is the device's policy compliance: the number of rules that apply to this device
// (0 when none does), the deviations, and "Make compliant…" for admins.
type policyCard struct {
	Rules      int
	Deviations []deviation
	Unknown    int // rules whose value could not be read
	// Limited is why no rule was read from a device on safeboot or minimal firmware ("runs safeboot firmware"), "" for
	// any other (#1328).
	Limited string
	CanFix  bool
}

type deviation struct{ Rule, Have, Want string }

// snapFacts are the network settings of the device (Status 5 and 11). The live health has none
// of them; they change only when someone reconfigures the device. A probe stores them on the
// device (model.Device.Net); the newest backup snapshot is the fallback for devices that were
// not probed since (see factsOf).
type snapFacts struct {
	Hostname, IP, Gateway string
	Subnet, DNS           string // the active interface's subnet mask and DNS servers ("" = not reported)
	SSID, BSSID           string
	Channel               int
	Wired                 bool // on Ethernet: Hostname, IP and Gateway are the Ethernet ones
}

// parseSnapFacts reads the facts from a snapshot document (Status1..Status11 replies by key).
// A failed command is recorded as {"_error": ...} and simply has no facts.
func parseSnapFacts(doc []byte) snapFacts {
	var s struct {
		Status5 struct {
			StatusNET struct{ Hostname, IPAddress, Gateway string }
		}
		Status11 struct {
			StatusSTS struct {
				Wifi struct {
					SSId, BSSId string
					Channel     int
				}
			}
		}
	}
	if json.Unmarshal(doc, &s) != nil {
		return snapFacts{}
	}
	w := s.Status11.StatusSTS.Wifi
	return snapFacts{Hostname: s.Status5.StatusNET.Hostname, IP: s.Status5.StatusNET.IPAddress, Gateway: s.Status5.StatusNET.Gateway, SSID: w.SSId, BSSID: w.BSSId, Channel: w.Channel}
}

// snapFactsOf reads the newest snapshot of the device. Without one (or when it cannot be
// read) the facts are empty and the rows say "Unknown"; the page still renders.
func (h *handler) snapFactsOf(ctx context.Context, list []model.Backup) snapFacts {
	for _, b := range list { // newest first
		if b.Kind != model.BackupSnapshot {
			continue
		}
		doc, _, err := h.d.Backups.Open(ctx, b.ID)
		if err != nil {
			h.log.WarnContext(ctx, "device overview: snapshot unreadable", "backup", b.ID, "err", err)
			return snapFacts{}
		}
		return parseSnapFacts(doc)
	}
	return snapFacts{}
}

// factsOf are the device's network facts: what a probe stored on it, field by field. Without a
// stamp (never read, or the address changed since, #1404) the newest backup snapshot fills in,
// but not its IP and gateway: a snapshot cannot be tied to the stored address any more.
func (h *handler) factsOf(ctx context.Context, d model.Device) snapFacts {
	f := snapFacts{Hostname: d.Net.Hostname, IP: d.Net.IP, Gateway: d.Net.Gateway, Subnet: d.Net.Subnet, DNS: d.Net.DNS, SSID: d.Net.SSID, BSSID: d.Net.BSSID, Channel: d.Net.Channel, Wired: d.Net.Wired}
	if !d.Net.ReadAt.IsZero() {
		return f
	}
	list, err := h.d.Backups.List(ctx, d.ID)
	if err != nil {
		h.log.WarnContext(ctx, "device overview: backups", "err", err)
		return f
	}
	sf := h.snapFactsOf(ctx, list)
	sf.IP, sf.Gateway = "", "" // read at an address that may no longer be the stored one (#1404)
	return sf
}

// macShown is the MAC of the interface the device is on: the Ethernet one for a wired board,
// else the primary (Wi-Fi) one that identifies the device. A wired board's Ethernet MAC is the
// other entry of its MAC set.
func macShown(d model.Device, wired bool) string {
	if wired {
		for _, m := range d.MACs {
			if m != d.MAC {
				return m
			}
		}
	}
	return d.MAC
}

// identity builds the Identity card for the viewer. Credentials never leave the server: the
// card says only whether a web login is stored.
func (h *handler) identity(v view, d model.Device, updating, off bool, f snapFacts) identCard {
	build := d.Identity.Variant
	if build == "unknown" && d.Identity.Image != "" && !strings.Contains(d.Identity.Image, "-") {
		build = d.Identity.Image + " (self-compiled)" // a bare tag: the name the device reports
	}
	rows := []ui.KVRow{
		{Key: "Device name", Value: d.Name, IsName: true},
		{Key: "Hostname", Value: orDash(f.Hostname), Mono: true, Mask: true, Wide: true},
		{Key: "MQTT topic", Value: orDash(d.Topic), Mono: true, Wide: true},
	}
	if gs := d.GroupTopics(); len(gs) > 0 { // #1005: every group topic the device listens on, GroupTopic1 first
		rows = append(rows, ui.KVRow{Key: "Group topics", Value: strings.Join(gs, ", "), Mono: true, Soft: true, Wide: true})
	}
	if d.MQTTHost != "" { // #1330: what the device itself reports (Status 6), flagged when it is not the broker host TasmoFleet uses
		rows = append(rows, h.mqttHostRow(d))
	}
	if d.OTAURL != "" { // #127: where the device would update from; the prober stored it without credentials
		rows = append(rows, ui.KVRow{Key: "OTA URL", Value: d.OTAURL, Mono: true, Soft: true, Wide: true})
	}
	rows = append(rows, ui.KVRow{Key: "MAC", Value: orDash(d.MAC), Mono: true, Mask: true})
	if d.HTTPUser != "" || d.HTTPPassword != "" {
		login := "password set"
		if d.HTTPPassword == "" {
			login = "no password"
		}
		if d.HTTPUser != "" {
			login = d.HTTPUser + ", " + login
		}
		rows = append(rows, ui.KVRow{Key: "Web login", Value: login, Mono: true, Wide: true})
	}
	if d.OTAExcluded {
		rows = append(rows, ui.KVRow{Key: "Updates", Value: "Excluded from OTA updates"})
	}
	for _, t := range d.Tags {
		rows = append(rows, ui.KVRow{Key: "Tag", Value: t})
	}
	if d.Notes != "" {
		rows = append(rows, ui.KVRow{Key: "Notes", Value: d.Notes, Wide: true})
	}
	c := identCard{Base: v.Base, ID: d.ID, Rows: rows, CanProbe: !updating, Off: off,
		NameOffer: nameOffer(d), CanAnswer: v.IsAdmin, KeepOK: h.d.DeviceNames != nil}
	c.Rows[0].Action = c.keepNameAction() // the Device name row: Keep stands beside the name it keeps (#1091)
	c.FWR, c.Reading = statusFWRRows(d.Identity), tasmoFleetReading(d.Identity, build)
	c.FWRRead = d.Identity.FWR.Read()
	c.CRWarn = crWarning(d.Identity.FWR, h.crWarnPercent())
	c.Sig = identSig(c)
	return c
}

// keyMQTTHost is the label of the broker host, on the Identity card and on the Location card.
const keyMQTTHost = "MQTT host"

// mqttHostPort is the broker the device reports, as host:port.
func mqttHostPort(d model.Device) string {
	port := d.MQTTPort
	if port == 0 {
		port = 1883
	}
	return net.JoinHostPort(strings.TrimSuffix(strings.TrimPrefix(d.MQTTHost, "["), "]"), strconv.Itoa(port))
}

// mqttHostRow is the Identity row of the broker host the device reports to (Status 6, kept in the stored device).
// A neutral badge says when it is not the broker host configured in TasmoFleet: SameAsURL compares with that host
// alone, so a device heard under another name (a #597 alias) is still flagged. No flag without a broker: with MQTT off
// or never set up every device would differ. Port 0 is Tasmota's 1883 (the matcher reads it the same way).
func (h *handler) mqttHostRow(d model.Device) ui.KVRow {
	r := ui.KVRow{Key: keyMQTTHost, Value: mqttHostPort(d), Mono: true, Soft: true, Wide: true}
	if h.d.MQTT != nil && h.d.MQTT() != "disabled" && h.d.MQTTBroker != nil && !h.d.MQTTBroker.SameAsURL(d.MQTTHost, d.MQTTPort) {
		r.Badge = &ui.BadgeData{Tone: ui.ToneNeutral, Label: "Differs from broker host"}
	}
	return r
}

// identityWithHint is the Identity card with the topic collision hint (#1047). The conflicts come from the caller's one
// read per render (pageFactsOf, #1151), so the card never lists the inventory itself.
func (h *handler) identityWithHint(v view, d model.Device, updating, off bool, f snapFacts, conflicts []transport.TopicConflict) identCard {
	c := h.identity(v, d, updating, off, f)
	if c.Topic, c.TopicAt = topicHintFor(v, d, c.Rows, conflicts); c.Topic != nil {
		c.Sig = identSig(c)
	}
	return c
}

// identityOf is the Identity card every page and answer draws: identityWithHint plus the build profile the device runs
// (#897), so the live refresh compares the same card it drew (identSig).
func (h *handler) identityOf(ctx context.Context, v view, d model.Device, updating, off bool, f snapFacts, conflicts []transport.TopicConflict) identCard {
	c := h.identityWithHint(v, d, updating, off, f, conflicts)
	if l, ok := h.locationOf(ctx, d); ok && !v.Simple && l.Expect.Broker != "" {
		// The location says which broker is right for this device (#1342): the Location card compares with that one, and
		// the flag against TasmoFleet's own broker host would contradict it.
		for i := range c.Rows {
			if c.Rows[i].Key == keyMQTTHost {
				c.Rows[i].Badge = nil
			}
		}
		c.Sig = identSig(c)
	}
	if l := h.buildLinkOf(ctx, d.ID); l != nil {
		c.Rows = withBuildRow(c.Rows, v, *l)
		c.Sig = identSig(c)
	}
	return c
}

// withBuildRow puts the row "Firmware: Built with profile <name>" before the OTA URL (or the MAC) row, below the rows
// a topic hint sits under. Admins get the way to the profile while the builder is on; everyone else reads the name.
func withBuildRow(rows []ui.KVRow, v view, l store.BuildLink) []ui.KVRow {
	row := ui.KVRow{Key: "Firmware", Value: fmt.Sprintf("Built with profile %s", l.ProfileName), Wide: true}
	if v.IsAdmin && v.Features.Builder {
		row.Action = &ui.Btn{Label: "Open profile", Kind: "link", Small: true, Href: v.Base + BuilderPath + "/profiles/" + strconv.FormatInt(int64(l.ProfileID), 10)}
	}
	at := len(rows)
	for i, r := range rows {
		if r.Key == "OTA URL" || r.Key == "MAC" {
			at = i
			break
		}
	}
	return slices.Insert(rows, at, row)
}

// buildLinkOf is the build profile the device runs (#897), nil when it runs no built image TasmoFleet installed, or
// when the link cannot be read (logged; the row is left out).
func (h *handler) buildLinkOf(ctx context.Context, id model.DeviceID) *store.BuildLink {
	if h.d.BuildLinks == nil {
		return nil
	}
	l, err := h.d.BuildLinks.DeviceBuildLink(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			h.log.WarnContext(ctx, "device overview: build profile", "err", err)
		}
		return nil
	}
	return &l
}

// topicHintFor is the Identity card's hint for d (#1047) and the row it sits under: the Group topics row, else the MQTT
// topic row. When the check could not be read, conflicts is empty and the card shows no hint (the Paths card still says
// how writes go).
func topicHintFor(v view, d model.Device, rows []ui.KVRow, conflicts []transport.TopicConflict) (*topicHint, int) {
	hint := topicHintOf(d, conflicts, v.Base, v.IsAdmin)
	if hint == nil {
		return nil, 0
	}
	at := 0
	for i, r := range rows {
		if r.Key == "MQTT topic" || r.Key == "Group topics" {
			at = i + 1
		}
	}
	return hint, at
}

// defaultCRWarnPercent is the threshold when no system setting is wired (tests).
const defaultCRWarnPercent = 90

func (h *handler) crWarnPercent() int {
	if h.d.CRWarnPercent == nil {
		return defaultCRWarnPercent
	}
	return h.d.CRWarnPercent()
}

// fwrRow is one StatusFWR field of Status 2 under a plain label, with the value as the device sent it (CPU speed and
// the settings memory in words) and a short explanation (#289). Name is Tasmota's own name for it: secondary text beside
// the label, and the id of the explanation.
type fwrRow struct {
	Label, Name, Value, Info string
	// Wide: a long value, which takes the whole row on a phone.
	Wide bool
}

// statusFWRRows are the StatusFWR fields in the order of Tasmota's reply. A field the probe did
// not read (never, or an old identity) is left out; the card then points at Refresh identity.
func statusFWRRows(i model.Identity) []fwrRow {
	f := i.FWR
	var rows []fwrRow
	add := func(name, value, info string) {
		if value != "" {
			rows = append(rows, fwrRow{Label: fwrLabels[name], Name: name, Value: value, Info: info, Wide: name == "Version" || name == "BuildDateTime"})
		}
	}
	add("Version", f.Version, "The firmware version and its build in brackets, as Tasmota prints it.")
	add("BuildDateTime", f.BuildDateTime, "When this firmware was compiled.")
	add("Core", f.Core, "Version of the Arduino core the firmware is built on.")
	add("SDK", f.SDK, "Version of the Espressif SDK below the core.")
	if f.CPUFrequency > 0 {
		add("CpuFrequency", cpuSpeed(f.CPUFrequency), "Current CPU clock.")
	}
	add("Hardware", i.Hardware, "The chip as Tasmota names it: model, revision and, on an ESP32, the package.")
	add("CR", settingsMemory(f), "Characters used and available in the settings text area, which names, topics, rules, URLs and passwords share. When it is full, longer values are not saved.")
	return rows
}

// tasmoFleetReading is what TasmoFleet derives from Status 2 and Status 4 itself. It is shown
// apart from the StatusFWR fields because the device does not report it (#289).
func tasmoFleetReading(i model.Identity, build string) []ui.KVRow {
	var rows []ui.KVRow
	if build != "" {
		rows = append(rows, ui.KVRow{Key: "Variant", Value: build, Mono: true})
	}
	if i.Language != "" {
		rows = append(rows, ui.KVRow{Key: "Language", Value: i.Language, Mono: true})
	}
	if mb := i.FlashSizeKB / 1024; mb > 0 {
		rows = append(rows, ui.KVRow{Key: "Flash size", Value: strconv.Itoa(mb) + " MB", Mono: true})
	}
	return rows
}

// crWarning is the Identity card's warning when the settings text area is fuller than percent,
// "" when it is not or CR was not read.
func crWarning(f model.FWRFacts, percent int) string {
	used, total, ok := f.CRUsage()
	if !ok || used*100 <= percent*total {
		return ""
	}
	return "Settings text area almost full (" + strconv.Itoa(used) + "/" + strconv.Itoa(total) + "): longer values such as OtaUrl may not be saved."
}

// policyOf is the device's part of the policy report (values already read; nothing is sent).
func (h *handler) policyOf(r *http.Request, v view, id model.DeviceID) *policyCard {
	if h.d.Policy == nil {
		return nil
	}
	ctx := r.Context()
	rep, err := h.d.Policy.Report(ctx, actor(r), false)
	if err != nil {
		h.log.WarnContext(ctx, "device overview: policy report", "err", err)
		return nil
	}
	if len(rep.Rules) == 0 {
		return nil
	}
	// The card is built from this device's outcomes, the one evaluation the policy pages use, so
	// scope, exceptions, families, shadowing and disabled rules are decided in the policy package only.
	var mine []policy.Outcome
	for _, o := range rep.Outcomes {
		if o.DeviceID == id && o.RuleIndex >= 0 && o.RuleIndex < len(rep.Rules) {
			mine = append(mine, o)
		}
	}
	c := &policyCard{CanFix: v.IsAdmin && h.d.PolicyFix != nil}
	for _, t := range policy.Tally(rep.Rules, mine) {
		c.Rules += t.Applies()
	}
	for _, o := range mine {
		if o.Kind != policy.OutcomeDeviate && o.Kind != policy.OutcomeUnknown {
			continue
		}
		if o.Kind == policy.OutcomeUnknown {
			c.Unknown++
			continue
		}
		rule := rep.Rules[o.RuleIndex]
		c.Deviations = append(c.Deviations, deviation{Rule: ruleTitle(rule), Have: rule.Command + " " + o.Have, Want: rule.Want})
	}
	c.CanFix = c.CanFix && len(c.Deviations) > 0
	return c
}

// ruleTitle is a rule's name, or its setting when it has none.
func ruleTitle(r policy.Rule) string {
	if r.Name != "" {
		return r.Name
	}
	return r.Command + " " + r.Want
}

// refreshTimeout bounds Refresh identity. The probe runs to its end when the browser leaves (#1516), so the browser's
// patience no longer ends a wait for a device that does not answer; the same 30 s bound the first probe of an
// accepted device has (app identifyTimeout).
const refreshTimeout = 30 * time.Second

func (h *handler) deviceProbe(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	v := h.view(r, "", "", nil)
	var notice, failure string
	// Refresh identity reads the device: refused up front when its HTTP API is off and nothing else reaches it.
	apiOff := h.apiOffBlock(r.Context(), d.ID, transport.ActCommands)
	var err error
	// The work, its topic audit row and the log line about its failure do not depend on the browser still waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refreshTimeout)
	defer cancel()
	if apiOff == "" {
		err = h.d.Prober.Refresh(ctx, d.ID, actor(r))
		// The bound can end the probe anywhere (a wait for the device's topic, a pause, a command already sent): all
		// of it is "the device took too long", worded once in deviceProblem.
		if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, tasmota.ErrTimeout) {
			err = fmt.Errorf("%w: %w", tasmota.ErrTimeout, err)
		}
	}
	var attention interface{ Notice() string }
	if errors.As(err, &attention) {
		err = nil // refreshed, with one thing to tell the admin (#111)
	}
	if apiOff != "" {
		failure = apiOff
	} else if err != nil {
		failure = h.refreshProblem(ctx, err)
	} else {
		notice = "Identity refreshed."
		if attention != nil {
			notice += " " + attention.Notice()
		}
		if fresh, gerr := h.d.Inventory.Get(r.Context(), d.ID); gerr == nil {
			d = fresh
		} else {
			h.log.WarnContext(r.Context(), "probe: reload device", "err", gerr)
		}
	}
	hl, running := h.deviceState(r, d)
	pf := h.pageFactsOf(r.Context(), d)
	tabs := h.headWith(r.Context(), v, d, hl, running, "overview", pf.Facts, pf.Paths, pf.PathsOK)
	c := h.identityOf(r.Context(), v, d, running != nil, tabs.offline(), h.factsOf(r.Context(), d), pf.Conflicts)
	c.Why = tabs.readsAPIOff()
	c.Notice, c.Error = notice, failure
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	parts := []templ.Component{identityCard(c)}
	if failure == "" {
		// The header, breadcrumb and title show the same stored device as the card (#104).
		parts = append(parts, deviceHeadSwap(tabs, trailOf(v, "device", deviceCrumbs(d)...)))
	}
	if err := templ.Join(parts...).Render(r.Context(), w); err != nil {
		h.log.WarnContext(r.Context(), "probe: render", "err", err)
	}
}

// limitedBanner is the overview's banner of a device on limited firmware (#1328): what it means and, with Updates on, the
// way out.
func (l liveView) limitedBanner() ui.BannerData {
	b := ui.BannerData{Tone: ui.ToneWarn, ID: limitedBannerID, Title: limitedBannerTitle(l.Limited), Text: limitedBannerText(l.Limited)}
	if l.UpdateHref != "" {
		b.Action = &ui.Btn{Label: limitedUpdateLabel, Href: l.UpdateHref}
	}
	return b
}
