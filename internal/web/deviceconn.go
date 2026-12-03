package web

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The "Paths" card of the device page (#261): how TasmoFleet reaches the device (HTTP, MQTT, the
// device's MQTT password, the firmware server) and which way each action takes, or why none.
// Every sentence comes from package transport (Choose and its explainers); this file only
// capitalises, orders and tones them, so the card, the disabled buttons and the errors of the
// router say the same thing. The one exception is the "Other broker" hint of the MQTT row
// (otherBrokerRow): web only, it never changes a path or a reason. The other is the taken-topic sentence (#879): the
// MQTT row says it, the action rows point to it (topicTakenShort); the buttons' titles and the router's errors keep the
// whole text.

// reasonOffline is blockReason's sentence for a device that stopped answering.
const reasonOffline = "The device is offline."

// reasonNotAnswered is blockReason's sentence for a device that never answered.
const reasonNotAnswered = "The device has not answered yet."

// How a device with its HTTP API switched off is named everywhere (#447): the tile, the card, the list tooltip, the
// Back up note, the banner and the refusals of the actions. A refusal only happens when the device is reached by an
// address other than its own IP or hostname (TasmoFleet sends a matching Referer), so that is a fix too.
const (
	apiOffName   = tasmota.APIOffName
	apiOffFix    = tasmota.APIOffFix
	reasonAPIOff = apiOffName + ". " + apiOffFix
)

// forgetFWReach is the admin route that forgets what is known about the device reaching the
// firmware server (WP-E2, spec §17).
const forgetFWReach = "/fwreach/forget"

// Row keys the summaries look up.
const (
	keyHTTP = "HTTP"
	keyMQTT = "MQTT"
	keyFW   = "Reaches the firmware server"
)

// pathRow is one line of the card: a label, a state with its tone, and a sentence under it.
type pathRow struct {
	Key, Value string
	Tone       ui.Tone
	Sub        string
	Since      time.Time // set: Sub is followed by "since" and this instant
	SinceText  string    // its fallback text
	Experiment bool      // the row carries the "Experimental" badge
	Forget     bool      // the row carries the Forget button
	// The password row (#609): Sub is followed by StampLead, the time StampAt (StampText its fallback) and
	// StampTail, then Enables; PWActs are its buttons.
	StampLead, StampText, StampTail, Enables string
	StampAt                                  time.Time
	PWActs                                   *pwActs
}

// pathCard is the card; Facts are the connection rows, Actions the per-action rows.
type pathCard struct {
	ID      model.DeviceID
	Base    string
	CSRF    string
	Facts   []pathRow
	Actions []pathRow
	Forget  string // action of the Forget form, "" for a viewer who may not use it
	// The password row's buttons (#609): the Test form's action, the edit form, and the confirmation of "Use the
	// broker password" for this device. "" where the viewer may not use it.
	PWTest, PWChange, PWBroker string
}

// FactsSummary is the line of the closed Connection list: the two states that decide the path.
// Both lists are closed so the overview stays within the phone height budget.
func (c pathCard) FactsSummary() string {
	s := "HTTP " + lowerWord(rowByKey(c.Facts, keyHTTP).Value) + ", MQTT " + lowerWord(rowByKey(c.Facts, keyMQTT).Value)
	if fw := rowByKey(c.Facts, keyFW); fw.Value == "No" {
		s += ", firmware server no"
	}
	return s
}

// lowerWord lowercases a row value for the summary line, but keeps an acronym ("API off") as it is.
func lowerWord(s string) string {
	if len(s) > 1 && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return lowerFirst(s)
}

// rowByKey finds a row by its label; a missing row is the zero row.
func rowByKey(rows []pathRow, key string) pathRow {
	for _, r := range rows {
		if r.Key == key {
			return r
		}
	}
	return pathRow{}
}

// ActionsSummary is the line of the closed Actions list: how many actions have no way now. The
// list is closed so the overview stays within the phone height budget.
func (c pathCard) ActionsSummary() string {
	n := 0
	for _, r := range c.Actions {
		if r.Value == "Not available" {
			n++
		}
	}
	return actionsSummaryWords(n)
}

// pathLabel is the short word of a path for the Action rows. An update path is worded by what has a transport of its
// own, the commands (OtaUrl, Upgrade): the image goes over HTTP on every path the device page shows (a download;
// PushMQTT, the only one that sends it over MQTT, never shows here), and the note under the badge
// (transport.Path.Describe) names that leg (#987).
func pathLabel(p transport.Path) string {
	switch p {
	case transport.HTTP:
		return "HTTP"
	case transport.MQTT:
		return "MQTT"
	case transport.DownloadHTTP, transport.PushHTTP, transport.PushSafeboot:
		return "Commands over HTTP"
	case transport.DownloadMQTT, transport.PushMQTT:
		return "Commands over MQTT"
	case transport.None:
	}
	return "Not available"
}

// transportOf reads the facts of a device and decides its paths. ok is false when the page has no
// transport service, or the facts could not be read: the page then behaves as before (a failed
// read costs the card, not the page).
func (h *handler) transportOf(ctx context.Context, id model.DeviceID) (transport.Facts, transport.Paths, bool) {
	if h.d.Transport == nil {
		return transport.Facts{}, transport.Paths{}, false
	}
	f, err := h.d.Transport.Facts(ctx, id)
	if err != nil {
		h.log.WarnContext(ctx, "transport facts", "device", id, "err", err)
		return transport.Facts{}, transport.Paths{}, false
	}
	// The router's own facts: they carry the tracker's finding that the HTTP API is off (#447), so what the page
	// decides on (buttons, the card, the refusals below) is what the router will do.
	return f, transport.Choose(f), true
}

// pageFacts is what one render of the device page needs from the transport service: the router's facts of the device,
// the paths decided from them, and the topic conflicts the Identity card's hint shows.
type pageFacts struct {
	Facts     transport.Facts
	Paths     transport.Paths
	PathsOK   bool // false: no transport service, or the facts could not be read (see transportOf)
	Conflicts []transport.TopicConflict
}

// pageFactsOf reads them for one render (#1151). With a DeviceFactsSource that is one read of the inventory; a failed read
// costs the Paths card and the hint, as when both reads failed before. Without it (tests) it reads Facts and, for a device
// with a Topic, TopicCheck apart, which is the old behaviour. A device without a Topic never has a hint.
func (h *handler) pageFactsOf(ctx context.Context, d model.Device) pageFacts {
	if src, ok := h.d.Transport.(DeviceFactsSource); ok {
		f, conflicts, err := src.DeviceFacts(ctx, d)
		if err != nil {
			h.log.WarnContext(ctx, "device page: facts", "device", d.ID, "err", err)
			return pageFacts{}
		}
		if d.Topic == "" {
			conflicts = nil
		}
		return pageFacts{Facts: f, Paths: transport.Choose(f), PathsOK: true, Conflicts: conflicts}
	}
	var pf pageFacts
	pf.Facts, pf.Paths, pf.PathsOK = h.transportOf(ctx, d.ID)
	if src, ok := h.d.Transport.(TopicCheckSource); ok && d.Topic != "" {
		if c, err := src.TopicCheck(ctx); err != nil {
			h.log.WarnContext(ctx, "identity: topic check", "device", d.ID, "err", err)
		} else {
			pf.Conflicts = c.Of(d.ID)
		}
	}
	return pf
}

// pathFor is the path an action takes in paths. A job (transport.ActJob) has none: it is never sent over MQTT.
func pathFor(p transport.Paths, a transport.Action) transport.Path {
	switch a {
	case transport.ActCommands:
		return p.Commands
	case transport.ActWrites:
		return p.Writes
	case transport.ActBackup:
		return p.Backup
	case transport.ActRestore:
		return p.Restore
	case transport.ActUpdate:
		return p.Update
	case transport.ActJob: // never sent over MQTT, and Choose has no HTTP-only answer
	}
	return transport.None
}

// apiOffBlock is why an action is refused up front: the device's HTTP API is off and nothing else (MQTT) can
// carry the action. "" when the action may go ahead. A device whose API is off is Online, so the offline rules do
// not catch it, and trying would only fail with the client's refusal (#447).
func (h *handler) apiOffBlock(ctx context.Context, id model.DeviceID, a transport.Action) string {
	if h.d.Health == nil || !h.d.Health.Get(id).APIOff() {
		return ""
	}
	_, p, ok := h.transportOf(ctx, id)
	if !ok || pathFor(p, a) != transport.None {
		return ""
	}
	return reasonAPIOff
}

// apiOffBlockCommand is apiOffBlock for a command typed by a person or stored in a transaction. A command the
// policy does not accept is left to the service, which refuses it without touching the device.
func (h *handler) apiOffBlockCommand(ctx context.Context, id model.DeviceID, cmd string) string {
	if _, err := cmdpolicy.Classify(cmd); err != nil {
		return ""
	}
	return h.apiOffBlock(ctx, id, transport.CommandAction(cmd))
}

// refuseAPIOff answers a page that cannot be used because the device's HTTP API is off and nothing else reaches
// it: the message page v with the reason, status 409, before anything is sent.
func (h *handler) refuseAPIOff(w http.ResponseWriter, r *http.Request, v view) {
	h.message(w, r, http.StatusConflict, v)
}

// overMQTT says whether a path travels over MQTT. An offline device can only be reached that way:
// every other path (HTTP, a download or upload over HTTP) needs the device to answer HTTP.
func overMQTT(p transport.Path) bool {
	return p == transport.MQTT || p == transport.DownloadMQTT || p == transport.PushMQTT
}

// FailingHTTPSource gives the facts of the devices whose HTTP calls fail, for the ids asked: only
// those can be managed over MQTT, so the device list reads nothing for the others. A source that
// knows of no failure answers without a single read. Optional on Deps.Transport.
type FailingHTTPSource interface {
	FailingHTTP(ctx context.Context, ids []model.DeviceID) (map[model.DeviceID]transport.Facts, error)
}

// failingHTTP reads, once for the whole list, the facts of the devices on our broker whose HTTP
// fails (the "MQTT" marker needs nothing else). A failed read only costs the markers.
func (h *handler) failingHTTP(ctx context.Context, devs []model.Device) map[model.DeviceID]transport.Facts {
	src, ok := h.d.Transport.(FailingHTTPSource)
	if !ok {
		return nil
	}
	var ids []model.DeviceID
	for _, d := range devs {
		if d.MQTT == model.MQTTOurs {
			ids = append(ids, d.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	m, err := src.FailingHTTP(ctx, ids)
	if err != nil {
		h.log.WarnContext(ctx, "transport facts for the device list", "err", err)
		return nil
	}
	return m
}

// actionWhy is the reason an action's button is disabled, "" when it may be used. A path of None
// carries Choose's sentence; a device that is offline keeps the offline sentence for every path
// that is not over MQTT (nothing said HTTP fails, but the device does not answer).
func actionWhy(general string, p transport.Path, reason string) string {
	if p == transport.None {
		return sentence(reason)
	}
	if general == reasonOffline && !overMQTT(p) {
		return general
	}
	return ""
}

// applyPaths sets the per-action reasons of the tabs, the Back up button and the card. Without
// paths every action shows the general reason, as before.
func (t *deviceTabs) applyPaths(p transport.Paths, ok bool) {
	t.SettingsWhy, t.ConsoleWhy, t.BackupWhy = t.Reason, t.Reason, t.Reason
	switch {
	case t.Health == model.HealthOffline:
		t.UpdateWhy = reasonOffline
	case t.notYet():
		t.UpdateWhy = t.Reason // the page maps a never-answered Offline to Unknown; the card still says "Not available"
	}
	if !ok {
		return
	}
	// A running operation or a device that never answered blocks everything, whatever the path.
	general := t.Reason
	if general != "" && general != reasonOffline {
		return
	}
	t.SettingsWhy = actionWhy(general, p.Writes, p.Reason(transport.ActWrites))
	t.ConsoleWhy = actionWhy(general, p.Commands, p.Reason(transport.ActCommands))
	t.BackupWhy = actionWhy(general, p.Backup, p.Reason(transport.ActBackup))
	if p.Backup == transport.None {
		t.BackupShort = sentence(p.ShortReason(transport.ActBackup))
	}
	t.RestoreWhy = actionWhy(general, p.Restore, p.Reason(transport.ActRestore))
	t.UpdateWhy = actionWhy(general, p.Update, p.Reason(transport.ActUpdate))
	if t.APIOff {
		// The transport words the cause its own way; the page names it one way everywhere (#447).
		for _, a := range []struct {
			why  *string
			path transport.Path
		}{{&t.SettingsWhy, p.Writes}, {&t.ConsoleWhy, p.Commands}, {&t.BackupWhy, p.Backup}, {&t.RestoreWhy, p.Restore}, {&t.UpdateWhy, p.Update}} {
			if a.path == transport.None {
				*a.why = reasonAPIOff
			}
		}
		if t.BackupWhy == reasonAPIOff {
			t.BackupShort = "" // the one sentence for the cause stands, not the router's
		}
	}
}

// limitedOf is the firmware variant the device runs now when that is the safeboot image or the minimal firmware, ""
// for any other (#1328). The page cannot take d.Identity.Variant for it: the stored one stays regular for a device
// already in the inventory, because an identity read from limited firmware is never stored (#558). Deps.FirmwareVariant
// is the app's own answer (what an INFO1 or the health poll showed, newest wins) and is what backups, the policy and
// the network read already follow. Its result is only ever read here, never put back into d: the stored identity is
// what update and fwselect go by.
func (h *handler) limitedOf(d model.Device) string {
	v := d.Identity.Variant
	if h.d.FirmwareVariant != nil {
		v = h.d.FirmwareVariant(d)
	}
	if policy.LimitedFirmware(v) {
		return v
	}
	return ""
}

// limitTo marks the tabs of a device that runs the safeboot image or the minimal firmware (#1328) and gives Back up
// its reason. A reason that is already there (offline, held, never answered, API off) names the real cause and stays.
// Settings and Changes take limitedWhy in headTabs, not through SettingsWhy: the Connection card reads SettingsWhy as
// the way the Console changes things, and the Console stays usable on this firmware (Restart, OtaUrl, Upgrade).
func (t *deviceTabs) limitTo(variant string) {
	t.Limited = variant
	if variant != "" && t.BackupWhy == "" {
		t.BackupWhy, t.BackupShort = t.limitedWhy(), "" // the one sentence stands, not the router's
	}
}

// limitedWhy is the reason of an action that cannot work on limited firmware, "" on a regular one.
func (t deviceTabs) limitedWhy() string {
	if t.Limited == "" {
		return ""
	}
	return "Not available while the device runs " + limitedName(t.Limited)
}

// refuseLimited answers a page or action that reads or writes the device's settings when the device runs limited
// firmware: the message page with the reason, status 409, before anything is read, parsed or sent (the same shape as
// refuseAPIOff). It reports whether it refused. The greyed tab is only a hint; a bookmark or a crafted request still
// reaches the URL.
func (h *handler) refuseLimited(w http.ResponseWriter, r *http.Request, d model.Device, title, nothing string) bool {
	variant := h.limitedOf(d)
	if variant == "" {
		return false
	}
	// The way on is the device page: its banner says how the device leaves this firmware and links the update (#1470).
	text := msgSettingsLimited(variant, nothing)
	h.message(w, r, http.StatusConflict, h.deviceMessageView(r, d, title, messageData{Text: text, LinkText: "Back to " + d.Name, Link: devPath(d.ID, ""), LinkPrimary: true}))
	return true
}

// updateBtnWhy is why the header's "Update to" is disabled. Only the device's state gates it: the
// delivery (and so the path) is chosen on the update page, so the card's pull-only Update path
// must not decide here.
func (t deviceTabs) updateBtnWhy() string {
	if t.Updating || t.Health == model.HealthOffline || t.notYet() {
		return t.Reason
	}
	return ""
}

// writesAPIOff is the reason the switches and Restart are disabled when the device's HTTP API is off and nothing else
// carries a change, "" otherwise (#645). readsAPIOff is the same for Refresh identity (a read).
func (t deviceTabs) writesAPIOff() string {
	if t.APIOff && t.SettingsWhy == reasonAPIOff {
		return reasonAPIOff
	}
	return ""
}

func (t deviceTabs) readsAPIOff() string {
	if t.APIOff && t.ConsoleWhy == reasonAPIOff {
		return reasonAPIOff
	}
	return ""
}

// restartWhy is why the header's Restart cannot act now, "" when it can: the device does not answer (whatever the
// transport, Restart is not tried then) or never did, or its HTTP API is off and nothing else carries a change (#645).
func (t deviceTabs) restartWhy() string {
	switch {
	case t.Health == model.HealthOffline && t.Updating:
		return t.Reason // the operation that holds the device, named by the same sentence as Back up
	case t.notYet():
		return reasonNotAnswered
	case t.Health == model.HealthOffline:
		return reasonOffline
	}
	return t.writesAPIOff()
}

// slotBannerID is the id of the banner the header's slot shows (deviceOffSlot), "" when it shows none: the offline
// banner, or the "has not answered yet" one. The buttons that cannot act name it as their reason, so a sentence is said
// once; without a banner their reason is the line #devhd-why.
func (t deviceTabs) slotBannerID() string {
	switch {
	case t.notYet():
		return notYetBannerID
	case t.offline():
		return offBannerID
	}
	return ""
}

// describedBy names the element that says why a header button cannot act: the slot's banner when it is shown, else the line.
func (t deviceTabs) describedBy() string {
	if id := t.slotBannerID(); id != "" {
		return id
	}
	return "devhd-why"
}

// headReasons are the lines of #devhd-why: why Restart and Back up cannot act, where no banner says it already. A device
// that is offline or never answered has its banner (controls are off until it is back), so these lines are for an
// operation that holds the device, a HTTP API that is off, and a Back up that has no path although the device is online.
func (t deviceTabs) headReasons() []reasonGroup {
	if t.slotBannerID() != "" {
		return nil
	}
	// The note beside Back up is the plain wording of the cause the person can remove (Reason.Short); the card and the
	// tooltips keep the router's full sentence.
	backup := t.BackupWhy
	if t.BackupShort != "" && t.BackupWhy != "" {
		backup = t.BackupShort
	}
	as := []blockedAction{{"Back up", backup}}
	if t.CanRestart {
		as = append([]blockedAction{{"Restart", t.restartWhy()}}, as...)
	}
	return groupReasons(as)
}

// pathCardOf builds the card for the viewer.
//
// The Actions rows show the reason the buttons carry (t), so a device that never answered or is
// held by an operation reads the same in the card as on its buttons; otherwise the chooser's.
func pathCardOf(v view, d model.Device, f transport.Facts, p transport.Paths, t deviceTabs, pw pwView) *pathCard {
	c := &pathCard{ID: d.ID, Base: v.Base, CSRF: v.CSRF}
	c.Facts = append(c.Facts, httpRow(f), mqttRow(f), passwordRow(d, f, pw), fwRow(f), uploadRow(d))
	c.PWTest, c.PWChange, c.PWBroker = v.Base+devPath(d.ID, pwTestPath), v.Base+devPath(d.ID, "/edit"), v.Base+sysPath+pwBrokerPath+"?id="+strconv.FormatInt(int64(d.ID), 10)
	if v.IsAdmin && transport.EffectiveFWReach(f) == model.FWReachNo {
		c.Forget = v.Base + devPath(d.ID, forgetFWReach)
		for i := range c.Facts {
			if c.Facts[i].Key == keyFW {
				c.Facts[i].Forget = true
			}
		}
	}
	taken := topicTakenText(f)
	for _, a := range []struct {
		key  string
		act  transport.Action
		path transport.Path
		why  string
	}{
		{"Console and Settings: reading", transport.ActCommands, p.Commands, t.ConsoleWhy},
		{"Console and Settings: changing", transport.ActWrites, p.Writes, t.SettingsWhy},
		{"Back up", transport.ActBackup, p.Backup, t.BackupWhy},
		{"Restore", transport.ActRestore, p.Restore, t.RestoreWhy},
		{"Update (download)", transport.ActUpdate, p.Update, t.UpdateWhy},
	} {
		row := pathRow{Key: a.key, Value: pathLabel(a.path), Tone: ui.ToneOK, Sub: sentence(p.Reason(a.act))}
		if a.path == transport.None || a.why != "" {
			row.Value, row.Tone = "Not available", ui.ToneWarn
			if a.why != "" {
				row.Sub = a.why
			}
		}
		if a.why == reasonOffline || a.why == reasonNotAnswered {
			row.Sub = "" // the banner under the tabs says it already (#1082)
		}
		if taken != "" {
			row.Sub = strings.ReplaceAll(row.Sub, taken, topicTakenShort)
		}
		c.Actions = append(c.Actions, row)
	}
	return c
}

// httpWord is the one wording of the HTTP state (ok, failing, API off, not checked lately); the connection
// card and the Reachability tile both use it, so they cannot disagree (#416).
func httpWord(st transport.HTTPState) string {
	switch st.State {
	case transport.HTTPFailing:
		if st.Kind == transport.HTTPFailAPIRefused {
			return "API off"
		}
		return "Not reachable"
	case transport.HTTPOK:
		return "Reachable"
	case transport.HTTPUnknown:
	}
	return "Not checked lately"
}

func httpRow(f transport.Facts) pathRow {
	r := pathRow{Key: keyHTTP}
	switch f.HTTP.State {
	case transport.HTTPFailing:
		r.Value, r.Tone, r.Sub = httpWord(f.HTTP), ui.ToneDanger, sentence(f.HTTP.Describe())
		if f.HTTP.Kind == transport.HTTPFailAPIRefused {
			r.Sub = reasonAPIOff
		}
		r.setSince(f.HTTP.Since, f.Now)
	case transport.HTTPOK:
		r.Value, r.Tone, r.Sub = httpWord(f.HTTP), ui.ToneOK, "TasmoFleet's last HTTP call to the device succeeded."
	case transport.HTTPUnknown:
		r.Value, r.Tone, r.Sub = httpWord(f.HTTP), ui.ToneNeutral, "Reads and changes go over MQTT first for a device live on TasmoFleet's broker (changes also need its group topic read), over HTTP otherwise. TasmoFleet checks HTTP when this page opens or a task needs it."
	}
	return r
}

func (r *pathRow) setSince(at, now time.Time) {
	if !at.IsZero() {
		r.Since, r.SinceText = at, ui.StampRelativeText(now, at)
	}
}

// topicTakenShort is what the action rows say in place of the taken-topic sentence (#879), which the MQTT row gives.
const topicTakenShort = "the MQTT topic is taken (see MQTT above)"

// topicTakenText is the router's sentence for a topic another device answers on, "" unless the MQTT row shows it:
// the reads are usable (no blocker before it) and the mark is set (#852). The strict blocker is then the taken topic,
// the first blocker only a write or a transfer has. The action rows replace exactly this text, so the card keeps no
// second copy of the wording.
func topicTakenText(f transport.Facts) string {
	if f.MQTT.TopicTakenSince.IsZero() || transport.MQTTUnusable(f, false) != "" {
		return ""
	}
	return transport.MQTTUnusable(f, true)
}

func mqttRow(f transport.Facts) pathRow {
	r := pathRow{Key: keyMQTT}
	topic := ""
	if f.MQTT.Topic != "" {
		topic = "Topic " + f.MQTT.Topic
	}
	join := func(parts ...string) string {
		var out []string
		for _, s := range parts {
			if s != "" {
				out = append(out, s)
			}
		}
		return strings.Join(out, " · ")
	}
	switch strict, reads := transport.MQTTUnusable(f, true), transport.MQTTUnusable(f, false); {
	case strict == "":
		r.Value, r.Tone, r.Sub = "On our broker", ui.ToneOK, join(topic, "Last will online")
	case topicTakenText(f) != "":
		// #852: not "Reading only": the reads go over HTTP while HTTP works too. The sentence (strict's first blocker,
		// the taken topic, since reads passed) names the topic itself.
		r.Value, r.Tone, r.Sub = "Topic taken by another device", ui.ToneWarn, sentence(strict)
	case reads == "":
		r.Value, r.Tone = "Reading only", ui.ToneWarn
		r.Sub = join(topic, "Changing the device over MQTT needs more: "+strict+".")
	default:
		r.Value, r.Tone = "Not usable", ui.ToneNeutral
		r.Sub = sentence(reads)
	}
	return r
}

// silentOnOurBroker is how long a device may send nothing on our broker before it counts as
// gone from it (#580). A device on our broker sends telemetry at least every TelePeriod (default
// 5 minutes, at most 1 hour), so two hours cover the slowest setting with a margin.
const silentOnOurBroker = 2 * time.Hour

// heardOnOurBroker says whether the device is on our broker. The stored "ours" state never turns
// back and a retained LWT outlives a broker move, so neither counts on its own (#580): a message
// within silentOnOurBroker does. A device that answers HTTP but sent nothing for longer is not
// on our broker (any more); one that does not answer HTTP may simply be switched off, so it keeps
// whatever it had.
//
// Known limits (accepted, #580): the health tracker counts a retained "Online" LWT as a message
// whenever the broker replays it, at startup and after every reconnect (clean session), so then
// a device that moved away still reads as heard and the hint takes up to silentOnOurBroker to
// appear; telling the replay apart would need a change in package health. A device on our
// broker that sends nothing for longer (TelePeriod 0) and names it by an address the matcher
// cannot resolve to ours (a Docker service name, a second interface) gets the hint too, unless
// another device configured the same way is heard on our broker (broker aliases, #597).
func heardOnOurBroker(d model.Device, hl model.Health, httpOK bool, now time.Time) bool {
	if !hl.SeenMQTT.IsZero() && now.Sub(hl.SeenMQTT) < silentOnOurBroker {
		return true
	}
	if httpOK {
		return false
	}
	return mqttInPlay(d, hl)
}

// mqttInPlay reports whether MQTT is in play for the device at all: it is on our broker by its capability, or a last
// will or a message of it was heard there. The "Other broker" hint and the Reachability tile read it.
func mqttInPlay(d model.Device, hl model.Health) bool {
	return d.MQTT == model.MQTTOurs || hl.LWT != "" || !hl.SeenMQTT.IsZero()
}

// otherBrokerRow is the MQTT row for a device that reports to a broker other than TasmoFleet's
// (#441): it will not show up live. It answers only when TasmoFleet has a broker (the live MQTT
// switch is not "disabled": the matcher in Deps.MQTTBroker is never nil and matches nothing once
// MQTT is off), the device names a broker host that is not ours, and it is not on our broker
// (heardOnOurBroker; silence there counts only while TasmoFleet is connected to its broker, since
// an outage of our own silences every device). Web only: the transport verdict (SAFETY) is unchanged.
func (h *handler) otherBrokerRow(d model.Device, hl model.Health, httpOK bool, now time.Time) (pathRow, bool) {
	if h.d.MQTT == nil || h.d.MQTT() == "disabled" || h.d.MQTTBroker == nil || d.MQTT == model.MQTTNone || d.MQTTHost == "" || heardOnOurBroker(d, hl, httpOK && h.d.MQTT() == "connected", now) {
		return pathRow{}, false
	}
	port := d.MQTTPort
	if port == 0 {
		port = 1883
	}
	if h.d.MQTTBroker.Same(d.MQTTHost, port) {
		return pathRow{}, false
	}
	sub := "Reports to " + net.JoinHostPort(d.MQTTHost, strconv.Itoa(port)) + ", not to TasmoFleet's broker"
	if h.d.MQTTStatus != nil {
		if b := h.d.MQTTStatus(); b.Host != "" {
			sub += " " + b.Host
		}
	}
	return pathRow{Key: keyMQTT, Value: "Other broker", Tone: ui.ToneWarn,
		Sub: sub + ", so its state does not arrive live over MQTT."}, true
}

func fwRow(f transport.Facts) pathRow {
	r := pathRow{Key: keyFW}
	if !f.FirmwareBaseURL {
		r.Value, r.Tone, r.Sub = "Not available", ui.ToneWarn, sentence(transport.FirmwareServerBlocker(f))
		return r
	}
	switch transport.EffectiveFWReach(f) {
	case model.FWReachYes:
		r.Value, r.Tone, r.Sub = "Yes", ui.ToneOK, "The device fetched from TasmoFleet's firmware server."
	case model.FWReachNo:
		r.Value, r.Tone, r.Sub = "No", ui.ToneDanger, "The device cannot reach TasmoFleet's firmware server."
		r.setSince(f.FWReach.At, f.Now)
	case model.FWReachUnknown:
		r.Value, r.Tone, r.Sub = "Unknown", ui.ToneNeutral, "TasmoFleet learns it when the device fetches a file or fails to."
	}
	return r
}

// uploadRow is the experimental upload over MQTT: whether the chip and its free flash allow it at
// all. The fit of a real image is decided when an update is planned.
func uploadRow(d model.Device) pathRow {
	r := pathRow{Key: "Upload over MQTT", Experiment: true, Tone: ui.ToneNeutral}
	// An image size of 1 byte asks the question "could any image go this way".
	ok, _, room, why := fwselect.MQTTUploadFits(d.Identity, fwselect.UpLayoutUnknown, 1)
	if ok {
		r.Value, r.Tone, r.Sub = "Fits", ui.ToneOK, strconv.Itoa(room)+" KB room for a firmware image."
		return r
	}
	r.Value, r.Sub = "Not available", sentence(why)
	return r
}
