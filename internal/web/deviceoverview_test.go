package web

import (
	"bufio"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/health"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// Tests of the reworked device Overview (#145), its live refresh (#126, #160) and the shapes of
// the mockups in docs/design/device-overview.

func meter(w, today, yest, total float64) health.EnergyChannel {
	return health.EnergyChannel{Power: f64(w), Today: f64(today), Yesterday: f64(yest), Total: f64(total)}
}

func tileKeys(tiles []tile) string {
	var keys []string
	for _, t := range tiles {
		keys = append(keys, t.Key)
	}
	return strings.Join(keys, ",")
}

var now0 = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

// onlineHealth is a device that answers on both channels.
func onlineHealth(power map[string]string) model.Health {
	return model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0, SeenMQTT: now0, LWT: "Online", UptimeSec: 3*86400 + 2*3600, RSSI: 58, Power: power}
}

// Why: the tile row is one row of equal tiles and never has holes: a tile that does not apply is
// not built. Power and Energy exist only with a meter, Wi-Fi turns into Link on Ethernet, and
// Policy only when the fleet has rules (a device no rule applies to says so). The order is fixed (the eight mockup shapes of #145).
func TestTilesCoverTheDeviceShapes(t *testing.T) {
	mqtt := model.Device{MQTT: model.MQTTOurs}
	okPolicy := &policyCard{Rules: 7}
	tests := []struct {
		name string
		in   overviewIn
		want string
	}{
		{"1 relay, meter, Wi-Fi", overviewIn{Dev: mqtt, Health: onlineHealth(map[string]string{"POWER": "ON"}),
			Tele: health.Telemetry{Energy: map[string]health.EnergyChannel{"": meter(133, 0.45, 0, 8.5)}}, Policy: okPolicy}, "power,energy,wifi,uptime,reach,policy"},
		{"1 relay, no meter, Wi-Fi", overviewIn{Dev: mqtt, Health: onlineHealth(map[string]string{"POWER": "ON"}), Policy: okPolicy}, "wifi,uptime,reach,policy"},
		{"4 relays over Ethernet, no meter", overviewIn{Dev: mqtt, Health: onlineHealth(nil), Facts: snapFacts{Wired: true}, Policy: okPolicy}, "link,uptime,reach,policy"},
		{"no policy configured", overviewIn{Dev: mqtt, Health: onlineHealth(nil)}, "wifi,uptime,reach"},
		{"policy, no rule applies to the device", overviewIn{Dev: mqtt, Health: onlineHealth(nil), Policy: &policyCard{}}, "wifi,uptime,reach,policy"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tileKeys(tilesOf(tc.in)); got != tc.want {
				t.Fatalf("tiles %s, want %s", got, tc.want)
			}
		})
	}
}

// Why: several channels report as arrays; the Power tile adds them up and says so, and the Energy
// tile adds the counters, with yesterday and the lifetime total as its subline.
func TestPowerTilesSumTheChannels(t *testing.T) {
	tl := powerTiles(health.Telemetry{Energy: map[string]health.EnergyChannel{
		"1": meter(42, 0.5, 0.4, 100), "2": meter(96, 0.7, 0.8, 200), "3": meter(20, 0.2, 0.2, 100), "4": meter(0, 0, 0.64, 12)}})
	if len(tl) != 2 || tl[0].Value != "158 W" || tl[0].Sub != "all channels" {
		t.Fatalf("power: %+v", tl)
	}
	if tl[1].Value != "1.40 kWh" || tl[1].Sub != "Yesterday 2.04 · Total 412" {
		t.Fatalf("energy: %+v", tl[1])
	}
	one := powerTiles(health.Telemetry{Energy: map[string]health.EnergyChannel{"": meter(133, 0.45, 0, 8.5)}})
	if one[0].Value != "133 W" || one[0].Sub != "now" || one[1].Sub != "Yesterday 0.00 · Total 8.5" {
		t.Fatalf("single meter: %+v", one)
	}
	if powerTiles(health.Telemetry{}) != nil {
		t.Fatal("a device without a meter has no Power tile")
	}
}

// Why: the signal bar answers "can I trust this link": plain above -60 dBm (colour is for what needs attention, #1305),
// amber down to -75, red below (the weak Wi-Fi of mockup 4 and 8).
func TestWifiTileBarToneFollowsTheSignal(t *testing.T) {
	for _, tc := range []struct {
		dbm  int
		tone ui.Tone
	}{{-48, ui.ToneNeutral}, {-59, ui.ToneNeutral}, {-60, ui.ToneWarn}, {-71, ui.ToneWarn}, {-75, ui.ToneWarn}, {-76, ui.ToneDanger}, {-90, ui.ToneDanger}} {
		in := overviewIn{Health: model.Health{RSSI: 52}, Tele: health.Telemetry{SignalDBm: tc.dbm, HasSignal: true}, Facts: snapFacts{SSID: "IoT", Channel: 11}}
		tl := linkTile(in)
		if tl.BarTone != tc.tone || tl.Bar == 0 {
			t.Errorf("%d dBm: tone %q bar %d, want %q", tc.dbm, tl.BarTone, tl.Bar, tc.tone)
		}
		if tl.Value != strconvDBm(tc.dbm) || tl.Sub != "52 % · IoT · ch 11" {
			t.Errorf("%d dBm: value %q sub %q", tc.dbm, tl.Value, tl.Sub)
		}
	}
	wired := linkTile(overviewIn{Facts: snapFacts{Wired: true}})
	if wired.Key != "link" || wired.Value != "Ethernet" || wired.Sub != "Wi-Fi off" || wired.Bar != 0 {
		t.Errorf("wired: %+v", wired)
	}
}

func strconvDBm(n int) string { return strings.TrimSpace(strings.Join([]string{itoa(n), "dBm"}, " ")) }

// Why: "Reachability" tells HTTP-only devices from devices on our broker, and an offline device
// says Offline instead of looking half-alive ("MQTT not configured" must not read as a fault).
func TestReachTileSaysWhichChannelsAnswer(t *testing.T) {
	ours := model.Device{MQTT: model.MQTTOurs}
	tests := []struct {
		name       string
		d          model.Device
		hl         model.Health
		http       transport.HTTPState
		value, sub string
		tone       ui.Tone
	}{
		{"both", ours, onlineHealth(nil), httpFresh, "MQTT · HTTP", "Connected · Reachable", ""},
		{"HTTP only", model.Device{}, model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0}, httpFresh, "HTTP", "Reachable · MQTT not configured", ""},
		{"on our broker but silent", ours, model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0}, httpFresh, "HTTP", "Reachable · MQTT not connected", ui.ToneWarn},
		{"offline", ours, model.Health{State: model.HealthOffline, LastSeen: now0, LWT: "Offline"}, transport.HTTPState{}, "Offline", "MQTT LWT offline · HTTP no answer", ui.ToneNeutral},
		{"never answered", model.Device{}, model.Health{State: model.HealthUnknown}, transport.HTTPState{}, "Unknown", "The device has not answered yet", ui.ToneNeutral},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := reachTile(tc.d, tc.hl, tc.http, now0, false)
			if got.Value != tc.value || got.Sub != tc.sub || got.Tone != tc.tone {
				t.Fatalf("got %q / %q / %q", got.Value, got.Sub, got.Tone)
			}
		})
	}
}

// Why (#580): a device on another broker is not "MQTT not configured" (the card below says
// "Other broker"): the tile must say where its MQTT is, whether the device never joined our
// broker or just stopped sending on it after a move. Without the hint the old wording stays.
func TestReachTileNamesTheOtherBroker(t *testing.T) {
	other := model.Device{MQTT: model.MQTTOurs, MQTTHost: "mqtt.other.internal"}
	moved := model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0, SeenMQTT: now0.Add(-72 * time.Hour), LWT: "Online"}
	for _, tc := range []struct {
		name       string
		d          model.Device
		hl         model.Health
		http       transport.HTTPState
		other      bool
		value, sub string
	}{
		{"never on ours", model.Device{MQTTHost: "mqtt.other.internal"}, model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0}, httpFresh, true, "HTTP", "Reachable · MQTT on another broker"},
		{"moved away from ours", other, moved, httpFresh, true, "HTTP", "Reachable · MQTT on another broker"},
		{"HTTP failing", model.Device{}, model.Health{State: model.HealthOnline, LastSeen: now0}, transport.HTTPState{State: transport.HTTPFailing}, true, "No live link", "HTTP not reachable · MQTT on another broker"},
		{"no hint keeps the old wording", model.Device{}, model.Health{State: model.HealthOnline, LastSeen: now0, SeenHTTP: now0}, httpFresh, false, "HTTP", "Reachable · MQTT not configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := reachTile(tc.d, tc.hl, tc.http, now0, tc.other)
			if got.Value != tc.value || got.Sub != tc.sub {
				t.Fatalf("got %q / %q, want %q / %q", got.Value, got.Sub, tc.value, tc.sub)
			}
		})
	}
}

// Why: Policy is "n / m": plain when everything matches (#1305), amber naming the first failing
// setting (not just a count), and only an admin gets "Make compliant…".
func TestPolicyTileNamesTheFirstFailingSetting(t *testing.T) {
	if tl := policyTile(&policyCard{Rules: 7}, false); tl.Value != "7 / 7" || tl.Tone != "" || tl.Sub != "Matches all rules" || tl.Fix {
		t.Fatalf("compliant: %+v", tl)
	}
	bad := &policyCard{Rules: 7, CanFix: true, Deviations: []deviation{{Rule: "Telemetry", Have: "TelePeriod 60", Want: "300"}, {Rule: "x", Have: "SetOption0 1", Want: "0"}}}
	if tl := policyTile(bad, false); tl.Value != "5 / 7" || tl.Tone != ui.ToneWarn || tl.Sub != "TelePeriod 60 → 300 (+1 more)" || !tl.Fix {
		t.Fatalf("deviating: %+v", tl)
	}
	bad.CanFix = false
	if tl := policyTile(bad, false); tl.Fix {
		t.Fatal("an operator gets no fix")
	}
	if tl := policyTile(&policyCard{Rules: 7}, true); tl.Sub != "Last check before going offline" {
		t.Fatalf("offline: %+v", tl)
	}
	if policyTile(nil, false) != nil {
		t.Fatal("no policy, no tile")
	}
}

// Why: a device that no rule applies to must not read as compliant (#986): the tile says that
// no rule applies, neutral, and offers no fix, because there is nothing to make compliant.
func TestPolicyTileSaysWhenNoRuleAppliesToTheDevice(t *testing.T) {
	tl := policyTile(&policyCard{CanFix: true}, false)
	if tl == nil || tl.Value != "None" || tl.Sub != "No rules apply to this device" || tl.Tone != ui.ToneNeutral || tl.Fix {
		t.Fatalf("no rule applies: %+v", tl)
	}
	if tl := policyTile(&policyCard{}, true); tl == nil || tl.Sub != "No rules apply to this device" {
		t.Fatalf("offline device, no rule applies: %+v", tl)
	}
}

// Why: the relay box is the same box for one relay and four. Watts per relay only when the
// device meters each channel (as many channels as relays); otherwise the state, so that one
// shared meter is never shown as a reading of one relay.
func TestRelayBoxMeteringLabelsAndPerChannelWatts(t *testing.T) {
	four := map[string]string{"POWER1": "ON", "POWER2": "ON", "POWER3": "ON", "POWER4": "OFF"}
	perChannel := health.Telemetry{Energy: map[string]health.EnergyChannel{"1": meter(42, 0, 0, 0), "2": meter(96, 0, 0, 0), "3": meter(20, 0, 0, 0), "4": meter(0, 0, 0, 0)}}
	box := relayBoxOf(model.Health{Power: four}, perChannel, nil, true)
	if box.Right != "3 of 4 on · metered per channel" || box.Rows[0].Line != "42 W" || box.Rows[3].Line != "0 W" || box.Rows[1].Cmd != "POWER2" {
		t.Fatalf("per channel: %+v", box)
	}
	two := map[string]string{"POWER1": "ON", "POWER2": "OFF"}
	shared := relayBoxOf(model.Health{Power: two}, health.Telemetry{Energy: map[string]health.EnergyChannel{"": meter(60, 0, 0, 0)}}, nil, true)
	if shared.Right != "1 of 2 on · one meter for all" || shared.Rows[0].Line != "On" || shared.Rows[1].Line != "Off" {
		t.Fatalf("one meter for two relays: %+v", shared)
	}
	// a meter with 3 channels on 2 relays is not "per channel": counts differ
	if odd := relayBoxOf(model.Health{Power: two}, health.Telemetry{Energy: map[string]health.EnergyChannel{"1": meter(1, 0, 0, 0), "2": meter(2, 0, 0, 0), "3": meter(3, 0, 0, 0)}}, nil, true); odd.Rows[0].Line != "On" {
		t.Fatalf("channel count differs from relay count: %+v", odd)
	}
	none := relayBoxOf(model.Health{Power: four}, health.Telemetry{}, nil, true)
	if none.Right != "3 of 4 on" || none.Rows[0].Line != "On" {
		t.Fatalf("no meter: %+v", none)
	}
	one := relayBoxOf(model.Health{Power: map[string]string{"POWER": "ON"}}, health.Telemetry{Energy: map[string]health.EnergyChannel{"": meter(133, 0, 0, 0)}}, nil, true)
	if one.Right != "metered" || one.Rows[0].Cmd != "POWER" || one.Rows[0].Line != "On" {
		t.Fatalf("one relay: %+v", one)
	}
	if relayBoxOf(model.Health{}, health.Telemetry{}, nil, true) != nil {
		t.Fatal("a device without relays has no relay box")
	}
}

// Why (#441, #1112): the card of the medium shows how the device is connected: SSID/BSSID/channel on Wi-Fi, the
// Ethernet MAC on a cable. The address TasmoFleet uses is the Connection card's (addressRows). The device's MQTT broker
// is not a network fact and does not belong in this card; the Connection card says so when the broker is a different one.
func TestConnectionCardFollowsTheLink(t *testing.T) {
	wifi := connOf(overviewIn{Dev: model.Device{Address: "172.27.13.26", MQTTHost: "mqtt.home.internal"}, Facts: snapFacts{Gateway: "172.27.13.1", SSID: "IoT", BSSID: "8C:30", Channel: 11}})
	if wifi.Title != "Wi-Fi" || kvKeys(wifi.Rows) != "Gateway,SSID,BSSID,Channel" || wifi.Rows[3].Value != "11 (2.4 GHz)" {
		t.Fatalf("wifi: %+v", wifi)
	}
	eth := connOf(overviewIn{Dev: model.Device{Address: "172.27.13.44", MAC: "aa", MACs: []string{"aa", "bb"}}, Facts: snapFacts{Wired: true, Gateway: "172.27.13.1", Subnet: "255.255.255.0", DNS: "172.27.13.1, 9.9.9.9"}})
	if eth.Title != "Ethernet" || kvKeys(eth.Rows) != "Gateway,Subnet mask,DNS,Ethernet MAC" || eth.Rows[1].Value != "255.255.255.0" || eth.Rows[2].Value != "172.27.13.1, 9.9.9.9" || eth.Rows[3].Value != "bb" {
		t.Fatalf("ethernet: %+v", eth)
	}
}

func kvKeys(rows []ui.KVRow) string {
	var k []string
	for _, r := range rows {
		k = append(k, r.Key)
	}
	return strings.Join(k, ",")
}

// Why: Identity is the static facts in a fixed order. The device's own fields (StatusFWR, #289) follow the card's own
// rows in the closed Firmware details fold (#1112), TasmoFleet's reading comes last and carries the flash size.
func TestIdentityRowsFollowTheMockup(t *testing.T) {
	e := setup(t)
	d := e.inv.devs[1]
	d.Identity.Hardware, d.Identity.FlashSizeKB = "ESP8266EX", 2048
	e.inv.devs[1] = d
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	i := strings.Index(body, `id="dc-ident"`)
	ident := body[i : i+strings.Index(body[i:], `</section>`)] // the card, wherever the stacks put it
	if !strings.Contains(ident, "2 MB") {
		t.Errorf("identity:\n%s", ident)
	}
	last, order := -1, []string{"<dt>TasmoFleet ID", "<dt>Device name", "<dt>Hostname", "<dt>MQTT topic", "<dt>MAC", "Firmware details", "<dt>Chip", "<dt>Variant", "<dt>Flash size"}
	for _, k := range order {
		at := strings.Index(ident, k)
		if at < last {
			t.Fatalf("%s is out of order", k)
		}
		last = at
	}
}

// Why (#126): the overview must follow the device without a reload. The live region asks for
// itself on the events of this device only (the stream is shared by every page, so the event
// names carry the id) and on resync (#160).
func TestOverviewLiveRegionListensToThisDeviceOnly(t *testing.T) {
	e := setup(t)
	_, body := e.do(t, "GET", "/devices/1", "operator", nil)
	for _, want := range []string{`hx-get="/tf/devices/1/live?act=`, `sse:devstate-1 throttle:2s`, `sse:devjob-1 throttle:2s`, `sse:power-1 throttle:10s`, `sse:uptime-1 throttle:10s`, `sse:resync`} {
		if !strings.Contains(body, want) {
			t.Errorf("live region lacks %q", want)
		}
	}
	if strings.Contains(body, "devstate-2") || strings.Contains(body, "sse:state") {
		t.Error("the region must not listen to other devices' events")
	}
}

// Why (#126): the live answer carries the region, the Activity box, the header and the banner slot,
// and not the Identity card while what it shows is unchanged (it holds answers and notices a swap
// would erase; #1003 swaps it when it changed).
func TestLiveAnswerCarriesTheRegionsButNotTheIdentity(t *testing.T) {
	e := setupWith(t, func(d *Deps) {
		d.Health.(fakeHealth)[1] = model.Health{DeviceID: 1, State: model.HealthOffline, LastSeen: now0, Power: map[string]string{"POWER": "ON"}}
	})
	_, page := e.do(t, "GET", "/devices/1", "operator", nil)
	sig := regexp.MustCompile(`id="identsig" name="ident" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if sig == nil {
		t.Fatal("the page names no Identity signature")
	}
	resp, body := e.do(t, "GET", "/devices/1/live?ident="+sig[1], "operator", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{`id="devlive"`, `<section id="devact"`, `hx-swap-oob="true"`, `id="devhd"`, `id="devhd-slot"`, `id="devhd-off"`} {
		if !strings.Contains(body, want) {
			t.Errorf("live answer lacks %q", want)
		}
	}
	for _, bad := range []string{`id="identity"`, `id="devconn"`, "<html", "csrf-leak"} {
		if strings.Contains(body, bad) {
			t.Errorf("live answer carries %q", bad)
		}
	}
	if r, _ := e.do(t, "GET", "/devices/99/live", "operator", nil); r.StatusCode != 404 {
		t.Errorf("unknown device: %d", r.StatusCode)
	}
}

// Why (#126): a relay switched on the overview updates the box without a reload: the answer to the
// htmx post is the live region with the new state ("n of m on" included), also before the health
// tracker has heard of it. A failed command is said in place.
func TestRelaySwitchAnswersWithTheLiveRegion(t *testing.T) {
	f := &fakeCmd{state: "OFF"}
	e := setupWith(t, func(d *Deps) {
		d.Health.(fakeHealth)[1] = model.Health{DeviceID: 1, State: model.HealthOnline, LastSeen: time.Now(), SeenHTTP: time.Now(), Power: map[string]string{"POWER1": "ON", "POWER2": "ON"}}
		d.DeviceCmd = f
	})
	resp, body := e.do(t, "POST", "/devices/1/power/2", "operator", url.Values{"csrf": {"tok"}, "action": {"OFF"}, "back": {"device"}}, "HX-Request", "true")
	if resp.StatusCode != 200 || !strings.Contains(body, `id="devlive"`) || !strings.Contains(body, "1 of 2 on") || !strings.Contains(body, `aria-label="Relay 2 is Off: switch it On"`) {
		t.Fatalf("status %d:\n%s", resp.StatusCode, body)
	}
	if strings.Contains(body, `id="identity"`) {
		t.Error("the switch answer carries the Identity card")
	}
	f.powerErr = context.DeadlineExceeded
	_, failed := e.do(t, "POST", "/devices/1/power/2", "operator", url.Values{"csrf": {"tok"}, "action": {"OFF"}, "back": {"device"}}, "HX-Request", "true")
	if !strings.Contains(failed, `role="alert"`) || !strings.Contains(failed, "did not answer in time") {
		t.Errorf("a failed switch must say why in place:\n%s", failed)
	}
}

// Why: telemetry may arrive every few seconds; one refresh reads the policy report exactly once
// (it is the dearest part of the page: all rules over all devices, from stored values) and the
// htmx throttle bounds refreshes to one per 2 s.
func TestLiveRefreshReadsThePolicyReportOnce(t *testing.T) {
	fp := &fakePolicy{rep: PolicyReport{Rules: []policy.Rule{{Command: "TelePeriod", Want: "300"}}}}
	e := setupWith(t, func(d *Deps) { d.Policy = fp })
	e.do(t, "GET", "/devices/1/live", "operator", nil)
	if len(fp.live) != 1 || fp.live[0] {
		t.Fatalf("report calls %v: one, stored values only (live=false)", fp.live)
	}
}

// readStream opens the event stream, publishes ev until the stream has sent until (when ev has a
// topic), and returns what it read. since is the page's sequence number.
func readStream(t *testing.T, e *env, since string, ev *events.Event, until string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/tf/events?since="+since, nil)
	req.Header.Set("X-Test-Role", "operator")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ev != nil {
		go func() {
			for ctx.Err() == nil {
				e.hub.Publish(*ev)
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	rd := bufio.NewReader(resp.Body)
	var got string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !strings.Contains(got, until) {
			line, err := rd.ReadString('\n')
			got += line
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
	}
	return got
}

// Why (#126): a state change of device 1 reaches only listeners of device 1; a job of device 1 too.
func TestStreamNamesDeviceEventsWithTheDeviceID(t *testing.T) {
	e := setup(t)
	hl := model.Health{DeviceID: 1, State: model.HealthOffline, LastSeen: time.Now(), Power: map[string]string{"POWER": "ON"}}
	got := readStream(t, e, "999999999", &events.Event{Topic: events.TopicHealth, Payload: hl}, "devstate-1")
	if !strings.Contains(got, "event: devstate-1\n") || strings.Contains(got, "devstate-2") {
		t.Errorf("health change:\n%s", got)
	}
	got = readStream(t, e, "999999999", &events.Event{Topic: events.TopicJob, Payload: model.Job{ID: 5, DeviceID: 1}}, "devjob-1")
	if !strings.Contains(got, "event: devjob-1\n") || strings.Contains(got, "devjob-2") {
		t.Errorf("job:\n%s", got)
	}
}

// Why (#160): the page is built from data older than the stream. A stream opened for a page
// built before events were published must say "resync" at once, or the page keeps showing the
// state of render time (a device Online that went Offline in between) until another event for
// that device arrives. A page that is up to date gets no needless refresh.
func TestStreamResyncsWhenEventsCameBetweenRenderAndConnect(t *testing.T) {
	e := setup(t)
	stale := "0"
	e.hub.Publish(events.Event{Topic: events.TopicBackup}) // seq is now > 0: a change after a page built at 0
	if got := readStream(t, e, stale, nil, "event: resync"); !strings.Contains(got, "event: resync\n") {
		t.Fatalf("a stale page gets no resync:\n%q", got)
	}
	_, body := e.do(t, "GET", "/devices", "operator", nil)
	if !strings.Contains(body, `sse-connect="/tf/events?since=`) {
		t.Fatal("the page does not hand its sequence number to the stream")
	}
	current := strconvSeq(e.hub.Seq())
	if got := readStream(t, e, current, nil, "event: resync"); strings.Contains(got, "event: resync") {
		t.Fatalf("an up-to-date page must not be told to refresh:\n%q", got)
	}
}

func strconvSeq(n uint64) string { return itoa(int(n)) }

// Why (D2): a relay shows the name its device gives it; Tasmota's untouched defaults ("Tasmota",
// "Tasmota2", ...) say nothing and stay "Relay N". A name missing for a relay (fewer FriendlyNames
// than relays) falls back too.
func TestRelayNamesComeFromTheDeviceUnlessTheyAreDefaults(t *testing.T) {
	for _, tc := range []struct {
		names []string
		n     int
		want  string
	}{
		{[]string{"Monitor", "PC"}, 1, "Monitor"},
		{[]string{"Monitor", "PC"}, 2, "PC"},
		{[]string{"Tasmota", "Tasmota2"}, 1, "Relay 1"},
		{[]string{"Tasmota", "Tasmota2"}, 2, "Relay 2"},
		{[]string{"Tasmota", "Tasmota12"}, 2, "Relay 2"},
		{[]string{"Tasmota lamp"}, 1, "Tasmota lamp"},
		{[]string{"Monitor"}, 2, "Relay 2"},
		{[]string{" "}, 1, "Relay 1"},
		{nil, 3, "Relay 3"},
	} {
		if got := relayName(tc.names, tc.n); got != tc.want {
			t.Errorf("%v relay %d: %q, want %q", tc.names, tc.n, got, tc.want)
		}
	}
	box := relayBoxOf(model.Health{Power: map[string]string{"POWER1": "ON", "POWER2": "OFF"}}, health.Telemetry{}, []string{"Monitor", "Tasmota2"}, true)
	if box.Rows[0].Name != "Monitor" || box.Rows[1].Name != "Relay 2" || box.Rows[0].Aria != "Monitor is On: switch it Off" {
		t.Fatalf("%+v", box.Rows)
	}
}

// Why (#127): the OTA URL the device would update from is a row of Identity, only when the prober
// found one (never an empty "Unknown" row for devices that were not read yet).
func TestIdentityShowsTheOTAURLOnlyWhenKnown(t *testing.T) {
	e := setup(t)
	_, none := e.do(t, "GET", "/devices/1", "admin", nil)
	if strings.Contains(none, "OTA URL") {
		t.Error("an OTA URL row without a value")
	}
	d := e.inv.devs[1]
	d.OTAURL = "http://ota.tasmota.local/tasmota32/release/tasmota32s3.bin"
	e.inv.devs[1] = d
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(body, "<dt>OTA URL</dt>") || !strings.Contains(strings.ReplaceAll(body, "<wbr>", ""), "ota.tasmota.local") {
		t.Errorf("OTA URL row missing: %s", between(body, "Firmware", "MAC"))
	}
	if strings.Index(body, "<dt>OTA URL</dt>") < strings.Index(body, "<dt>Firmware</dt>") {
		t.Error("OTA URL belongs after Firmware")
	}
}

// Why (#145, D5): a device without a relay gets a Sensors box instead of the relay box, filled from
// MQTT telemetry only (no Status 10 polling). A device with nothing to show gets no box at all, not a card that
// explains its own emptiness (#1112, A2-014).
func TestSensorsBoxReplacesTheRelayBox(t *testing.T) {
	tele := health.Telemetry{Sensors: []health.SensorReading{
		{Sensor: "BME280", Name: "Temperature", Value: 12.4, Unit: "°C"},
		{Sensor: "BME280", Name: "Pressure", Value: 1012, Unit: "hPa"},
		{Sensor: "BH1750", Name: "Illuminance", Value: 3400.256, Unit: "lx"},
	}}
	box := sensorBoxOf(overviewIn{Dev: model.Device{MQTT: model.MQTTOurs}, Health: onlineHealth(nil), Tele: tele})
	if box == nil || len(box.Cells) != 3 || box.Right != "no relay" {
		t.Fatalf("%+v", box)
	}
	want := []sensorCell{{"Temperature · BME280", "12.4 °C"}, {"Pressure · BME280", "1012 hPa"}, {"Illuminance · BH1750", "3400.26 lx"}}
	for i, c := range want {
		if box.Cells[i] != c {
			t.Errorf("cell %d: %+v, want %+v", i, box.Cells[i], c)
		}
	}
	if b := sensorBoxOf(overviewIn{Dev: model.Device{}, Health: model.Health{State: model.HealthOnline, SeenHTTP: now0}}); b != nil {
		t.Errorf("HTTP-only device without readings: %+v", b)
	}
	if b := sensorBoxOf(overviewIn{Dev: model.Device{MQTT: model.MQTTOurs}, Health: onlineHealth(nil)}); b != nil {
		t.Errorf("no readings yet: %+v", b)
	}
}

// Why: the page shows a sensor box for a relay-less device and a relay box for one with relays,
// never both; the box says "Last reported" in words when the device is offline (its readings are
// stale). It is not drawn at half opacity: that dropped the text below the AA contrast (#1071).
func TestOverviewShowsSensorsOnlyWithoutRelays(t *testing.T) {
	var hh telemetryHealth
	e := setupWith(t, func(d *Deps) {
		hh = telemetryHealth{fakeHealth: d.Health.(fakeHealth), tele: map[model.DeviceID]health.Telemetry{
			1: {Sensors: []health.SensorReading{{Sensor: "BME280", Name: "Temperature", Value: 12.4, Unit: "°C"}}},
		}}
		hh.fakeHealth[1] = model.Health{DeviceID: 1, State: model.HealthOnline, LastSeen: time.Now(), SeenHTTP: time.Now(), SeenMQTT: time.Now(), LWT: "Online"}
		d.Health = hh
	})
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(body, `<h2 id="dc-sensors">Sensors</h2>`) || !strings.Contains(body, "Temperature · BME280") || !strings.Contains(body, "12.4 °C") || strings.Contains(body, `id="dc-relays"`) {
		t.Errorf("sensor device:\n%s", body)
	}
	if strings.Contains(sliceBetween(body, `aria-labelledby="dc-sensors"`, `</section>`), "Last reported") {
		t.Error("an online device's sensors are current: no Last reported label")
	}
	hh.fakeHealth[1] = model.Health{DeviceID: 1, State: model.HealthOffline, LastSeen: time.Now().Add(-time.Hour)}
	_, off := e.do(t, "GET", "/devices/1", "admin", nil)
	if box := sliceBetween(off, `aria-labelledby="dc-sensors"`, `</section>`); !strings.Contains(box, "Last reported") || strings.Contains(box, "is-dim") {
		t.Errorf("offline sensors must say Last reported and carry no dim:\n%s", off)
	}
}

// Why (#1071): an offline device shows what it last reported, and the page must say so in words:
// the former half-opacity dim dropped every tile and card to 2.1 to 4.0 against the AA bar of 4.5
// and told a screen reader nothing (aria-disabled on a section, which is not a control). The
// Reachability tile is the exception: its "Offline" is the current state, not a last report. The
// label sits once in the heading line of each tile and of the Relays, Connection and Identity cards, and an online
// page carries it only as a hidden span in the two cards the live refresh does not swap.
func TestOfflineDeviceSaysLastReported(t *testing.T) {
	e := setupWith(t, func(d *Deps) {
		d.Health.(fakeHealth)[1] = model.Health{DeviceID: 1, State: model.HealthOffline, LastSeen: time.Now().Add(-5 * time.Hour), Since: time.Now().Add(-5 * time.Hour), Power: map[string]string{"POWER": "OFF"}}
	})
	tiles := func(body string) map[string]string {
		got := map[string]string{}
		for _, m := range regexp.MustCompile(`(?s)<div class="itile" data-tile="(\w+)"><div class="itile-l">(.*?)</div>`).FindAllStringSubmatch(body, -1) {
			got[m[1]] = m[0]
		}
		return got
	}
	_, off := e.do(t, "GET", "/devices/1", "admin", nil)
	got := tiles(off)
	reach, ok := got["reach"]
	if !ok || len(got) < 2 {
		t.Fatalf("the offline page needs the Reachability tile and at least one other: %v", got)
	}
	if strings.Contains(reach, "Last reported") {
		t.Errorf("Reachability shows the current state, not a last report: %s", reach)
	}
	if !strings.Contains(off, `>Offline</div>`) {
		t.Error("the Reachability tile says Offline")
	}
	for key, tile := range got {
		if key != "reach" && !strings.Contains(tile, `data-stale><span class="bdg t-neutral">Last reported</span>`) {
			t.Errorf("tile %q must say Last reported: %s", key, tile)
		}
	}
	for _, card := range []string{`aria-labelledby="dc-relays"`, `aria-labelledby="dc-conn"`, `aria-labelledby="dc-ident"`} {
		if sec := sliceBetween(off, card, `</section>`); !strings.Contains(sec, `data-stale><span class="bdg t-neutral">Last reported</span>`) || strings.Contains(sec, "data-stale hidden") {
			t.Errorf("the card %s must show Last reported while the device is offline:\n%s", card, sec)
		}
	}
	// What was an opacity is now a word: nothing on the page is dimmed, and no section claims to be disabled.
	for _, old := range []string{"is-dim", "dev-dim", "data-dim"} {
		if strings.Contains(off, old) {
			t.Errorf("the offline page still carries %q: opacity on text is what #1071 removed", old)
		}
	}
	if regexp.MustCompile(`<(section|div)\b[^>]*aria-disabled="true"`).MatchString(off) {
		t.Error("aria-disabled belongs on a control, not on a section or a tile")
	}

	_, on := e.do(t, "GET", "/devices/2", "admin", nil)
	for _, card := range []string{`aria-labelledby="dc-conn"`, `aria-labelledby="dc-ident"`} {
		if sec := sliceBetween(on, card, `</section>`); !strings.Contains(sec, `data-stale hidden>`) {
			t.Errorf("the card %s is not swapped by the live refresh: its label is always there and hidden while online:\n%s", card, sec)
		}
	}
	if strings.Contains(sliceBetween(on, `id="devlive"`, `aria-labelledby="dc-conn"`), "Last reported") {
		t.Error("the live region is rendered from the state: an online device has no label in it")
	}
}

// Why: this is the shape a real multi-channel meter reports (and the simulator, from the fleet's
// captures): Power as an array, one value per channel, but Today, Yesterday and Total once, summed
// over the channels. The scalar counters are not a fifth channel: counting them as one made a
// 4-relay strip "5 meter channels" instead of "metered per channel".
func TestMultiChannelMeterWithSummedCountersIsStillPerChannel(t *testing.T) {
	tele := health.Telemetry{Energy: map[string]health.EnergyChannel{
		"1": {Power: f64(42)}, "2": {Power: f64(96)}, "3": {Power: f64(20)}, "4": {Power: f64(0)},
		"": {Today: f64(1.62), Yesterday: f64(2.04), Total: f64(412)},
	}}
	tl := powerTiles(tele)
	if tl[0].Value != "158 W" || tl[0].Sub != "all channels" || tl[1].Value != "1.62 kWh" || tl[1].Sub != "Yesterday 2.04 · Total 412" {
		t.Fatalf("tiles: %+v", tl)
	}
	box := relayBoxOf(model.Health{Power: map[string]string{"POWER1": "ON", "POWER2": "ON", "POWER3": "ON", "POWER4": "OFF"}}, tele, nil, true)
	if box.Right != "3 of 4 on · metered per channel" || box.Rows[1].Line != "96 W" {
		t.Fatalf("box: %+v", box)
	}
	// one relay on a single meter: the entry "" alone is one meter, not zero channels
	one := relayBoxOf(model.Health{Power: map[string]string{"POWER1": "ON", "POWER2": "OFF"}}, health.Telemetry{Energy: map[string]health.EnergyChannel{"": meter(60, 1, 1, 1)}}, nil, true)
	if one.Right != "1 of 2 on · one meter for all" {
		t.Fatalf("shared meter: %+v", one)
	}
}

// publishingHealth publishes a hub event whenever the page reads a device's health: an event that
// arrives while the page is being built.
type publishingHealth struct {
	fakeHealth
	hub *events.Hub
}

func (p publishingHealth) Get(id model.DeviceID) model.Health {
	p.hub.Publish(events.Event{Topic: events.TopicBackup})
	return p.fakeHealth.Get(id)
}

func (p publishingHealth) All() map[model.DeviceID]model.Health {
	p.hub.Publish(events.Event{Topic: events.TopicBackup})
	return p.fakeHealth.All()
}

// Why (#160): the page's event number must be taken before its data is read. Taken after, an event
// published while the page was being built is counted as already seen, and the stream would not
// ask for a refresh although the page shows data older than that event.
func TestPagesTakeTheEventNumberBeforeReadingTheirData(t *testing.T) {
	hub := events.NewHub(8)
	e := setupWith(t, func(d *Deps) {
		d.Hub = hub
		d.Health = publishingHealth{fakeHealth: d.Health.(fakeHealth), hub: hub}
	})
	for _, path := range []string{"/devices/1", "/"} {
		before := hub.Seq()
		_, body := e.do(t, "GET", path, "operator", nil)
		after := hub.Seq()
		if after == before {
			t.Fatalf("%s: the test health published nothing while the page was built", path)
		}
		m := regexp.MustCompile(`events\?since=(\d+)`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s: no stream address", path)
		}
		if since, _ := strconv.ParseUint(m[1], 10, 64); since != before {
			t.Errorf("%s: since=%d, want %d (the number before the page read anything; now %d)", path, since, before, after)
		}
	}
}

// Why (#308): every telemetry event refreshes the live region, and the Activity box used to be
// swapped with it each time, so its table flickered and lost the reader's place although no
// entry had changed. The page tells the server which Activity it shows; an unchanged list is
// not sent again, a changed one is.
func TestLiveRefreshLeavesAnUnchangedActivityBoxAlone(t *testing.T) {
	hist := &fakeHistory{events: stateChanges(3)}
	e := setupWith(t, func(d *Deps) { d.History = hist })
	_, page := e.do(t, "GET", "/devices/1", "operator", nil)
	m := regexp.MustCompile(`hx-get="/tf/devices/1/live\?act=([0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the live region does not name the Activity it shows:\n%s", shortDump(page))
	}
	_, same := e.do(t, "GET", "/devices/1/live?act="+m[1], "operator", nil)
	if strings.Contains(same, `id="devact"`) {
		t.Error("the unchanged Activity box was sent again")
	}
	if !strings.Contains(same, `id="devlive"`) || !strings.Contains(same, `id="devhd"`) {
		t.Error("the rest of the live answer must still come")
	}
	hist.events = append([]store.HealthEvent{{DeviceID: 1, At: time.Date(2026, 10, 23, 13, 0, 0, 0, time.UTC), From: model.HealthOnline, To: model.HealthOffline, Source: model.SourceHTTP}}, hist.events...)
	_, changed := e.do(t, "GET", "/devices/1/live?act="+m[1], "operator", nil)
	if !strings.Contains(changed, `id="devact"`) {
		t.Error("a new state change must update the Activity box")
	}
	_, unknown := e.do(t, "GET", "/devices/1/live", "operator", nil)
	if !strings.Contains(unknown, `id="devact"`) {
		t.Error("without a signature the box is always sent")
	}
}

// Why (#1071, A2-015): the Activity row of a state change draws two badges and an arrow. A screen reader skips
// an aria-label on a plain span, so it read "Online Offline" with no direction. The words "From" and "to" are
// visually hidden text, the arrow itself is decoration.
func TestActivityRowReadsFromOnlineToOffline(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.History = &fakeHistory{events: stateChanges(1)} })
	_, body := e.do(t, "GET", "/devices/1", "operator", nil)
	want := `<span class="dev-act-st"><span class="sr-only">From </span><span class="bdg t-ok">Online</span> <span aria-hidden="true">→</span> <span class="sr-only">to </span><span class="bdg t-danger">Offline</span></span>`
	if !strings.Contains(regexp.MustCompile(`\s+`).ReplaceAllString(body, " "), want) {
		t.Errorf("the state change must read as words:\n%s", sliceBetween(body, `<ul class="dev-act">`, `</ul>`))
	}
	if strings.Contains(body, `aria-label="to"`) {
		t.Error(`aria-label="to" on a span is ignored by screen readers`)
	}
}

// Why (#1094, A2-017): the badge sat inside the text span, straight after the link, so it moved with the text and
// touched it. Each row has its own element for the state, after the text, which the page lays out in a column of its
// own: the badges of every row end at one x. The text span holds the words only.
func TestActivityRowKeepsTheBadgeInItsOwnElementAfterTheText(t *testing.T) {
	jobs := []model.Job{{ID: 1, BatchID: 141, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.0.0", UpdatedAt: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)}}
	e := setupWith(t, func(d *Deps) {
		d.History = fakeHistory{stateChanges(1)}
		d.Jobs, d.OTA = &fakeJobs{jobs: jobs}, &fakeOTA{}
	})
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	list := sliceBetween(body, `<ul class="dev-act">`, `</ul>`)
	rows := regexp.MustCompile(`(?s)<li>.*?</li>`).FindAllString(list, -1)
	if len(rows) != 2 {
		t.Fatalf("%d rows, want a transaction and a state change:\n%s", len(rows), list)
	}
	for _, row := range rows {
		what := sliceBetween(row, `<span class="dev-act-what">`, `<span class="dev-act-st">`)
		if what == "" || strings.Contains(what, `class="bdg`) {
			t.Errorf("the text span is missing or holds a badge, or the badge is not after it:\n%s", row)
		}
		if st := sliceBetween(row, `<span class="dev-act-st">`, `</li>`); !strings.Contains(st, `class="bdg t-`) {
			t.Errorf("no badge in the state element:\n%s", row)
		}
	}
	if !strings.Contains(rows[0], `>Job TX-0141</a>`) {
		t.Errorf("the transaction link is not in the text span:\n%s", rows[0])
	}
}

var httpFresh = transport.HTTPState{State: transport.HTTPOK}

// Why (#416): the tile said "Reachable" for days after ONE successful health poll since start,
// while the Connection card (same facts) correctly said "Not checked
// lately". Tile and card must read the same HTTP state, and an old contact shows its age.
func TestReachTileAndConnectionCardAgreeOnHTTP(t *testing.T) {
	ours := model.Device{MQTT: model.MQTTOurs}
	stale := now0.Add(-3*24*time.Hour - 4*time.Hour)
	tests := []struct {
		name     string
		seen     time.Time
		http     transport.HTTPState
		cardWord string
		tileSub  string
	}{
		{"fresh", now0.Add(-time.Minute), httpFresh, "Reachable", "Connected · Reachable"},
		{"stale", stale, transport.HTTPState{}, "Not checked lately", "Connected · HTTP not checked lately, last answered 3d 4h ago"},
		{"never polled", time.Time{}, transport.HTTPState{}, "Not checked lately", "Connected · HTTP not checked yet"},
		{"failing", stale, transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailUnreachable, Since: now0.Add(-time.Hour)}, "Not reachable", "Connected · HTTP not reachable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hl := onlineHealth(nil)
			hl.SeenHTTP = tc.seen
			card := httpRow(transport.Facts{HTTP: tc.http, Now: now0})
			tile := reachTile(ours, hl, tc.http, now0, false)
			if card.Value != tc.cardWord {
				t.Fatalf("card %q, want %q", card.Value, tc.cardWord)
			}
			if tile.Sub != tc.tileSub {
				t.Fatalf("tile sub %q, want %q", tile.Sub, tc.tileSub)
			}
			if (tc.http.State == transport.HTTPOK) != (tile.Value == "MQTT · HTTP") {
				t.Fatalf("tile %q disagrees with card %q", tile.Value, card.Value)
			}
		})
	}
}

// Why (#421): two short cards used to sit full width at 40 % use. Stability, Connection and the
// reach paths stack on the left, Identity and Activity on the right, so nothing stretches; the
// rank classes keep the phone reading order Stability, Identity, Connection, paths, Activity.
func TestOverviewCardsSitInTwoStacksWithThePhoneOrder(t *testing.T) {
	f := mqttFacts(time.Now(), model.MQTTPasswordOwn)
	e := setupWith(t, func(d *Deps) {
		d.Transport = fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}
		d.Stability = fakeStab{}
	})
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	i := strings.Index(body, `<div class="cstacks cstacks-2">`)
	if i < 0 {
		t.Fatal("no two-column stack container")
	}
	stacks := strings.Split(body[i:], `<div class="cstack">`)
	if len(stacks) != 3 {
		t.Fatalf("want 2 stacks, got %d", len(stacks)-1)
	}
	for n, want := range [][]string{{`id="stability"`, `id="devconn"`, `id="devpaths"`}, {`id="identity"`, `id="devact"`}} {
		last := -1
		for _, id := range want {
			at := strings.Index(stacks[n+1], id)
			if at < 0 || at < last {
				t.Errorf("stack %d: %s missing or out of order", n+1, id)
			}
			last = at
		}
	}
	for id, rank := range map[string]string{"stability": "r1", "identity": "r2", "devconn": "r3", "devpaths": "r4", "devact": "r5"} {
		at := strings.Index(body, `id="`+id+`"`)
		if at < 0 || !strings.Contains(body[at:at+200], " "+rank+`"`) {
			t.Errorf("%s lacks phone rank %s", id, rank)
		}
	}
}

// Why (#435, checked for #420): a tile that says "No live link", or that MQTT works but HTTP does
// not, must read as a warning, never green. The tone decides the value's colour class; the layout
// fix (smaller value, no nowrap) must not touch it.
func TestReachTileWarnsWhenThereIsNoLiveLinkOrHTTPFails(t *testing.T) {
	stale := now0.Add(-3*24*time.Hour - 4*time.Hour)
	failing := transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailUnreachable, Since: now0.Add(-time.Hour)}
	for _, tc := range []struct {
		name  string
		d     model.Device
		hl    model.Health
		http  transport.HTTPState
		value string
	}{
		{"no MQTT configured, HTTP stale", model.Device{}, model.Health{State: model.HealthOnline, LastSeen: stale, SeenHTTP: stale}, transport.HTTPState{}, "No live link"},
		{"on our broker but silent, HTTP failing", model.Device{MQTT: model.MQTTOurs}, model.Health{State: model.HealthOnline, LastSeen: stale, SeenHTTP: stale}, failing, "No live link"},
		{"MQTT connected, HTTP failing", model.Device{MQTT: model.MQTTOurs}, onlineHealth(nil), failing, "MQTT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tl := reachTile(tc.d, tc.hl, tc.http, now0, false)
			if tl.Value != tc.value || toneClass(tl.Tone) != "t-warn" {
				t.Fatalf("value %q class %q, want %q with t-warn", tl.Value, toneClass(tl.Tone), tc.value)
			}
		})
	}
}

var apiRefused = transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailAPIRefused, Since: now0.Add(-time.Hour)}

// Why (#447): a device with MQTT and its HTTP API switched off still serves its web page. The
// tile said "Offline / HTTP no answer", which sent people looking for a dead device. It must
// say what is the matter (the API is off) and keep working with what works (MQTT, when live).
func TestReachTileSaysTheHTTPAPIIsOffInsteadOfOffline(t *testing.T) {
	ours := model.Device{MQTT: model.MQTTOurs}
	went := now0.Add(-time.Hour) // the last will said offline then
	// A probe after the device went offline by its last will: the API refused, or HTTP answered.
	refusedSince := model.Health{State: model.HealthOffline, Since: went, LastSeen: now0, LWT: "Offline", HTTPRefusedAt: now0}
	answeredSince := model.Health{State: model.HealthOffline, Since: went, LastSeen: now0, LWT: "Offline", SeenHTTP: now0}
	// The same findings from before the will: the plug was pulled after the page's probe. They say nothing now.
	refusedBefore := model.Health{State: model.HealthOffline, Since: went, LastSeen: went.Add(-time.Minute), LWT: "Offline", HTTPRefusedAt: went.Add(-time.Minute)}
	answeredBefore := model.Health{State: model.HealthOffline, Since: went, LastSeen: went.Add(-time.Minute), LWT: "Offline", SeenHTTP: went.Add(-time.Minute)}
	tests := []struct {
		name       string
		d          model.Device
		hl         model.Health
		http       transport.HTTPState
		value, sub string
		tone       ui.Tone
	}{
		{"MQTT off and API off", ours, refusedSince, apiRefused, "HTTP API off", "The web page answers · MQTT LWT offline", ui.ToneWarn},
		{"HTTP only device", model.Device{}, model.Health{State: model.HealthOnline, LastSeen: now0, HTTPRefusedAt: now0}, apiRefused, "HTTP API off", "The web page answers · MQTT not configured", ui.ToneWarn},
		{"MQTT live keeps working", ours, onlineHealth(nil), apiRefused, "MQTT", "Connected · HTTP API off (SetOption128 0)", ui.ToneWarn},
		{"HTTP answers although the last will says offline", ours, answeredSince, httpFresh, "HTTP", "Reachable · MQTT not connected", ui.ToneWarn},
		{"pulled plug that answered before", ours, answeredBefore, httpFresh, "Offline", "MQTT LWT offline · HTTP no answer", ui.ToneNeutral},
		// The router still remembers the refusal (10 minutes), the plug was pulled after it.
		{"pulled plug whose API was off before", ours, refusedBefore, apiRefused, "Offline", "MQTT LWT offline · HTTP no answer", ui.ToneNeutral},
		// The answer after the will is no longer fresh: the banner still says it answered, so the tile must not say "no answer".
		{"answered after the will, not lately", ours, model.Health{State: model.HealthOffline, Since: went, LastSeen: went.Add(time.Minute), LWT: "Offline", SeenHTTP: went.Add(time.Minute)}, transport.HTTPState{}, "Offline", "MQTT LWT offline · HTTP not checked lately, last answered 59m ago", ui.ToneNeutral},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := reachTile(tc.d, tc.hl, tc.http, now0, false)
			if got.Value != tc.value || got.Sub != tc.sub || got.Tone != tc.tone {
				t.Fatalf("got %q / %q / %q, want %q / %q / %q", got.Value, got.Sub, got.Tone, tc.value, tc.sub, tc.tone)
			}
		})
	}
}

// Why (#447): the router's memory of a refused API lasts 10 minutes, the health tracker's finding
// until HTTP answers again. The page shows the longer one, in the tile, the card and the list alike.
func TestShownHTTPStateKeepsTheRefusalTheTrackerRemembers(t *testing.T) {
	refused := model.Health{HTTPRefusedSince: now0.Add(-3 * time.Hour), HTTPRefusedAt: now0.Add(-time.Hour), SeenHTTP: now0.Add(-4 * time.Hour)}
	got := shownHTTP(transport.HTTPState{}, refused)
	// "Since" is the first refusal of the run, not the latest one (#645).
	if got.State != transport.HTTPFailing || got.Kind != transport.HTTPFailAPIRefused || !got.Since.Equal(refused.HTTPRefusedSince) {
		t.Fatalf("shown = %+v", got)
	}
	// The router's "ok" comes from an answer older than the refusal: the later finding is what the page shows.
	if got := shownHTTP(httpFresh, refused); got.Kind != transport.HTTPFailAPIRefused {
		t.Fatalf("an older HTTP answer hid the refusal: %+v", got)
	}
	answered := model.Health{HTTPRefusedAt: now0.Add(-time.Hour), SeenHTTP: now0.Add(-time.Minute)}
	if got := shownHTTP(transport.HTTPState{}, answered); got.State == transport.HTTPFailing {
		t.Fatalf("HTTP answered after the refusal, still shown as %+v", got)
	}
	if got := shownHTTP(httpFresh, answered); got.State != transport.HTTPOK {
		t.Fatalf("a fresh HTTP answer lost to an old refusal: %+v", got)
	}
	// The card says the same as the tile.
	if r := httpRow(transport.Facts{HTTP: apiRefused, Now: now0}); r.Value != "API off" {
		t.Fatalf("card value %q", r.Value)
	}
	// A device that went offline after the refusal (a timeout does not clear it): the card and the list must
	// not keep saying "refused" for a dead device, as the tile does not.
	diedAfter := model.Health{State: model.HealthOffline, Since: now0.Add(-time.Minute), HTTPRefusedAt: now0.Add(-time.Hour)}
	if got := shownHTTP(transport.HTTPState{}, diedAfter); got.State == transport.HTTPFailing {
		t.Fatalf("a refusal from before the device went offline is still shown: %+v", got)
	}
	if r := httpRow(transport.Facts{HTTP: shownHTTP(transport.HTTPState{}, diedAfter), Now: now0}); r.Value == "Refused" {
		t.Fatalf("card says %q for a device that died after the refusal", r.Value)
	}
	if c := channelsOf(now0, time.Hour, diedAfter)[1]; c.Tone == "bad" || strings.Contains(c.Tip, "SetOption128") {
		t.Fatalf("list HTTP channel for a device that died after the refusal: %+v", c)
	}
	// Still offline by its will, but refused after it: that stands (#447's case).
	refusedSince := model.Health{State: model.HealthOffline, Since: now0.Add(-time.Hour), HTTPRefusedAt: now0.Add(-time.Minute)}
	if got := shownHTTP(transport.HTTPState{}, refusedSince); got.Kind != transport.HTTPFailAPIRefused {
		t.Fatalf("a refusal after the will is not shown: %+v", got)
	}
	chs := channelsOf(now0, time.Hour, model.Health{SeenMQTT: now0, HTTPRefusedAt: now0})
	if chs[1].Tone != "bad" || !strings.Contains(chs[1].Tip, "SetOption128") {
		t.Fatalf("list HTTP channel: %+v", chs[1])
	}
}

// Why (#456): the device page asks for one HTTP probe when it is opened, because a device that
// is fine on MQTT is no longer polled over HTTP; the live refreshes that follow a probe must
// not ask again.
func TestOpeningTheDevicePageAsksForOneHTTPProbe(t *testing.T) {
	var asked []model.DeviceID
	e := setupWith(t, func(d *Deps) { d.ProbeHTTP = func(id model.DeviceID) { asked = append(asked, id) } })
	e.do(t, "GET", "/devices/1", "admin", nil)
	if len(asked) != 1 || asked[0] != 1 {
		t.Fatalf("probe asked for %v", asked)
	}
	e.do(t, "GET", "/devices", "admin", nil)
	if len(asked) != 1 {
		t.Fatalf("the list asked for probes: %v", asked)
	}
}

// Why (#447, the reported case): MQTT off leaves the last will "Offline", so the device stays offline, but the
// page's probe finds its web page answering with the HTTP API off. The header must say so: "until the device is
// back" alone, under a tile that says "The web page answers", sends people looking for a dead device. The live
// answer carries the same banner (a probe republishes without a state change).
// Why (#456): opening the page makes an HTTP answer fresh for 15 minutes (the probe). A plug pulled after it
// must not read "Connection: HTTP reachable" in the card under a tile that says "Offline · HTTP no answer":
// the card says what the tile says.
func TestPulledPlugCardSaysWhatTheTileSays(t *testing.T) {
	went := time.Now().Add(-time.Minute)
	f := mqttFacts(time.Now(), model.MQTTPasswordOwn)
	f.HTTP = httpFresh // the router: the probe's answer from before the plug was pulled
	f.MQTT.LWTOnline = false
	e := setupWith(t, func(d *Deps) {
		d.Transport = fakeFacts{f: map[model.DeviceID]transport.Facts{1: f}}
		d.Health.(fakeHealth)[1] = model.Health{DeviceID: 1, State: model.HealthOffline, Since: went, LWT: "Offline",
			LastSeen: went.Add(-time.Minute), SeenHTTP: went.Add(-5 * time.Minute)}
	})
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(body, "HTTP no answer") {
		t.Fatal("the tile does not say HTTP no answer")
	}
	if strings.Contains(body, "HTTP reachable") || strings.Contains(body, "last HTTP call to the device succeeded") {
		t.Error("the card says HTTP is reachable for a pulled plug")
	}
	// An answer after the will (#619's case) is still shown as one.
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOffline, Since: went, LWT: "Offline", LastSeen: went.Add(-time.Minute), SeenHTTP: time.Now()}
	if _, body := e.do(t, "GET", "/devices/1", "admin", nil); !strings.Contains(body, "HTTP reachable") {
		t.Error("an HTTP answer after the device went offline is not shown in the card")
	}
}

func TestOfflineBannerSaysWhatTheProbeFound(t *testing.T) {
	went := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name string
		hl   model.Health
		want string
	}{
		{"API off", model.Health{DeviceID: 1, State: model.HealthOffline, Since: went, LWT: "Offline", LastSeen: time.Now(), HTTPRefusedAt: time.Now()}, "HTTP API off (SetOption128 0)"},
		{"HTTP answered", model.Health{DeviceID: 1, State: model.HealthOffline, Since: went, LWT: "Offline", LastSeen: time.Now(), SeenHTTP: time.Now()}, "answered over HTTP since"},
		{"before the will", model.Health{DeviceID: 1, State: model.HealthOffline, Since: went, LWT: "Offline", LastSeen: went.Add(-time.Minute), HTTPRefusedAt: went.Add(-time.Minute)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupWith(t, func(d *Deps) { d.Health.(fakeHealth)[1] = tc.hl })
			for _, path := range []string{"/devices/1", "/devices/1/live"} {
				_, body := e.do(t, "GET", path, "operator", nil)
				if !strings.Contains(body, `id="devhd-off"`) {
					t.Fatalf("%s: no offline banner", path)
				}
				for _, note := range []string{"HTTP API off (SetOption128 0)", "answered over HTTP since"} {
					if got := strings.Contains(body, note); got != (note == tc.want) {
						t.Errorf("%s: banner has %q = %v, want %v", path, note, got, note == tc.want)
					}
				}
			}
		})
	}
}

// Why (#605): the card's HTTP row explains the order while HTTP has not been checked lately. Since changes go over
// MQTT first too, it must not tell the person that changes try HTTP first, and it names what changes need more.
func TestHTTPRowSaysChangesGoOverMQTTFirst(t *testing.T) {
	sub := httpRow(transport.Facts{HTTP: transport.HTTPState{}, Now: now0}).Sub
	if strings.Contains(sub, "changes try HTTP first") || !strings.Contains(sub, "Reads and changes go over MQTT first") || !strings.Contains(sub, "group topic read") {
		t.Fatalf("sub = %q", sub)
	}
}

// Why (#1004): the TasmoFleet ID was only in the address bar, so a person reading the log (where
// every line names a device by this number) could not tell which device a line was about.
// The Identity card shows it as its own row with the app's copy button, on the page and in the
// card that "Refresh identity" swaps in. The ID 45 is also in the page URL and the probe URL,
// so the checks look at the row itself, not at the number anywhere.
func TestTheIdentityCardShowsTheTasmoFleetID(t *testing.T) {
	e := setup(t)
	e.inv.devs[45] = model.Device{ID: 45, Name: "garage", Address: "10.0.0.45",
		Identity: model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Variant: "tasmota"}}
	idRow := regexp.MustCompile(`<dt>TasmoFleet ID</dt>\s*<dd class="mono[^"]*" data-visual-mask>\s*45\s*<button type="button" class="btn btn-sm" data-copy-text="45" aria-label="Copy the TasmoFleet ID" hidden>Copy</button>`)
	_, page := e.do(t, "GET", "/devices/45", "admin", nil)
	i := strings.Index(page, `id="dc-ident"`)
	if i < 0 {
		t.Fatalf("no identity card:\n%s", page)
	}
	if card := page[i : i+strings.Index(page[i:], `</section>`)]; !idRow.MatchString(card) {
		t.Errorf("the identity card lacks the TasmoFleet ID row:\n%s", card)
	}
	_, swapped := e.do(t, "POST", "/devices/45/probe", "admin", url.Values{"csrf": {"tok"}}, "HX-Request", "true")
	if !idRow.MatchString(swapped) {
		t.Errorf("the card Refresh identity swaps in lacks the TasmoFleet ID row:\n%s", swapped)
	}
}

// Why (#1305): the tiles are a compact row and colour is for a value that needs attention. A healthy device used to
// paint three of its tiles green (Wi-Fi bar, Reachability, Policy), so a green tile read like a warning-level one and
// the eye had nowhere to go when something was really wrong. Healthy values carry no tone and the bar only a neutral
// grey; a weak signal, a missing channel and a deviating rule keep their warn or danger colour.
func TestHealthyTilesCarryNoColourAndTroubleKeepsIt(t *testing.T) {
	ours := model.Device{MQTT: model.MQTTOurs}
	good := overviewIn{Dev: ours, Health: onlineHealth(nil), HTTP: httpFresh, Now: now0,
		Tele:   health.Telemetry{SignalDBm: -48, HasSignal: true},
		Policy: &policyCard{Rules: 3}}
	for _, tl := range tilesOf(good) {
		if tl.Tone == ui.ToneOK || tl.BarTone == ui.ToneOK || tl.Tone == ui.ToneWarn || tl.Tone == ui.ToneDanger || tl.BarTone == ui.ToneWarn || tl.BarTone == ui.ToneDanger {
			t.Errorf("healthy tile %q carries colour: tone %q bar %q", tl.Key, tl.Tone, tl.BarTone)
		}
	}
	weak := good
	weak.Tele = health.Telemetry{SignalDBm: -80, HasSignal: true}
	weak.Policy = &policyCard{Rules: 3, Deviations: []deviation{{Rule: "Telemetry", Have: "TelePeriod 60", Want: "300"}}}
	weak.HTTP = transport.HTTPState{}
	want := map[string]ui.Tone{"wifi": ui.ToneDanger, "policy": ui.ToneWarn}
	got := map[string]ui.Tone{}
	for _, tl := range tilesOf(weak) {
		if tl.Key == "wifi" {
			got[tl.Key] = tl.BarTone
		} else {
			got[tl.Key] = tl.Tone
		}
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: tone %q, want %q (trouble keeps its colour)", k, got[k], w)
		}
	}
}
