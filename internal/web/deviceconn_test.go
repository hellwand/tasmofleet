package web

import (
	"context"
	"errors"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// fakeFacts answers the transport facts per device; err makes the read fail.
type fakeFacts struct {
	f   map[model.DeviceID]transport.Facts
	err error
}

func (s fakeFacts) Facts(_ context.Context, id model.DeviceID) (transport.Facts, error) {
	return s.f[id], s.err
}

// mqttFacts are the facts of a device HTTP cannot reach but MQTT can: on our broker, exclusive
// topic, group topic read, last will online. password sets the device's MQTT password mode.
func mqttFacts(now time.Time, password model.MQTTPasswordMode) transport.Facts {
	return transport.Facts{
		Now:  now,
		HTTP: transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailUnreachable, Since: now.Add(-time.Hour)},
		MQTT: transport.MQTTFacts{BusConnected: true, Ours: true, Topic: "kitchen", TopicExclusive: true,
			GroupTopic: "tasmotas", GroupTopicReadAt: now, LastProbeAt: now.Add(-time.Minute), LWTOnline: true},
		Password:        transport.Password{Mode: password},
		FirmwareBaseURL: true,
		Identity:        model.Identity{Family: model.ChipESP32, Version: "16.0.0", Variant: "tasmota32", FreeKB: 1700},
	}
}

// FailingHTTP makes the fake a FailingHTTPSource: the facts of the asked devices whose HTTP fails.
func (s fakeFacts) FailingHTTP(_ context.Context, ids []model.DeviceID) (map[model.DeviceID]transport.Facts, error) {
	out := map[model.DeviceID]transport.Facts{}
	for _, id := range ids {
		if f, ok := s.f[id]; ok && f.HTTP.State == transport.HTTPFailing {
			out[id] = f
		}
	}
	return out, s.err
}

func withFacts(facts fakeFacts) func(*Deps) {
	return func(d *Deps) { d.Transport = facts }
}

// Why: the card, the disabled buttons and the router's errors must say the same thing, so the
// page repeats Choose's sentence for an action verbatim (capitalised at the sentence start). A
// device that HTTP cannot reach and that has no MQTT password shows Commands over MQTT but cannot
// be backed up (#261 acceptance).
func TestCardAndDisabledButtonsCarryTheChooserSentence(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordNone)
	want := sentence(transport.Choose(f).Reason(transport.ActBackup))
	if !strings.Contains(want, "nter the device's MQTT password to back up over MQTT") {
		t.Fatalf("the chooser no longer says what the acceptance criterion quotes: %q", want)
	}
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)

	if !strings.Contains(body, `<h2 id="dc-paths">Connection</h2>`) || !strings.Contains(body, "devpaths-actions") {
		t.Fatal("no connection card on the overview")
	}
	// #1082: the card keeps the full sentence; the note the disabled button points at says what to do, in the short
	// wording of the cause, so the full sentence is on the page once.
	if n := strings.Count(body, html.EscapeString(want)); n != 1 {
		t.Fatalf("the Back up sentence must appear in the card (%d times):\n%s", n, want)
	}
	shortWant := "Back up: " + sentence(transport.Choose(f).ShortReason(transport.ActBackup))
	if bt := buttonTag(body, "Back up"); !blockedButton(bt) || strings.Contains(bt, "title=") {
		t.Fatalf("Back up must be a blocked button that reaches Tab, not a tooltip: %s", bt)
	}
	if line := elementText(body, "devhd-why", "</p>"); line != shortWant || strings.Contains(line, "UTC") {
		t.Fatalf("the line Back up names must say the short wording %q, got %q", shortWant, line)
	}
	// Commands go over MQTT: the card says so and the Console tab is not disabled.
	if !strings.Contains(body, sentence(transport.Choose(f).Reason(transport.ActCommands))[:20]) {
		t.Fatal("the card does not show the Commands sentence")
	}
	if strings.Contains(body, `class="utab" aria-disabled="true" title="`+html.EscapeString(sentence(transport.Choose(f).Reason(transport.ActCommands)))) {
		t.Fatal("Console must stay usable while Commands go over MQTT")
	}
}

// Why: with a device password set, Back up over MQTT is a real path; the button must not be
// disabled by a leftover reason.
func TestBackupButtonIsEnabledWhenMQTTCarriesIt(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordBroker)
	f.Password.Mode = model.MQTTPasswordOwn
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	i := strings.Index(body, ">Back up</button>")
	if i < 0 {
		t.Fatal("no Back up button")
	}
	btn := body[strings.LastIndex(body[:i], "<button"):i]
	if strings.Contains(btn, "disabled") {
		t.Fatalf("Back up must be enabled over MQTT: %s", btn)
	}
}

// Why: operators may look at how a device is reached but must not change what TasmoFleet
// remembers (Forget) - the same rule as for every admin action. The admin gets Forget only while
// a "no" is on record.
func TestForgetIsAdminOnlyAndOnlyWithARecordedNo(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordOwn)
	f.HTTP = transport.HTTPState{State: transport.HTTPOK}
	f.FWReach = model.FWReach{State: model.FWReachNo, At: now.Add(-time.Hour)}
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f, 2: mqttFacts(now, model.MQTTPasswordOwn)}}))

	_, admin := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(admin, `action="/tf/devices/1/fwreach/forget"`) || !strings.Contains(admin, ">Forget</button>") {
		t.Fatal("an admin must get the Forget form when the device is known not to reach the firmware server")
	}
	_, op := e.do(t, "GET", "/devices/1", "operator", nil)
	if strings.Contains(op, "fwreach/forget") || strings.Contains(op, ">Forget<") {
		t.Fatal("an operator must not get Forget")
	}
	if !strings.Contains(op, `<h2 id="dc-paths">Connection</h2>`) {
		t.Fatal("an operator still sees the card, read-only")
	}
	_, none := e.do(t, "GET", "/devices/2", "admin", nil)
	if strings.Contains(none, "fwreach/forget") {
		t.Fatal("Forget makes no sense without a recorded no")
	}
}

// Why: a "no" older than 24 h is unknown to Choose; the card must not claim the device still
// fails to reach the server, and must not offer to forget something that no longer counts.
func TestExpiredNoReadsAsUnknown(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordOwn)
	f.FWReach = model.FWReach{State: model.FWReachNo, At: now.Add(-30 * time.Hour)}
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if strings.Contains(body, "fwreach/forget") {
		t.Fatal("an expired no must not offer Forget")
	}
	if !strings.Contains(body, "Reaches the firmware server") {
		t.Fatal("firmware server row missing")
	}
}

// Why: the list marker says "TasmoFleet manages this device over MQTT"; a device that merely
// reports to our broker while HTTP works must not carry it.
func TestListMarkerOnlyWhenCommandsGoOverMQTT(t *testing.T) {
	now := time.Now()
	over := mqttFacts(now, model.MQTTPasswordOwn)
	http := mqttFacts(now, model.MQTTPasswordOwn)
	http.HTTP = transport.HTTPState{State: transport.HTTPOK}
	e := setupWith(t, func(d *Deps) { d.Transport = fakeFacts{f: map[model.DeviceID]transport.Facts{1: over, 2: http}} })
	for _, id := range []model.DeviceID{1, 2} {
		dev := e.inv.devs[id]
		dev.MQTT = model.MQTTOurs
		e.inv.devs[id] = dev
	}
	_, body := e.do(t, "GET", "/devices", "admin", nil)
	if n := strings.Count(body, "data-via-mqtt"); n != 1 {
		t.Fatalf("the MQTT marker must appear for exactly the device whose commands go over MQTT, got %d", n)
	}
}

// Why: a failed read of the facts costs the card, not the page; the actions fall back to the
// general reason like before.
func TestPageRendersWithoutFacts(t *testing.T) {
	e := setupWith(t, withFacts(fakeFacts{err: errors.New("db down")}))
	r, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if r.StatusCode != 200 || strings.Contains(body, `id="devpaths-facts-sum"`) || !strings.Contains(visibleText(body), "Address 10.0.0.1") {
		t.Fatalf("status %d, paths shown without facts, or the address missing", r.StatusCode)
	}
	e = setup(t)
	_, body = e.do(t, "GET", "/devices/1", "admin", nil)
	if strings.Contains(body, `id="devpaths-facts-sum"`) {
		t.Fatal("no transport service, no paths")
	}
}

// Why: a running operation holds the device whatever the path; the per-action reason must not
// replace that sentence by a path that would work.
func TestRunningOperationStillBlocksEveryAction(t *testing.T) {
	tab := deviceTabs{Reason: "Unavailable while the device is being updated.", Health: model.HealthOnline}
	tab.applyPaths(transport.Choose(mqttFacts(time.Now(), model.MQTTPasswordOwn)), true)
	for name, got := range map[string]string{"settings": tab.SettingsWhy, "console": tab.ConsoleWhy, "backup": tab.BackupWhy} {
		if got != tab.Reason {
			t.Fatalf("%s: %q, want %q", name, got, tab.Reason)
		}
	}
}

// Why (review H1): an offline device answers neither HTTP nor a download from the firmware server, so
// Update and Restore stay disabled with the offline sentence for every path that is not over MQTT;
// only a path over MQTT can still work.
func TestOfflineBlocksEveryPathButMQTT(t *testing.T) {
	for _, tc := range []struct {
		path    transport.Path
		blocked bool
	}{
		{transport.HTTP, true}, {transport.DownloadHTTP, true}, {transport.PushHTTP, true}, {transport.PushSafeboot, true},
		{transport.MQTT, false}, {transport.DownloadMQTT, false}, {transport.PushMQTT, false},
	} {
		p := transport.Paths{Commands: tc.path, Writes: tc.path, Backup: tc.path, Restore: tc.path, Update: tc.path}
		tab := deviceTabs{Health: model.HealthOffline, Reason: reasonOffline}
		tab.applyPaths(p, true)
		for name, got := range map[string]string{"update": tab.UpdateWhy, "restore": tab.RestoreWhy, "backup": tab.BackupWhy} {
			if (got == reasonOffline) != tc.blocked || (got != "" && got != reasonOffline) {
				t.Fatalf("%s over %s while offline: %q (blocked=%v)", name, tc.path, got, tc.blocked)
			}
		}
	}
}

// Why (review M1): the header's "Update to" opens the update page, where the delivery is chosen; the
// card's pull-only Update path must not disable it. Only the device's state does.
func TestUpdateButtonIgnoresThePullPath(t *testing.T) {
	tab := deviceTabs{Health: model.HealthOnline}
	tab.applyPaths(transport.Paths{Update: transport.None, Reasons: []transport.Reason{{Action: transport.ActUpdate, Path: transport.None, Text: "no path: x"}}}, true)
	if tab.UpdateWhy == "" || tab.updateBtnWhy() != "" {
		t.Fatalf("card reason %q, button reason %q", tab.UpdateWhy, tab.updateBtnWhy())
	}
	off := deviceTabs{Health: model.HealthOffline, Reason: reasonOffline}
	if off.updateBtnWhy() != reasonOffline {
		t.Fatal("an offline device keeps Update to disabled")
	}
}

// Why (review M2): the live refresh must not close a fold the person opened, so it swaps the
// summaries and the lists by id and carries no <details>. The one exception is the header's "⋯" menu (#1079): it
// travels with the header, wrapped in hx-preserve, so htmx keeps the node that is on the page (open or not) and drops
// the copy that arrives. It is the only <details> in the answer and it is never swapped in.
func TestLiveRefreshSwapsPartsNotFolds(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordOwn)
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, page := e.do(t, "GET", "/devices/1", "admin", nil)
	sig := regexp.MustCompile(`id="identsig" name="ident" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if sig == nil {
		t.Fatal("the page names no Identity signature")
	}
	// the Identity card (and so its Firmware details fold) travels only when it changed: this asks with its signature
	_, body := e.do(t, "GET", "/devices/1/live?ident="+sig[1], "admin", nil)
	for _, id := range []string{"devpaths-facts-sum", "devpaths-facts", "devpaths-actions-sum", "devpaths-actions"} {
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Fatalf("live answer lacks %s", id)
		}
	}
	if strings.Contains(deviceMoreMenu.ReplaceAllString(body, ""), "<details") {
		t.Fatal("the live answer must not replace the folds")
	}
}

// Why (review M3): a disabled button says why to a screen reader and a touch user, not only in a
// tooltip: aria-disabled plus aria-describedby to a visible line.
func TestDisabledBackupIsDescribedByAVisibleLine(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordNone)
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(body, `id="devhd-why"`) || !strings.Contains(body, `aria-describedby="devhd-why"`) || !strings.Contains(body, `aria-disabled="true"`) {
		t.Fatal("Back up must be aria-disabled and described by the visible reason line")
	}
}

// Why (review L2, L3): the summary line names the firmware "no" and is built from rows by key, so
// reordering the rows cannot change what it says.
func TestFactsSummaryByKey(t *testing.T) {
	c := pathCard{Facts: []pathRow{{Key: keyFW, Value: "No"}, {Key: keyMQTT, Value: "On our broker"}, {Key: keyHTTP, Value: "Not reachable"}}}
	if got, want := c.FactsSummary(), "HTTP not reachable, MQTT on our broker, firmware server no"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

type fakeBroker struct{ same, sameURL bool }

func (b fakeBroker) Same(string, int) bool      { return b.same }
func (b fakeBroker) SameAsURL(string, int) bool { return b.sameURL }

// Why (#441): the device page names a device's broker only when it is not TasmoFleet's: such a
// device will not report live, which is worth a visible hint. Everywhere else the row stays
// silent. In particular, with MQTT switched off at runtime the broker matcher still exists but
// matches nothing, so the "TasmoFleet has a broker" test must come from the live MQTT switch,
// not from the matcher (else every device would be called foreign).
func TestOtherBrokerHintOnlyOnARealMismatch(t *testing.T) {
	other := model.Device{MQTTHost: "mqtt.other.internal", MQTTPort: 1884}
	tests := []struct {
		name string
		dev  model.Device
		mqtt string
		same bool
		hl   model.Health
		http bool // the device answers HTTP
		want bool
	}{
		{"other broker, MQTT on", other, "connected", false, model.Health{}, true, true},
		{"other broker, our connection down", other, "disconnected", false, model.Health{}, true, true},
		{"MQTT switched off at runtime", other, "disabled", false, model.Health{}, true, false},
		{"same broker by another name", other, "connected", true, model.Health{}, true, false},
		{"device has no MQTT host", model.Device{}, "connected", false, model.Health{}, true, false},
		{"MQTT off on the device (SetOption3 0) with a stored host", model.Device{MQTT: model.MQTTNone, MQTTHost: "mqtt.other.internal", MQTTPort: 1884}, "connected", false, model.Health{}, true, false},
		// Absolute times, so a changed window fails here: it must cover the slowest TelePeriod
		// (3600 s) and end by the 2 hours the CHANGELOG names. Silence counts only while TasmoFleet
		// is connected to its broker: during our own outage every device is silent.
		{"TelePeriod 3600: last message 90 minutes ago", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost, MQTTPort: 1884},
			"connected", false, model.Health{SeenMQTT: now0.Add(-90 * time.Minute), LWT: "Online"}, true, false},
		{"silent just over 2 hours, answers HTTP", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost, MQTTPort: 1884},
			"connected", false, model.Health{SeenMQTT: now0.Add(-125 * time.Minute), LWT: "Online"}, true, true},
		{"was on our broker, silent for days, but our connection is down", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost, MQTTPort: 1884},
			"disconnected", false, model.Health{SeenMQTT: now0.Add(-72 * time.Hour), LWT: "Online"}, true, false},
		// #580: "heard" is a recency, not a flag. The stored "ours" state and a retained LWT
		// outlive a broker move, so only fresh traffic on our broker silences the hint.
		{"never heard, HTTP-only device", other, "connected", false, model.Health{}, true, true},
		{"heard a minute ago", other, "connected", false, model.Health{SeenMQTT: now0.Add(-time.Minute), LWT: "Online"}, true, false},
		{"heard just inside the window", other, "connected", false, model.Health{SeenMQTT: now0.Add(-silentOnOurBroker + time.Minute)}, true, false},
		{"was on our broker, silent for days, answers HTTP", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost, MQTTPort: 1884},
			"connected", false, model.Health{SeenMQTT: now0.Add(-72 * time.Hour), LWT: "Online"}, true, true},
		{"was on our broker, retained LWT only, answers HTTP", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost, MQTTPort: 1884},
			"connected", false, model.Health{LWT: "Online"}, true, true},
		{"was on our broker, silent, HTTP does not answer (maybe switched off)", model.Device{MQTT: model.MQTTOurs, MQTTHost: other.MQTTHost},
			"connected", false, model.Health{SeenMQTT: now0.Add(-72 * time.Hour)}, false, false},
		{"silent, but the broker it names is ours", model.Device{MQTT: model.MQTTOurs, MQTTHost: "core-broker"},
			"connected", true, model.Health{SeenMQTT: now0.Add(-72 * time.Hour)}, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := &handler{d: Deps{
				MQTT:       func() string { return tc.mqtt },
				MQTTBroker: fakeBroker{same: tc.same},
				MQTTStatus: func() BrokerInfo { return BrokerInfo{Enabled: true, Host: "core-broker:1883"} },
			}}
			row, ok := h.otherBrokerRow(tc.dev, tc.hl, tc.http, now0)
			if ok != tc.want {
				t.Fatalf("hint = %v, want %v (%+v)", ok, tc.want, row)
			}
			if !ok {
				return
			}
			if row.Key != keyMQTT || row.Value != "Other broker" || row.Tone != ui.ToneWarn ||
				row.Sub != "Reports to mqtt.other.internal:1884, not to TasmoFleet's broker core-broker:1883, so its state does not arrive live over MQTT." {
				t.Fatalf("row: %+v", row)
			}
		})
	}
	h := &handler{d: Deps{MQTT: func() string { return "connected" }, MQTTBroker: fakeBroker{}}}
	if row, ok := h.otherBrokerRow(model.Device{MQTTHost: "b.example"}, model.Health{}, true, now0); !ok || strings.Contains(row.Sub, "broker core") || !strings.Contains(row.Sub, "b.example:1883") {
		t.Fatalf("without a status the default port shows and our broker is not named: %+v", row)
	}
	// no matcher at all (tasmofleet has no broker): no hint
	h = &handler{d: Deps{MQTT: func() string { return "connected" }}}
	if _, ok := h.otherBrokerRow(other, model.Health{}, true, now0); ok {
		t.Fatal("no matcher, no hint")
	}
}

// Why (#441): the hint reaches the page, in the MQTT row of the reach card, and a normal device
// shows no broker anywhere on the Connection card.
func TestOverviewPageShowsTheOtherBrokerHint(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, mqtt string
		want       bool
	}{{"mismatch", "connected", true}, {"MQTT off", "disabled", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupWith(t, func(d *Deps) {
				d.Inventory.(*fakeInv).devs[1] = model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", MQTT: model.MQTTOurs, MQTTHost: "mqtt.other.internal", MQTTPort: 1883,
					Identity: model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Variant: "tasmota"}}
				d.MQTT = func() string { return tc.mqtt }
				d.MQTTBroker = fakeBroker{}
				d.MQTTStatus = func() BrokerInfo { return BrokerInfo{Enabled: true, Host: "core-broker:1883"} }
				withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: {Now: now,
					HTTP: transport.HTTPState{State: transport.HTTPOK}}}})(d)
			})
			_, body := e.do(t, "GET", "/devices/1", "admin", nil)
			if got := strings.Contains(body, "Other broker"); got != tc.want {
				t.Fatalf("Other broker shown = %v, want %v", got, tc.want)
			}
			if got := strings.Contains(body, "MQTT on another broker"); got != tc.want {
				t.Fatalf("tile names the other broker = %v, want %v", got, tc.want)
			}
			if strings.Contains(body, "<dt>MQTT broker</dt>") {
				t.Fatal("the Connection card lists the MQTT broker again")
			}
		})
	}
}

// Why (#852, third review): while another device answers on a device's MQTT topic, the router sends its reads over HTTP
// while HTTP works and nothing that changes the device to that topic. The connection card's MQTT row said "Reading only"
// with "Topic kitchen · Changing the device over MQTT needs more: ...", which names the topic twice and claims MQTT
// still carries the reads. The row must say the topic is taken, warn, and give the router's sentence once.
func TestTheMQTTRowSaysWhenAnotherDeviceAnswersOnTheTopic(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordOwn)
	f.HTTP = transport.HTTPState{State: transport.HTTPOK}
	f.MQTT.TopicTakenSince = now.Add(-time.Hour)
	r := mqttRow(f)
	if r.Value != "Topic taken by another device" || r.Tone != ui.ToneWarn {
		t.Errorf("MQTT row = %q (%v), want %q with the warn tone", r.Value, r.Tone, "Topic taken by another device")
	}
	if want := sentence(transport.MQTTUnusable(f, true)); r.Sub != want {
		t.Errorf("sub = %q, want the router's sentence %q", r.Sub, want)
	}
	if n := strings.Count(r.Sub, "kitchen"); n != 1 {
		t.Errorf("sub %q names the topic %d times, want once", r.Sub, n)
	}
	f.MQTT.TopicTakenSince = time.Time{}
	if r := mqttRow(f); r.Value != "On our broker" {
		t.Errorf("MQTT row without the mark = %q, want %q", r.Value, "On our broker")
	}
}

// cardOfFacts builds the connection card the way the device page does: Choose's paths, the buttons' reasons, the rows.
func cardOfFacts(f transport.Facts) (*pathCard, deviceTabs) {
	p := transport.Choose(f)
	tab := deviceTabs{Health: model.HealthOnline}
	tab.applyPaths(p, true)
	return pathCardOf(view{}, model.Device{ID: 1}, f, p, tab, pwView{}), tab
}

// subsWith lists the rows of the card (facts and actions) whose sentence contains s.
// A sentence that starts a row is capitalised, so both spellings count (a reason that began with the text would not
// match a replacement of the lower-case one, and the test must notice).
func subsWith(c *pathCard, s string) []string {
	var keys []string
	for _, r := range append(append([]pathRow{}, c.Facts...), c.Actions...) {
		if strings.Contains(r.Sub, s) || strings.Contains(r.Sub, sentence(s)) {
			keys = append(keys, r.Key)
		}
	}
	return keys
}

// Why (#879): with a marked topic (#852) the router's whole sentence ("another device answers on the device's MQTT
// topic ... MQTT is used again once only this device answers there") was part of the reason of every action, so the card
// said it up to six times, a wall of text at 375 px. The MQTT row says it; each action row points to it and still says
// what it takes instead (its own path, /dl, the restore upload), so the card stays true for every row.
func TestTheTopicTakenReasonIsSaidOnceOnTheCard(t *testing.T) {
	for _, tc := range []struct {
		name     string
		firmware bool // FIRMWARE_BASE_URL is set: the Update row says why its commands stay on HTTP (#608); without it why it has no path
	}{{"firmware server set", true}, {"no firmware server", false}} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			f := mqttFacts(now, model.MQTTPasswordOwn)
			f.HTTP = transport.HTTPState{State: transport.HTTPOK}
			f.MQTT.TopicTakenSince = now.Add(-time.Hour)
			f.FirmwareBaseURL = tc.firmware
			full := transport.MQTTUnusable(f, true)
			if !strings.Contains(full, "another device answers on the device's MQTT topic kitchen") {
				t.Fatalf("the router no longer says what this test replaces: %q", full)
			}
			c, _ := cardOfFacts(f)
			if got := subsWith(c, full); len(got) != 1 || got[0] != keyMQTT {
				t.Errorf("the full sentence stands in the rows %v, want the MQTT row only", got)
			}
			want := []string{"Console and Settings: reading", "Console and Settings: changing", "Back up", "Restore", "Update (download)"}
			if got := subsWith(c, topicTakenShort); len(got) != len(want) {
				t.Errorf("rows that point to the MQTT row = %v, want %v", got, want)
			}
			for _, r := range c.Actions {
				for _, w := range want {
					if r.Key == w && !strings.Contains(r.Sub, topicTakenShort) {
						t.Errorf("%s says %q, want it to point to the MQTT row", r.Key, r.Sub)
					}
				}
				// The row keeps its own words: the pointer replaces the sentence, not the way the action goes.
				if r.Key == "Console and Settings: reading" && !strings.HasPrefix(r.Sub, "Over the device's HTTP API, because "+topicTakenShort) {
					t.Errorf("reading says %q, want the HTTP path named with the short reason", r.Sub)
				}
			}
		})
	}
}

// Why (#879): when HTTP fails too, writes, backups and restores have no path at all, and the HTTP failure is the cause the
// person can act on. Shortening the topic sentence must leave it in the row. The disabled buttons carry their reason as a
// title that is read on its own, without the MQTT row next to it, so it keeps the whole sentence.
func TestATakenTopicWithFailingHTTPKeepsBothCausesOnTheCard(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordOwn)
	f.MQTT.TopicTakenSince = now.Add(-time.Hour)
	full := transport.MQTTUnusable(f, true)
	c, tab := cardOfFacts(f)
	if got := subsWith(c, full); len(got) != 1 || got[0] != keyMQTT {
		t.Errorf("the full sentence stands in the rows %v, want the MQTT row only", got)
	}
	for _, r := range c.Actions {
		if r.Key != "Console and Settings: changing" && r.Key != "Back up" && r.Key != "Restore" {
			continue
		}
		if r.Value != "Not available" {
			t.Errorf("%s = %q, want Not available while HTTP fails and the topic is taken", r.Key, r.Value)
		}
		if !strings.Contains(r.Sub, topicTakenShort) {
			t.Errorf("%s says %q, want the short reason", r.Key, r.Sub)
		}
		if !strings.Contains(r.Sub, "cannot reach the device over HTTP") {
			t.Errorf("%s says %q, want the HTTP failure kept", r.Key, r.Sub)
		}
	}
	for name, why := range map[string]string{"Settings": tab.SettingsWhy, "Back up": tab.BackupWhy} {
		if !strings.Contains(why, full) {
			t.Errorf("the %s button says %q, want the whole sentence (it is read on its own)", name, why)
		}
	}
}

// Why (#879): "see MQTT above" is only true when the MQTT row gives the sentence. With another blocker first (the
// FullTopic differs) that row says Not usable with its own cause, so the action rows keep the whole sentence.
func TestTheTopicTakenPointerIsOnlyUsedWhenTheMQTTRowSaysIt(t *testing.T) {
	now := time.Now()
	f := mqttFacts(now, model.MQTTPasswordOwn)
	f.HTTP = transport.HTTPState{State: transport.HTTPOK}
	f.MQTT.TopicTakenSince = now.Add(-time.Hour)
	f.MQTT.FullTopic, f.MQTT.OurFullTopic = "%topic%/%prefix%/", "%prefix%/%topic%/"
	c, _ := cardOfFacts(f)
	if got := subsWith(c, "see MQTT above"); len(got) != 0 {
		t.Errorf("rows %v point to the MQTT row, which does not say the topic is taken", got)
	}
}

// Why (#812): a device held back by another device's unread group topic must say on its card which device that is,
// so the person knows whose identity to refresh. A device name is the person's own text: it reaches the page escaped,
// as text and in the disabled buttons' titles, never as markup.
func TestTheCardNamesTheDeviceWhoseUnreadGroupTopicHoldsTheWritesBack(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordOwn)
	f.HTTP = transport.HTTPState{State: transport.HTTPOK}
	f.MQTT.OthersGroupUnread = []string{`<b onmouseover="x()">garage</b>`}
	e := setupWith(t, withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}))
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	want := `the group topic of <b onmouseover="x()">garage</b> has not been read yet, so a message to this device's topic could reach it`
	if !strings.Contains(body, html.EscapeString(want)) {
		t.Fatalf("the card does not name the device that holds the writes back: want %q escaped", want)
	}
	if strings.Contains(body, `<b onmouseover`) {
		t.Fatal("a device name reached the page as markup")
	}
}

// Why (#609): a device learned to have no MQTT password must not read "Not set" or "Not known" on its page, which say
// a password is missing and transfers are blocked; it is a password like the others and transfers send it.
func TestTheNoPasswordModeIsShownAsAPassword(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordEmpty)
	r := passwordRow(model.Device{}, f, pwView{})
	if r.Value == "Not set" || r.Value == "Not known" || r.Tone == ui.ToneWarn || !strings.Contains(r.Sub, "No password (TasmoFleet sends an empty one)") {
		t.Fatalf("row = %+v", r)
	}
}

// Why (#987, found in the 0.41 live test): the Update row said "Download over MQTT", so a person could believe the
// firmware image crosses the broker. Only the commands (OtaUrl, Upgrade) do; the device fetches the image over HTTP
// from TasmoFleet's firmware server. The badge now names what has a transport of its own, the commands, and the note
// under it is the chooser's sentence that names both legs. A device on the MQTT path and one on the HTTP path must each
// read right.
func TestTheUpdateRowNamesTheCommandsAndTheImageSeparately(t *testing.T) {
	now := time.Now()
	overMQTT := mqttFacts(now, model.MQTTPasswordOwn) // HTTP fails, MQTT carries the commands
	overHTTP := mqttFacts(now, model.MQTTPasswordOwn)
	overHTTP.HTTP = transport.HTTPState{State: transport.HTTPOK}
	overHTTP.MQTT.Ours = false // MQTT is not usable: the commands stay on HTTP
	for _, tc := range []struct {
		name  string
		f     transport.Facts
		path  transport.Path
		badge string
		note  string
	}{
		{"DownloadMQTT", overMQTT, transport.DownloadMQTT, "Commands over MQTT", "Commands over MQTT, the image over HTTP from TasmoFleet's firmware server"},
		{"DownloadHTTP", overHTTP, transport.DownloadHTTP, "Commands over HTTP", "Commands over HTTP, the image over HTTP from TasmoFleet's firmware server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := transport.Choose(tc.f).Update; got != tc.path {
				t.Fatalf("the facts give %s, want %s", got, tc.path)
			}
			c, _ := cardOfFacts(tc.f)
			row := rowByKey(c.Actions, "Update (download)")
			if row.Value != tc.badge {
				t.Errorf("badge %q, want %q", row.Value, tc.badge)
			}
			if !strings.HasPrefix(row.Sub, tc.note) {
				t.Errorf("note %q must start with %q", row.Sub, tc.note)
			}
			if strings.Contains(row.Value, "Download over") || strings.Contains(row.Sub, "download over MQTT") {
				t.Errorf("the row says the download goes over MQTT: %+v", row)
			}
		})
	}
}

// Why (#987): the siblings of the Update badge made the same mistake, each naming one leg only ("Upload over HTTP"
// for a push whose commands also go over HTTP, "Upload over MQTT" for commands over MQTT). A row without a path keeps
// the exact word the summary line counts.
func TestEveryUpdateBadgeNamesTheCommandsTransport(t *testing.T) {
	for p, want := range map[transport.Path]string{
		transport.DownloadHTTP: "Commands over HTTP", transport.PushHTTP: "Commands over HTTP", transport.PushSafeboot: "Commands over HTTP",
		transport.DownloadMQTT: "Commands over MQTT", transport.PushMQTT: "Commands over MQTT",
		transport.HTTP: "HTTP", transport.MQTT: "MQTT", transport.None: "Not available",
	} {
		if got := pathLabel(p); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}
