package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// fakeStability keeps what the tracker stores.
type fakeStability struct {
	mu      sync.Mutex
	boots   []model.DeviceBoot
	samples []model.WifiSample
}

func (f *fakeStability) AppendBoot(_ context.Context, b model.DeviceBoot) error {
	f.mu.Lock()
	f.boots = append(f.boots, b)
	f.mu.Unlock()
	return nil
}
func (f *fakeStability) ListBoots(_ context.Context, id model.DeviceID, limit int) ([]model.DeviceBoot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.DeviceBoot
	for i := len(f.boots) - 1; i >= 0; i-- {
		if f.boots[i].DeviceID == id && (limit <= 0 || len(out) < limit) {
			out = append(out, f.boots[i])
		}
	}
	return out, nil
}
func (f *fakeStability) BootsSince(context.Context, time.Time) (map[model.DeviceID][]model.DeviceBoot, error) {
	return nil, nil
}
func (f *fakeStability) AppendWifiSample(_ context.Context, s model.WifiSample) error {
	f.mu.Lock()
	f.samples = append(f.samples, s)
	f.mu.Unlock()
	return nil
}
func (f *fakeStability) WifiSamplesSince(context.Context, time.Time) (map[model.DeviceID][]model.WifiSample, error) {
	return nil, nil
}
func (f *fakeStability) PruneWifiSamples(context.Context, time.Time) (int64, error) { return 0, nil }
func (f *fakeStability) all() []model.DeviceBoot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.DeviceBoot(nil), f.boots...)
}

var _ store.StabilityStore = (*fakeStability)(nil)

// stabilityDevice answers Status 11 with the given uptime and Status 1 with a restart reason.
type stabilityDevice struct {
	mu        sync.Mutex
	uptime    int
	bootCount int
	reason    string
	signal    int
	links     int
	status1   int // Status 1 requests
}

func (d *stabilityDevice) handler(_, cmnd string) (json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch cmnd {
	case "Status 1":
		d.status1++
		return json.RawMessage(fmt.Sprintf(`{"StatusPRM":{"RestartReason":%q,"BootCount":%d}}`, d.reason, d.bootCount)), nil
	default:
		return json.RawMessage(fmt.Sprintf(`{"StatusSTS":{"UptimeSec":%d,"Wifi":{"RSSI":50,"Signal":%d,"LinkCount":%d,"Downtime":"0T00:03:41"},"POWER":"ON"}}`, d.uptime, d.signal, d.links)), nil
	}
}

func (d *stabilityDevice) set(f func(*stabilityDevice)) {
	d.mu.Lock()
	f(d)
	d.mu.Unlock()
}

const stabilityMAC = "aa:bb:cc:00:00:01"

func stabilityHarness(t *testing.T, withBus bool, dev model.Device) (*harness, *stabilityDevice, *fakeStability) {
	t.Helper()
	if dev.MAC == "" {
		dev.MAC = stabilityMAC // a device known by its MAC: the restart check's reply can be checked against it (#1671)
	}
	h := newHarness(t, withBus, Options{}, dev)
	fs := &fakeStability{}
	h.svc.d.Stability = fs
	h.svc.d.VerifyRead = func(context.Context, model.Device, *transport.Trace) error { return nil } // the device vouches
	sd := &stabilityDevice{uptime: 7200, bootCount: 41, reason: "Software/System restart", signal: -60, links: 1}
	h.cl.set(sd.handler)
	return h, sd, fs
}

// Why: an HTTP-only device has no INFO3. A restart shows only as an uptime that fell between two
// polls, and then the reason must be read once with Status 1 (never Status 0) and stored with how
// long the device had been up before.
func TestHTTPOnlyRestartIsDetectedFromAnUptimeDrop(t *testing.T) {
	h, sd, fs := stabilityHarness(t, false, httpDev(1))
	h.svc.reload(h.ctx, h.clk.Now())
	h.step() // first reading: baseline
	h.step() // runs the baseline Status 1
	if got := fs.all(); len(got) != 1 || got[0].BootCount != 41 {
		t.Fatalf("baseline: %+v, want the current boot recorded once", got)
	}
	sd.set(func(d *stabilityDevice) { d.uptime, d.bootCount, d.reason = 20, 42, "Exception" })
	h.advance(6 * time.Minute)
	h.step() // poll sees the drop
	h.step() // Status 1
	got := fs.all()
	if len(got) != 2 {
		t.Fatalf("restarts stored: %+v, want baseline + the new one", got)
	}
	b := got[1]
	if b.Reason != "Exception" || b.BootCount != 42 || b.UptimeBefore != 7200*time.Second {
		t.Fatalf("restart = %+v, want Exception, BootCount 42, 2 h before", b)
	}
	if want := h.clk.Now().Add(-20 * time.Second); !b.At.Equal(want) {
		t.Fatalf("restart time %v, want now - uptime = %v", b.At, want)
	}
}

// Why: a poll and an MQTT STATE of the same moment can arrive a few seconds out of order; that must
// not look like a restart, or every device would log a phantom restart per poll.
func TestSmallUptimeJitterIsNoRestart(t *testing.T) {
	h, sd, fs := stabilityHarness(t, false, httpDev(1))
	h.svc.reload(h.ctx, h.clk.Now())
	h.step()
	h.step()
	n := sd.status1
	sd.set(func(d *stabilityDevice) { d.uptime = 7195 })
	h.advance(6 * time.Minute)
	h.step()
	h.step()
	if sd.status1 != n || len(fs.all()) != 1 {
		t.Fatalf("Status 1 sent %d times (was %d), %d restarts stored: a 5 s step back is not a restart", sd.status1, n, len(fs.all()))
	}
}

// Why: once the baseline is stored, a TasmoFleet restart must not read Status 1 of the whole fleet
// again or store a second row for a boot it already knows.
func TestBaselineIsNotRepeatedAfterATasmoFleetRestart(t *testing.T) {
	h, sd, fs := stabilityHarness(t, false, httpDev(1))
	_ = fs.AppendBoot(h.ctx, model.DeviceBoot{DeviceID: 1, At: h.clk.Now().Add(-time.Hour), BootCount: 41})
	h.svc.reload(h.ctx, h.clk.Now())
	h.step()
	h.step()
	if sd.status1 != 0 || len(fs.all()) != 1 {
		t.Fatalf("Status 1 sent %d times, %d rows: a stored restart makes the baseline unnecessary", sd.status1, len(fs.all()))
	}
}

// Why: with MQTT the device announces its restart itself, with the reason: INFO3 must be stored with
// the BootCount and the uptime the device had before, without any command to the device.
func TestInfo3IsStoredAsARestart(t *testing.T) {
	h, sd, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":900,"Wifi":{"Signal":-60}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Hardware Watchdog","BootCount":7}}`, false)
	// the worker goroutine is not running in the harness: run the queued write
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	got := fs.all()
	if len(got) != 1 || got[0].Reason != "Hardware Watchdog" || got[0].BootCount != 7 || got[0].UptimeBefore != 900*time.Second {
		t.Fatalf("restarts = %+v", got)
	}
	// The uptime that follows is a new run, not a "drop" that needs a Status 1.
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":3,"Wifi":{"Signal":-60}}`, false)
	h.step()
	if sd.status1 != 0 {
		t.Fatalf("Status 1 sent %d times after INFO3", sd.status1)
	}
}

// Why (#1692): on a topic the router holds as taken by another device (#852) the INFO3 can come from that other
// device. Its BootCount would be a step of the capacity rule and its reason could make a crash look deliberate (#1308),
// so the restart counts once, as an unvouched Status 1 does (#1671), with BootCount 0 and no reason. The reason is a
// deliberate-looking one after a healthy run (900 s), the case where a foreign text would clear the restart.
func TestAForeignInfo3OnATakenTopicCountsOnceWithoutBootCountOrReason(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.svc.d.TopicTaken = func(id model.DeviceID, topic string) bool { return id == 1 && topic == "plug" }
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":900,"Wifi":{"Signal":-60}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Software/System restart","BootCount":7}}`, false)
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	got := fs.all()
	if len(got) != 1 || got[0].BootCount != 0 || got[0].Reason != "" {
		t.Fatalf("restarts = %+v, want one row with BootCount 0 and no reason", got)
	}
}

// Why (#1692): the mark belongs to one topic. A mark kept for another topic of the device (the stored topic was
// changed since) says nothing about this one, so the check must compare the topic and not only the device.
func TestAnInfo3OnATopicHeldForAnotherTopicKeepsItsData(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.svc.d.TopicTaken = func(id model.DeviceID, topic string) bool { return id == 1 && topic == "old-plug" }
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":900,"Wifi":{"Signal":-60}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	got := fs.all()
	if len(got) != 1 || got[0].BootCount != 7 || got[0].Reason != "Exception" {
		t.Fatalf("restarts = %+v, want BootCount 7 and the reason kept", got)
	}
}

// Why: a retained INFO3 is the last boot message the broker kept, not a restart now; counting it at
// every TasmoFleet start would add one restart per device per start. But every live one is a restart:
// Tasmota raises BootCount only after 10 s of uptime, so a fast boot loop repeats the BootCount, and
// dropping repeats would hide exactly the worst loops.
func TestRetainedInfo3IsIgnoredAndEveryLiveOneIsARestart(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, true)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	if got := fs.all(); len(got) != 2 {
		t.Fatalf("%d restarts stored, want 2 (retained ignored, the two live ones with the same BootCount both count)", len(got))
	}
}

// Why: after a crash Tasmota sends RestartReason as the crash dump, an object (support_crash_recorder.ino).
// A parser that expects a string drops the whole message, and the crash is exactly the restart to see.
func TestInfo3AfterACrashCarriesAnObjectAsReason(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":{"Exception":28,"Reason":"Exception","EPC":["4010f4f3","00000000","00000000"],"EXCVADDR":"00000000","DEPC":"00000000"},"BootCount":12}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":{"Exception":0,"Reason":"Software Watchdog","EPC":["00000000"]},"BootCount":13}}`, false)
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	got := fs.all()
	if len(got) != 2 || got[0].Reason != "Exception" || got[0].BootCount != 12 || got[1].Reason != "Software Watchdog" {
		t.Fatalf("restarts %+v, want the Reason of each crash dump", got)
	}
}

// Why: an update restarts the device through the minimal image and a retry restarts it again; those
// restarts must be stored as expected so they do not make a boot loop. Whether TasmoFleet works on
// the device is the app's knowledge, so the tracker asks.
func TestRestartsDuringATasmoFleetOperationAreStoredAsExpected(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	working := true
	h.svc.d.Expected = func(model.DeviceID, time.Time) bool { return working }
	h.listen()
	drain := func() {
		for len(h.svc.work) > 0 {
			(<-h.svc.work)()
		}
	}
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Software/System restart","BootCount":7}}`, false)
	drain()
	working = false
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":8}}`, false)
	drain()
	got := fs.all()
	if len(got) != 2 || !got[0].Expected || got[1].Expected {
		t.Fatalf("restarts %+v, want the first expected and the second not", got)
	}
}

// Why: a restart seen twice (the device's INFO3 and the uptime drop of the next reading) is one
// restart; but two restarts a minute apart with the same BootCount are two.
func TestInfo3AndTheUptimeDropOfTheSameRestartAreOne(t *testing.T) {
	h, sd, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4000,"Wifi":{"Signal":-60}}`, false)
	// the STATE of the new run arrives before the INFO3 of the same boot
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":5,"Wifi":{"Signal":-60}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	h.step()
	h.step()
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	if got := fs.all(); len(got) != 1 || got[0].Reason != "Exception" {
		t.Fatalf("restarts %+v, want the one from INFO3", got)
	}
	_ = sd
}

// Why: a failing Status 1 (minimal firmware, a device that is not reachable over HTTP) must not be
// retried for ever; each device would be asked every five minutes.
func TestFailedRestartReadsAreGivenUp(t *testing.T) {
	h, sd, _ := stabilityHarness(t, false, httpDev(1))
	calls := 0
	h.cl.set(func(a, c string) (json.RawMessage, error) {
		if c == "Status 1" {
			calls++
			return nil, errDown
		}
		return sd.handler(a, c)
	})
	h.svc.reload(h.ctx, h.clk.Now())
	for i := 0; i < 12; i++ {
		h.step()
		h.advance(6 * time.Minute)
	}
	if calls != bootCheckTries {
		t.Fatalf("Status 1 attempted %d times, want %d", calls, bootCheckTries)
	}
}

// Why: the Wi-Fi history is hourly; polling every five minutes must still give one sample per hour
// and none for a device that is offline.
func TestWifiIsSampledOncePerHour(t *testing.T) {
	h, _, fs := stabilityHarness(t, false, httpDev(1))
	h.clk.now = time.Date(2026, 10, 18, 12, 10, 0, 0, time.UTC)
	h.svc.reload(h.ctx, h.clk.Now())
	for i := 0; i < 13; i++ { // 65 minutes in 5 minute steps
		h.step()
		h.advance(5 * time.Minute)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.samples) != 2 || fs.samples[0].DBm != -60 || !fs.samples[0].At.Equal(time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("samples %+v, want two on the hours 12:00 and 13:00", fs.samples)
	}
}

// Why: LinkCount and Downtime are what tells a weak link from a good one; they must reach Health.
func TestLinkCountAndDowntimeReachHealth(t *testing.T) {
	h, sd, _ := stabilityHarness(t, false, httpDev(1))
	sd.set(func(d *stabilityDevice) { d.links = 15 })
	h.svc.reload(h.ctx, h.clk.Now())
	h.step()
	g := h.svc.Get(1)
	if g.LinkCount != 15 || g.SignalDBm != -60 || g.WifiDowntime != 3*time.Minute+41*time.Second {
		t.Fatalf("health: links %d signal %d downtime %v", g.LinkCount, g.SignalDBm, g.WifiDowntime)
	}
}

func TestParseDowntime(t *testing.T) {
	for in, want := range map[string]time.Duration{"0T00:03:41": 221 * time.Second, "2T01:00:00": 49 * time.Hour} {
		if got, ok := parseDowntime(in); !ok || got != want {
			t.Errorf("%q -> %v %v, want %v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "00:03:41", "xT00:00:00", "0T00:00", "0T0a:00:00"} {
		if _, ok := parseDowntime(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// Why: Wifi.Downtime comes from the device's own payload; a day count or clock field big enough to overflow
// time.Duration must be refused like any other malformed value, not stored as a wrapped (even negative) duration (#1365).
func TestParseDowntimeOverflow(t *testing.T) {
	for _, in := range []string{"9999999999T00:00:00", "0T9999999999999:00:00", "0T00:9999999999999:00", "0T00:00:9999999999999", "0T24:00:00", "0T00:60:00", "0T00:00:60", "100001T00:00:00"} {
		if got, ok := parseDowntime(in); ok {
			t.Errorf("%q -> %v ok=true, want rejected", in, got)
		}
	}
	// The bounds are inclusive: the largest accepted value must come back exact, not wrapped or truncated.
	want := 100000*24*time.Hour + 23*time.Hour + 59*time.Minute + 59*time.Second
	if got, ok := parseDowntime("100000T23:59:59"); !ok || got != want {
		t.Errorf("largest accepted value -> %v %v, want %v true", got, ok, want)
	}
}

// Why: two restarts with no reading between them (a boot loop faster than the telemetry period) must
// not both claim the uptime of the run before the first one; the second one's is unknown.
func TestUptimeBeforeIsNotReusedForTheNextRestart(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4000,"Wifi":{"Signal":-60}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":8}}`, false)
	for len(h.svc.work) > 0 {
		(<-h.svc.work)()
	}
	got := fs.all()
	if len(got) != 2 || got[0].UptimeBefore != 4000*time.Second || got[1].UptimeBefore != 0 {
		t.Fatalf("restarts %+v, want 4000 s then unknown", got)
	}
}

// Why (#839): the restart check's Status 1 goes through Reads, the router, which asks a device on TasmoFleet's broker
// over MQTT. A web password the device refuses only stops reads over HTTP: if a refused HTTP poll between two tries of
// the check stopped the check as well, the restart would lose its reason, although MQTT can read it.
func TestARefusedWebPasswordDoesNotStopTheRestartCheckThroughTheRouter(t *testing.T) {
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	failAll(h, tasmota.ErrAuth) // the stored web password is stale: HTTP refuses every request
	var mu sync.Mutex
	tries := 0
	reads := &fakeClient{t: t, handler: func(_, c string) (json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		if tries++; tries < bootCheckTries {
			return nil, tasmota.ErrTimeout // unanswered: the check is tried again later
		}
		return json.RawMessage(`{"StatusPRM":{"RestartReason":"Power On","BootCount":5}}`), nil
	}}
	h.svc.d.Reads = reads
	h.listen()
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":7200,"Wifi":{"Signal":-60}}`, false)
	h.step() // the check's first try
	h.advance(h.svc.StaleAfter() + time.Minute)
	h.step() // its second try; the telemetry is silent now
	h.step() // so an HTTP poll keeps the device fresh, and its password is refused
	h.svc.mu.Lock()
	refused := h.svc.devs[1].authFailed
	h.svc.mu.Unlock()
	if !refused {
		t.Fatal("precondition: the device's web password was not refused")
	}
	h.advance(bootCheckRetry + time.Minute)
	h.step() // the last try is due
	if got := reads.commands(); len(got) != bootCheckTries {
		t.Fatalf("asked through the router: %v, want the restart check's Status 1 %d times", got, bootCheckTries)
	}
	if got := fs.all(); len(got) != 1 || got[0].Reason != "Power On" || got[0].BootCount != 5 {
		t.Fatalf("restarts stored: %+v, want the one read through the router", got)
	}
}

// bootAtOf is the restart instant the tracker publishes for device 1.
func bootAtOf(h *harness) time.Time { return h.svc.Get(1).BootAt }

// wantBootAt fails unless the published restart instant is exactly want (a zero BootAt never matches).
func wantBootAt(t *testing.T, h *harness, want time.Time, when string) {
	t.Helper()
	if got := bootAtOf(h); got.IsZero() || !got.Equal(want) {
		t.Fatalf("%s: BootAt %v, want %v", when, got, want)
	}
}

// Why (#1601): the uptime is whole seconds, so "reading time minus uptime" moves by up to a second with every
// reading. The restart column sorts on it and the text says "restarted N min ago": an instant that creeps lets the
// order and the text flip at minute edges although the device did not restart. It is taken once and kept.
func TestTheRestartInstantStaysPutUnderOneSecondJitter(t *testing.T) {
	h, _, _ := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	t0 := h.clk.Now()
	want := t0.Add(-900 * time.Second)
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":900}`, false)
	wantBootAt(t, h, want, "first reading")
	// every reading is 300 s later; the device's whole-second counter lags by up to a second
	for i, up := range []int{1199, 1500, 1799, 2100} {
		h.advance(300 * time.Second)
		h.bus.emit(mqttbus.KindState, "plug", "STATE", fmt.Sprintf(`{"UptimeSec":%d}`, up), false)
		wantBootAt(t, h, want, fmt.Sprintf("reading %d (uptime %d)", i+2, up))
	}
}

// Why (#1601): an HTTP poll and an MQTT STATE of the same moment arrive out of order, a few seconds apart. The
// older, lower reading must not drag the restart instant back and forth.
func TestAnOutOfOrderReadingDoesNotMoveTheRestartInstant(t *testing.T) {
	h, _, _ := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	want := h.clk.Now().Add(-4000 * time.Second)
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4000}`, false)
	h.advance(10 * time.Second)
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4010}`, false)
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4007}`, false) // 3 s older, arrives later
	wantBootAt(t, h, want, "after the late reading")
}

// Why (#1601): sticky must not mean stuck. A restart (the uptime fell by more than the slack) or an estimate that
// moved by more than the window (a restart missed while the device was silent, whose new run is already longer than
// the old one) is a new restart instant. Every boundary is pinned: the slack and the window are strict.
func TestARealRestartMovesTheRestartInstant(t *testing.T) {
	for _, c := range []struct {
		name  string
		sec   int
		moved bool
	}{
		{"a drop of exactly the slack (30 s) is jitter", 3970, false},
		{"a drop of 31 s is a restart", 3969, true},
		{"a drop to a fresh boot", 5, true},
		{"an estimate 44 s earlier is still the same run", 4044, false},
		{"an estimate 46 s earlier (no drop) is a new instant", 4046, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _, _ := stabilityHarness(t, true, mqttDev(1, "plug"))
			h.listen()
			t0 := h.clk.Now()
			h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4000}`, false)
			h.bus.emit(mqttbus.KindState, "plug", "STATE", fmt.Sprintf(`{"UptimeSec":%d}`, c.sec), false)
			want := t0.Add(-4000 * time.Second)
			if c.moved {
				want = t0.Add(-time.Duration(c.sec) * time.Second)
			}
			wantBootAt(t, h, want, c.name)
		})
	}
}

// Why (#1601): the window exists for the missed restart: the device restarted while it was silent and its new run
// is already longer than the gap, so the uptime did not fall, but the estimate lands LATER than the stored instant.
// A one-sided window (earlier only) would keep showing the old boot for ever.
func TestAnEstimateLaterThanTheStoredInstantFollowsTheWindow(t *testing.T) {
	for _, c := range []struct {
		name  string
		sec   int
		moved bool
	}{
		{"a restart missed while silent (estimate 900 s later) is a new instant", 4100, true},
		{"an estimate 44 s later is still the same run", 4956, false},
		{"an estimate 46 s later (no drop) is a new instant", 4954, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _, _ := stabilityHarness(t, true, mqttDev(1, "plug"))
			h.listen()
			t0 := h.clk.Now()
			h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":4000}`, false)
			h.advance(1000 * time.Second)
			h.bus.emit(mqttbus.KindState, "plug", "STATE", fmt.Sprintf(`{"UptimeSec":%d}`, c.sec), false)
			want := t0.Add(-4000 * time.Second)
			if c.moved {
				want = h.clk.Now().Add(-time.Duration(c.sec) * time.Second)
			}
			wantBootAt(t, h, want, c.name)
		})
	}
}

// Why (#1601): the restart instant is a property of the reports, not of how often the device is heard. Messages
// that carry no uptime (a sensor, a power change, the will) move LastSeen only; they must leave it alone, or the
// column creeps by up to one telemetry period and jumps back at the next STATE.
func TestMessagesWithoutAnUptimeDoNotMoveTheRestartInstant(t *testing.T) {
	h, _, _ := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	want := h.clk.Now().Add(-900 * time.Second)
	h.bus.emit(mqttbus.KindState, "plug", "STATE", `{"UptimeSec":900}`, false)
	h.advance(120 * time.Second)
	h.bus.emit(mqttbus.KindPower, "plug", "POWER", "ON", false)
	h.bus.emit(mqttbus.KindResult, "plug", "RESULT", `{"POWER":"OFF"}`, false)
	wantBootAt(t, h, want, "after a power message and a RESULT")
}

// Why (#1601): the stored restart row and the shown restart instant are one fact and must agree. The row used to be
// the time of the Status 1 answer minus the last uptime reading, late by the time since that reading (minutes when
// the Status 1 is retried); it is now the instant of the reading itself.
func TestAStoredRestartIsTheInstantOfTheReading(t *testing.T) {
	h, sd, fs := stabilityHarness(t, false, httpDev(1))
	h.svc.reload(h.ctx, h.clk.Now())
	h.step() // baseline reading
	h.step() // baseline Status 1
	sd.set(func(d *stabilityDevice) { d.uptime, d.bootCount = 20, 42 })
	h.advance(6 * time.Minute)
	seen := h.clk.Now()
	h.step() // the poll sees the drop
	h.advance(2 * time.Minute)
	h.step() // Status 1 is answered two minutes after the reading
	got := fs.all()
	if len(got) != 2 {
		t.Fatalf("restarts stored: %+v, want baseline + the new one", got)
	}
	if want := seen.Add(-20 * time.Second); !got[1].At.Equal(want) {
		t.Fatalf("restart row At %v, want the reading's instant %v", got[1].At, want)
	}
	if !bootAtOf(h).Equal(got[1].At) {
		t.Fatalf("shown restart %v and stored restart %v differ", bootAtOf(h), got[1].At)
	}
}

// Why (#1671): over MQTT the restart check's Status 1 is answered by whoever listens on the topic, over HTTP by whoever
// holds the address, so the reply alone does not show it came from this device. A BootCount from another device made
// a step of 35 between two rows, and a foreign "Software/System restart" could make a crash look deliberate (#1308).
// The check that vouches for the transports the reply came over (VerifyRead) must pass before anything of the reply is
// used; without it, or without a stored MAC to compare, the restart is stored with BootCount 0 and no reason, which
// still counts it once and never adds a step. A check cut off by shutdown stores nothing, like a failed read.
func TestRestartCheckDropsBootCountTheDeviceDidNotVouchFor(t *testing.T) {
	refused := errors.New("another device answers on the topic")
	cases := []struct {
		name       string
		mac        string
		verify     func(cancel context.CancelFunc) error
		rows       int
		bootCount  int
		reason     string
		wantVerify bool
	}{
		{"the device vouched for its reply", stabilityMAC, func(context.CancelFunc) error { return nil }, 1, 41, "Software/System restart", true},
		{"another device answered", stabilityMAC, func(context.CancelFunc) error { return refused }, 1, 0, "", true},
		{"no stored MAC to compare", "", func(context.CancelFunc) error { return nil }, 1, 0, "", false},
		{"shut down during the check", stabilityMAC, func(cancel context.CancelFunc) error { cancel(); return context.Canceled }, 0, 0, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _, fs := stabilityHarness(t, false, httpDev(1))
			h.st.mu.Lock()
			d := h.st.devs[1]
			d.MAC = c.mac
			h.st.devs[1] = d
			h.st.mu.Unlock()
			ctx, cancel := context.WithCancel(h.ctx)
			h.ctx = ctx
			var asked []model.Device
			var traced bool
			h.svc.d.VerifyRead = func(_ context.Context, d model.Device, read *transport.Trace) error {
				asked, traced = append(asked, d), read != nil
				return c.verify(cancel)
			}
			h.svc.reload(h.ctx, h.clk.Now())
			h.step() // first reading: baseline
			h.step() // runs the baseline Status 1
			got := fs.all()
			if len(got) != c.rows {
				t.Fatalf("rows stored: %+v, want %d", got, c.rows)
			}
			if c.rows == 1 && (got[0].BootCount != c.bootCount || got[0].Reason != c.reason) {
				t.Errorf("restart = %+v, want BootCount %d and reason %q", got[0], c.bootCount, c.reason)
			}
			if c.wantVerify != (len(asked) == 1) || c.wantVerify && (!traced || asked[0].MAC != stabilityMAC) {
				t.Errorf("identity check asked for %+v (trace %v), want asked %v with the stored device and the read's trace", asked, traced, c.wantVerify)
			}
		})
	}
}

// Why (#1671): the identity check of the restart check's Status 1 is no poll, and over MQTT it waits a fixed 1.5 s
// window for every reply on the topic. Held inside a poll slot (PollParallel, 4), the baseline checks after a start
// kept the slots through those windows and the first polls of the other devices waited for them: their link and
// signal facts came seconds late (measured in the e2e of the Stability card). The slot must be free while it runs.
func TestRestartCheckFreesItsPollSlotForTheIdentityCheck(t *testing.T) {
	h, _, fs := stabilityHarness(t, false, httpDev(1))
	var asked, slotFree bool
	h.svc.d.VerifyRead = func(context.Context, model.Device, *transport.Trace) error {
		asked = true
		taken := 0
	take:
		for range cap(h.svc.sem) { // a poll takes a slot the same way; all of them must be free with one device
			select {
			case h.svc.sem <- struct{}{}:
				taken++
			default:
				break take
			}
		}
		slotFree = taken == cap(h.svc.sem)
		for range taken {
			<-h.svc.sem
		}
		return nil
	}
	h.svc.reload(h.ctx, h.clk.Now())
	h.step() // first reading: baseline
	h.step() // runs the baseline Status 1
	if !asked {
		t.Fatal("the restart check never asked for the identity check")
	}
	if !slotFree {
		t.Errorf("the restart check held a poll slot through its identity check")
	}
	if got := fs.all(); len(got) != 1 || got[0].BootCount != 41 {
		t.Fatalf("rows stored: %+v, want one with the vouched BootCount 41", got)
	}
}

// Why (#1671): VerifyRead vouches only for the reads recorded in the trace it is given, so the restart check's Status 1
// must run under that trace. Run outside it, the real check refuses the empty trace, every restart is stored with
// BootCount 0 and no reason, unseen restarts are never derived and every deliberate restart (#1308) counts. This uses
// the real router so the trace is filled the way production fills it.
func TestRestartCheckRunsStatus1UnderTheTraceItVerifies(t *testing.T) {
	h, _, fs := stabilityHarness(t, false, httpDev(1))
	h.svc.d.Reads = transport.NewRouter(transport.Options{HTTP: h.cl, Devices: h.st})
	var answered []transport.Path
	h.svc.d.VerifyRead = func(_ context.Context, _ model.Device, read *transport.Trace) error {
		if answered = read.Answered(); len(answered) == 0 {
			return errors.New("the trace holds no read")
		}
		return nil
	}
	h.svc.reload(h.ctx, h.clk.Now())
	h.step() // first reading: baseline
	h.step() // runs the baseline Status 1
	if len(answered) == 0 {
		t.Fatalf("the trace handed to VerifyRead holds no read: the Status 1 ran outside it")
	}
	if got := fs.all(); len(got) != 1 || got[0].BootCount != 41 {
		t.Fatalf("rows stored: %+v, want one with the vouched BootCount 41", got)
	}
}

// Why (#1671): an update restarts a device twice, and TasmoFleet often stores the restart minutes later (the poll after
// it, a retried Status 1, the baseline of a run that began hours ago). Whether TasmoFleet caused it must be judged at
// the restart instant, not when the row is stored: judged later, the 3-minute grace after the update job had run out,
// and the update's own restarts counted towards a boot loop.
func TestRestartIsJudgedExpectedAtItsBootInstantNotWhenStored(t *testing.T) {
	h, sd, fs := stabilityHarness(t, false, httpDev(1))
	var mu sync.Mutex
	var judgedAt []time.Time
	h.svc.d.Expected = func(_ model.DeviceID, at time.Time) bool {
		mu.Lock()
		defer mu.Unlock()
		judgedAt = append(judgedAt, at)
		return false
	}
	h.svc.reload(h.ctx, h.clk.Now())
	h.step() // first reading: baseline of a run that began 2 h ago
	h.step()
	sd.set(func(d *stabilityDevice) { d.uptime, d.bootCount = 20, 42 })
	h.advance(6 * time.Minute)
	h.step() // poll sees the drop
	h.step() // Status 1
	got := fs.all()
	if len(got) != 2 {
		t.Fatalf("restarts stored: %+v, want baseline + the new one", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(judgedAt) != 2 || !judgedAt[0].Equal(got[0].At) || !judgedAt[1].Equal(got[1].At) {
		t.Fatalf("judged at %v, want the restart instants %v and %v (the clock reads %v)", judgedAt, got[0].At, got[1].At, h.clk.Now())
	}
	if h.clk.Now().Sub(got[0].At) < time.Hour {
		t.Fatalf("precondition: the baseline restart %v is not well before the clock %v", got[0].At, h.clk.Now())
	}
}

// Why (#1671): the verdict leaves out a BootCount step the time between two restarts cannot hold, on every page and
// silently. The one place that says so is the log, written once when the row is stored, with both counts, so a person
// can see where a jump came from. A step that fits writes nothing.
func TestAnImplausibleBootCountStepIsLoggedOnceWhenStored(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	h, _, fs := stabilityHarness(t, true, mqttDev(1, "plug"))
	h.listen()
	drain := func() {
		for len(h.svc.work) > 0 {
			(<-h.svc.work)()
		}
	}
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":7}}`, false)
	drain()
	h.advance(10 * time.Minute)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":12}}`, false)
	drain()
	if strings.Contains(buf.String(), "BootCount step") {
		t.Fatalf("a step of 5 in 10 minutes fits and was logged: %s", buf.String())
	}
	h.advance(30 * time.Second)
	h.bus.emit(mqttbus.KindInfo, "plug", "INFO3", `{"Info3":{"RestartReason":"Exception","BootCount":47}}`, false)
	drain()
	if n := len(fs.all()); n != 3 {
		t.Fatalf("%d rows stored, want 3: the implausible row is still a restart", n)
	}
	logs := buf.String()
	if strings.Count(logs, "BootCount step") != 1 || !strings.Contains(logs, "device=1") || !strings.Contains(logs, "before=12") || !strings.Contains(logs, "after=47") {
		t.Fatalf("log %q, want one line naming the device and both counts", logs)
	}
}
