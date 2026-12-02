package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// fakeHTTP answers every call with err/reply and counts them.
type fakeHTTP struct {
	mu    sync.Mutex
	calls []string
	err   error
	reply string
	dump  []byte // DownloadConfig answers it
	dl    int    // DownloadConfig calls
	creds []bool // per call: the target carried web credentials
	// macAsks counts the MAC checks before a write over HTTP (#1395), which calls leaves out.
	macAsks int
}

// fakeMAC is the MAC of every device a fakeDevices holds unless the test stores one (or a list): the prober stores the
// MAC of every device it adds, and the write check over HTTP (#1395) compares the answer with it.
const fakeMAC = "aa:bb:cc:00:00:07"

// macCheck reports the identity question the router asks before a write over HTTP (askMAC, #1395).
func macCheck(ctx context.Context) bool { v, _ := ctx.Value(keyMACCheck).(bool); return v }

func (h *fakeHTTP) Command(ctx context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if macCheck(ctx) {
		// The host at the address is the stored device: the tests of the routing rules are not about the MAC check
		// (writecheck_test.go is), so its question is answered and left out of calls, and err meets the write itself.
		h.macAsks++
		return json.RawMessage(`{"StatusNET":{"Mac":"` + strings.ToUpper(fakeMAC) + `"}}`), nil
	}
	h.calls = append(h.calls, c)
	h.creds = append(h.creds, t.HasCredentials())
	if h.err != nil {
		return nil, h.err
	}
	return json.RawMessage(h.reply), nil
}
func (h *fakeHTTP) DownloadConfig(context.Context, tasmota.Target) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dl++
	return h.dump, h.err
}
func (h *fakeHTTP) RootPage(context.Context, tasmota.Target) (tasmota.RootInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "GET /")
	return tasmota.RootInfo{}, h.err
}
func (h *fakeHTTP) n() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.calls) }

// fakeMQTT records what the channel is asked to send.
type fakeMQTT struct {
	mu    sync.Mutex
	sent  []string
	loose []string
	err   error
	reply string
	down  bool
	onDo  func() // called after a command was recorded, before it answers
}

func (m *fakeMQTT) do(c string, loose bool) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, c)
	if m.onDo != nil {
		m.onDo()
	}
	if loose {
		m.loose = append(m.loose, c)
	}
	if m.err != nil {
		return nil, m.err
	}
	return json.RawMessage(m.reply), nil
}
func (m *fakeMQTT) Do(_ context.Context, _ model.Device, c string) (json.RawMessage, error) {
	return m.do(c, false)
}
func (m *fakeMQTT) DoLoose(_ context.Context, _ model.Device, c string) (json.RawMessage, error) {
	return m.do(c, true)
}
func (m *fakeMQTT) Connected() bool { return !m.down }
func (m *fakeMQTT) n() int          { m.mu.Lock(); defer m.mu.Unlock(); return len(m.sent) }

type fakeDevices struct {
	mu sync.Mutex
	d  model.Device
}

func (f *fakeDevices) GetDevice(context.Context, model.DeviceID) (model.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.d
	if d.MAC == "" && len(d.MACs) == 0 {
		d.MAC = fakeMAC
	}
	return d, nil
}

// facts builds the Facts of a healthy MQTT device from the snapshot; HTTP state comes from the memory.
type facts struct {
	mem         *Memory
	groupKnown  bool
	othersUnrd  []string
	snapshotted int
	healthNewer bool
	lwtOffline  bool
	unanswered  *Memory
	connChanged *Memory
	topicTaken  *TopicMarks
	httpOK      bool   // a fresh HTTP success is on record (HTTPOK); without it and without a failure: unknown
	afterFacts  func() // runs after each snapshot's facts are built: a change made while the command is prepared
}

func (f *facts) HTTPState(id model.DeviceID) HTTPState {
	if f.healthNewer {
		return HTTPState{} // a health poll succeeded after the failure: the cheap check says "try HTTP"
	}
	return f.memState(id)
}

func (f *facts) memState(id model.DeviceID) HTTPState {
	if kind, since, ok := f.mem.HTTPFailure(id); ok {
		return HTTPState{State: HTTPFailing, Kind: kind, Since: since}
	}
	if f.httpOK {
		return HTTPState{State: HTTPOK}
	}
	return HTTPState{}
}

func (f *facts) FactsFor(_ context.Context, d model.Device) (Facts, error) {
	f.snapshotted++
	now := time.Now()
	m := MQTTFacts{BusConnected: true, Ours: d.MQTT == model.MQTTOurs, Topic: d.Topic, TopicExclusive: true,
		OurFullTopic: "", LWTOnline: !f.lwtOffline, OthersGroupUnread: f.othersUnrd}
	if f.unanswered != nil {
		if _, since, ok := f.unanswered.HTTPFailure(d.ID); ok {
			m.ReadsUnansweredSince = since
		}
	}
	if f.connChanged != nil {
		if _, since, ok := f.connChanged.HTTPFailure(d.ID); ok {
			m.ConnChangedSince = since
		}
	}
	if f.topicTaken != nil {
		m.TopicTakenSince = f.topicTaken.Since(d.ID, d.Topic)
	}
	if f.groupKnown {
		m.GroupTopic, m.GroupTopicReadAt, m.LastProbeAt = "tasmotas", now, now.Add(-time.Hour)
	}
	if f.afterFacts != nil {
		f.afterFacts()
	}
	return Facts{Now: now, HTTP: f.memState(d.ID), MQTT: m, Password: Password{Mode: d.MQTTPasswordMode, BadAt: d.MQTTPasswordBadAt}}, nil
}

type rig struct {
	r    *Router
	http *fakeHTTP
	mq   *fakeMQTT
	devs *fakeDevices
	mem  *Memory
	f    *facts
}

func newRig(t *testing.T) *rig {
	t.Helper()
	mem := NewMemory(DefaultFailFor, time.Now)
	g := &rig{http: &fakeHTTP{reply: `{"HTTP":"yes"}`}, mq: &fakeMQTT{reply: `{"MQTT":"yes"}`}, mem: mem,
		devs: &fakeDevices{d: model.Device{ID: 7, Address: "192.0.2.7", Topic: "plug", MQTT: model.MQTTOurs}},
		f:    &facts{mem: mem, groupKnown: true}}
	g.r = NewRouter(Options{HTTP: g.http, Devices: g.devs, Facts: g.f, Memory: mem})
	g.r.SetMQTT(g.mq)
	g.f.unanswered = g.r.unanswered
	g.f.connChanged = g.r.MQTTConnChanged()
	g.f.topicTaken = g.r.TopicTaken()
	return g
}

func (g *rig) target() tasmota.Target { return tasmota.TargetFor(g.devs.d) }

func TestFailsOverToMQTTOnlyWhenNothingWasSent(t *testing.T) {
	// Why (D4): the HTTP request may have been executed. Only proofs of "never sent" allow the same
	// command to be started again on the other transport; anything else would double-execute it.
	for _, tc := range []struct {
		name     string
		err      error
		failover bool
	}{
		{"address outside the device networks", tasmota.ErrForbiddenAddr, true},
		{"401 before execution", tasmota.ErrAuth, true},
		// a write that got this answer on its first try is not proven unsent (TestAPIRefusedFailsOverOnlyForReadsOrAKnownRefusal)
		{"SetOption128: the handler runs nothing", tasmota.ErrHTTPAPIRefused, false},
		{"timeout: the command may have run", tasmota.ErrTimeout, false},
		{"unparsable answer: it ran", tasmota.ErrBadResponse, false},
		{"unknown outcome unreachable (dropped after the write)", tasmota.ErrUnreachable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			g.http.err = tc.err
			// a write that starts on HTTP: reads go MQTT first since #456, writes since #605 unless the device's
			// MQTT reads went unanswered
			g.r.unanswered.Fail(7, HTTPFailUnreachable)
			raw, err := g.r.Command(t.Context(), g.target(), "Power1 ON")
			if tc.failover {
				if err != nil || string(raw) != `{"MQTT":"yes"}` || g.mq.n() != 1 || g.http.n() != 1 {
					t.Fatalf("raw=%s err=%v http=%d mqtt=%d", raw, err, g.http.n(), g.mq.n())
				}
				return
			}
			if !errors.Is(err, tc.err) || g.mq.n() != 0 {
				t.Fatalf("err=%v mqtt=%d: a call whose outcome is unknown must not be sent again", err, g.mq.n())
			}
		})
	}
}

func TestRefusedConnectionIsOneMQTTSend(t *testing.T) {
	// Why (D4, #45): a closed listener is the proof that nothing left tasmofleet; the command is
	// then sent exactly once, over MQTT, and the next ones go there up front.
	g := newRig(t)
	g.devs.d.Address, g.devs.d.Port = "127.0.0.1", 1 // nothing listens
	cl := tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: loopback()})
	g.r = NewRouter(Options{HTTP: cl, Devices: g.devs, Facts: g.f, Memory: g.mem})
	g.r.SetMQTT(g.mq)
	g.f.unanswered = g.r.unanswered
	g.r.unanswered.Fail(7, HTTPFailUnreachable) // the write starts on HTTP (#605: else it would go MQTT first)
	ctx, tr := WithTrace(t.Context())
	if _, err := g.r.Command(ctx, g.target(), "Power1 ON"); err != nil {
		t.Fatal(err)
	}
	if g.mq.n() != 1 || tr.Via() != "mqtt" {
		t.Fatalf("mqtt sends = %d, via = %s", g.mq.n(), tr.Via())
	}
	if _, _, ok := g.mem.HTTPFailure(7); !ok {
		t.Error("the refusal was not remembered, the next call would try HTTP again")
	}
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 OFF"); err != nil || g.mq.n() != 2 {
		t.Fatalf("second command: err=%v mqtt=%d", err, g.mq.n())
	}
}

func TestTargetWithoutDeviceNeverUsesMQTT(t *testing.T) {
	// Why (D1): scans, MAC verifiers and address-change probes verify an address over HTTP; sending
	// them to a topic would answer for another device.
	g := newRig(t)
	g.http.err = tasmota.ErrForbiddenAddr
	g.mem.Fail(7, HTTPFailUnreachable)
	tg := tasmota.TargetFor(model.Device{Address: "192.0.2.7"})
	if _, err := g.r.Command(t.Context(), tg, "Status 5"); !errors.Is(err, tasmota.ErrForbiddenAddr) || g.mq.n() != 0 {
		t.Fatalf("err=%v mqtt=%d", err, g.mq.n())
	}
	if _, _, ok := g.mem.HTTPFailure(0); ok {
		t.Error("an address check was remembered as the failure of an inventory device")
	}
}

func TestReadsAndWritesFollowTheirOwnPath(t *testing.T) {
	// Why (review #279): an unread GroupTopic lets a read go to the topic but not a write; a write
	// to a topic that may be shared would change several devices.
	g := newRig(t)
	g.f.groupKnown = false
	g.mem.Fail(7, HTTPFailUnreachable)
	if _, err := g.r.Command(t.Context(), g.target(), "Status 2"); err != nil || g.mq.n() != 1 {
		t.Fatalf("read: err=%v mqtt=%d", err, g.mq.n())
	}
	g.http.err = tasmota.ErrUnreachable
	_, err := g.r.Command(t.Context(), g.target(), "Power1 ON")
	if err == nil || g.mq.n() != 1 {
		t.Fatalf("write: err=%v mqtt=%d, want a refusal without a send", err, g.mq.n())
	}
	if !strings.Contains(err.Error(), "GroupTopic") {
		t.Errorf("the error does not say why MQTT was not used: %v", err)
	}
	g.f.groupKnown = true
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 ON"); err != nil || g.mq.n() != 2 {
		t.Fatalf("write with a known group topic: err=%v mqtt=%d", err, g.mq.n())
	}
}

func TestPinnedPathsNeverFailOver(t *testing.T) {
	// Why (D5): a job that chose its path must not be rerouted half way.
	g := newRig(t)
	g.http.err = tasmota.ErrForbiddenAddr
	if _, err := g.r.Command(WithPath(t.Context(), HTTP), g.target(), "Status 2"); !errors.Is(err, tasmota.ErrForbiddenAddr) || g.mq.n() != 0 {
		t.Fatalf("pinned HTTP: err=%v mqtt=%d", err, g.mq.n())
	}
	g.mq.err = fmt.Errorf("mqtt: no answer: %w", tasmota.ErrTimeout)
	before := g.http.n()
	if _, err := g.r.Command(WithPath(t.Context(), MQTT), g.target(), "Status 2"); !errors.Is(err, tasmota.ErrTimeout) || g.http.n() != before {
		t.Fatalf("pinned MQTT: err=%v http calls %d -> %d", err, before, g.http.n())
	}
	// pinned MQTT works although HTTP is not failing, but a write still needs the strict conditions
	g.mq.err = nil
	g.f.groupKnown = false
	n := g.mq.n()
	if _, err := g.r.Command(WithPath(t.Context(), MQTT), g.target(), "Power1 ON"); err == nil || g.mq.n() != n {
		t.Fatalf("pinned MQTT write with an unread group topic: err=%v", err)
	}
	// #608: an update's OtaUrl and Upgrade 1 are such writes; on a topic that may be shared they would flash other
	// devices without their own Guard.
	for _, c := range []string{"OtaUrl http://fw.example/fw/16.0.0/tasmota.bin.gz", "Upgrade 1"} {
		if _, err := g.r.Command(WithPath(t.Context(), MQTT), g.target(), c); err == nil || g.mq.n() != n {
			t.Fatalf("pinned %q with an unread group topic: err=%v", c, err)
		}
	}
}

func TestAFailedMQTTSendIsNeverRepeatedOverHTTP(t *testing.T) {
	// Why (D4): never MQTT -> HTTP after a publish.
	g := newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable)
	g.mq.err = fmt.Errorf("mqtt: no answer: %w", tasmota.ErrTimeout)
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 TOGGLE"); !errors.Is(err, tasmota.ErrTimeout) || g.http.n() != 0 {
		t.Fatalf("err=%v http calls=%d", err, g.http.n())
	}
}

func TestUpgradeAndRestoreCommandsOnlyGoOverMQTTPinned(t *testing.T) {
	// Why: an upgrade or a configuration restore is run by a job with its own safety checks
	// (Guard, probe-first). The generic router must not start one on a transport nobody chose.
	g := newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable)
	g.http.err = tasmota.ErrForbiddenAddr
	for _, c := range []string{"Upgrade 1", "WebGetConfig http://x/y", "Backlog OtaUrl http://x/y; Upgrade 1"} {
		if _, err := g.r.Command(t.Context(), g.target(), c); err == nil || g.mq.n() != 0 {
			t.Errorf("%q: err=%v mqtt=%d", c, err, g.mq.n())
		}
	}
	n := g.mq.n()
	if _, err := g.r.Command(WithPath(t.Context(), MQTT), g.target(), "Upgrade 1"); err != nil || g.mq.n() != n+1 {
		t.Fatalf("pinned: err=%v mqtt=%d", err, g.mq.n())
	}
}

// Why (#659): the console and bulk gates ask CommandAction what a command needs, and must agree with what the
// router does with it: a command the gate calls a job is never published over MQTT, one it calls a write is (when
// HTTP fails and MQTT is usable). A second copy of the rule in the web layer let `Upgrade <url>` through the console
// of a device only MQTT could write to, where it failed with the refusal.
func TestCommandActionIsWhatTheRouterDoes(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want Action
	}{
		{"Upgrade 1", ActJob},
		{"upgrade http://x/y", ActJob},
		{"WebGetConfig http://x/y", ActJob},
		{"Backlog Upgrade 1", ActJob},
		{"Backlog OtaUrl http://x/y; Upgrade 1", ActJob},
		{"Upgrade", ActWrites}, // the bare probe starts nothing
		{"OtaUrl http://x/y", ActWrites},
		{"Power1 ON", ActWrites},
		{"Status 2", ActCommands},
		{"TelePeriod", ActCommands},
		{"NoSuchCommand 1", ActWrites}, // not classified: counts as a write
		// #702: a bare MqttUser only reports (admin-only in the console, but that is who may send it, not
		// what it does); with a value it changes the login and restarts the device.
		{"MqttUser", ActCommands},
		{"mqttuser", ActCommands},
		{"MqttUser2", ActWrites}, // only the exact bare name: an indexed reply would not be matched over MQTT
		{"MqttUser bob", ActWrites},
		{"Backlog MqttUser", ActWrites},
		{"MqttPassword", ActWrites}, // not on the list: a bare MqttPassword stays a write
		// #711: the bare reads of a policy rule (OtaUrl, the PowerRetain template, LogHost, SwitchMode<n>) only
		// report; set, numbered differently or inside a Backlog they change the device. OtaUrl with a URL stays a
		// write and never becomes a job: it only prepares an update.
		{"OtaUrl", ActCommands},
		{"PowerRetain", ActCommands},
		{"LogHost", ActCommands},
		{"SwitchMode1", ActCommands},
		{"OtaUrl 1", ActWrites},
		{"PowerRetain 1", ActWrites},
		{"LogHost syslog.lan", ActWrites},
		{"SwitchMode1 2", ActWrites},
		{"SwitchMode01", ActWrites},
		{"OtaUrl2", ActWrites},
		{"Backlog OtaUrl", ActWrites},
		{"Backlog PowerRetain", ActWrites},
		{"LogPort", ActWrites}, // a generic name nobody checked in the source stays a write
	} {
		if got := CommandAction(c.cmd); got != c.want {
			t.Errorf("CommandAction(%q) = %s, want %s", c.cmd, got, c.want)
			continue
		}
		g := newRig(t)
		g.mem.Fail(7, HTTPFailAPIRefused)
		g.http.err = tasmota.ErrHTTPAPIRefused
		_, _ = g.r.Command(t.Context(), g.target(), c.cmd)
		if published := g.mq.n() > 0; published && c.want == ActJob {
			t.Errorf("%q is a job but the router published it over MQTT", c.cmd)
		} else if !published && c.want == ActWrites && c.cmd == "Power1 ON" {
			t.Errorf("%q is a write MQTT can carry but the router did not publish it", c.cmd)
		}
	}
}

func TestSecretReplyIsScrubbedOverMQTT(t *testing.T) {
	// Why (#274): WebPassword and MqttPassword echo the new password in their RESULT; over MQTT it
	// travels on stat/<t>/RESULT and must be masked before anything stores or shows it.
	g := newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable)
	g.mq.reply = `{"WebPassword":"hunter2"}`
	raw, err := g.r.Command(t.Context(), g.target(), "WebPassword hunter2")
	if err != nil || strings.Contains(string(raw), "hunter2") {
		t.Fatalf("raw=%s err=%v", raw, err)
	}
}

// Why (#809 review): the router masks the reply of every command cmdpolicy marks Redact, and TasmoFleet's own reads
// rely on that one mask (redactguard copies it). Masked only over MQTT, a bare MqttUser, BSSId1 or TmChatId answered
// the clear value whenever the reply came back over HTTP (no broker, a job pinned to HTTP, a failing MQTT read, an
// address check), so a comparison or a page built on it saw "***" on one transport and the secret on the other. The
// Status 6 block is no secret command: the Settings read and the restore's lockout take MqttUser from it, and it must
// arrive whole on every path.
func TestASecretReplyIsMaskedWhicheverTransportCarriesIt(t *testing.T) {
	for _, path := range []struct {
		name string
		set  func(*rig) (context.Context, tasmota.Target)
	}{
		{"no broker", func(g *rig) (context.Context, tasmota.Target) { g.r.SetMQTT(nil); return t.Context(), g.target() }},
		{"pinned to HTTP", func(g *rig) (context.Context, tasmota.Target) { return WithPath(t.Context(), HTTP), g.target() }},
		{"MQTT read failed", func(g *rig) (context.Context, tasmota.Target) {
			g.mq.err = fmt.Errorf("mqtt: refused: %w", mqttcmd.ErrRefused)
			return t.Context(), g.target()
		}},
		{"address check", func(g *rig) (context.Context, tasmota.Target) {
			return t.Context(), tasmota.TargetFor(model.Device{Address: "192.0.2.7"})
		}},
		{"over MQTT", func(g *rig) (context.Context, tasmota.Target) { return t.Context(), g.target() }},
	} {
		for _, tc := range []struct {
			cmd, reply, secret string
			masked             bool
		}{
			{"MqttUser", `{"MqttUser":"alice"}`, "alice", true},
			{"BSSId1", `{"BSSId1":"AA:BB:CC:DD:EE:FF"}`, "AA:BB:CC:DD:EE:FF", true},
			{"TmChatId", `{"TmChatId":"123456789"}`, "123456789", true},
			{"Status 6", `{"StatusMQT":{"MqttHost":"broker","MqttUser":"alice"}}`, "alice", false},
		} {
			g := newRig(t)
			g.http.reply, g.mq.reply = tc.reply, tc.reply
			ctx, tg := path.set(g)
			raw, err := g.r.Command(ctx, tg, tc.cmd)
			if err != nil {
				t.Errorf("%s, %q: %v", path.name, tc.cmd, err)
				continue
			}
			if shown := strings.Contains(string(raw), tc.secret); shown == tc.masked {
				t.Errorf("%s, %q: reply %s, masked %v wanted (mqtt=%d http=%d)", path.name, tc.cmd, raw, tc.masked, g.mq.n(), g.http.n())
			}
		}
	}
}

func TestTopicChangeBetweenSnapshotAndSendSendsNothing(t *testing.T) {
	// Why: the facts and the send look at one snapshot; an edit that lands in between must not
	// publish to the old topic.
	g := newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable)
	g.f.mem = g.mem
	g.r.o.Facts = changingFacts{inner: g.f, devs: g.devs}
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 ON"); err == nil || g.mq.n() != 0 {
		t.Fatalf("err=%v mqtt=%d", err, g.mq.n())
	}
}

type changingFacts struct {
	inner *facts
	devs  *fakeDevices
}

func (c changingFacts) HTTPState(id model.DeviceID) HTTPState { return c.inner.HTTPState(id) }
func (c changingFacts) FactsFor(ctx context.Context, d model.Device) (Facts, error) {
	f, err := c.inner.FactsFor(ctx, d)
	c.devs.mu.Lock()
	c.devs.d.Topic = "renamed"
	c.devs.mu.Unlock()
	return f, err
}

func TestConsoleUsesTheLooseMatch(t *testing.T) {
	g := newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable)
	if _, err := g.r.Command(WithConsole(t.Context()), g.target(), "Template"); err != nil || len(g.mq.loose) != 1 {
		t.Fatalf("err=%v loose=%v", err, g.mq.loose)
	}
	if _, err := g.r.Command(t.Context(), g.target(), "Status 2"); err != nil || len(g.mq.loose) != 1 {
		t.Fatalf("an automated read must match strictly: %v", g.mq.loose)
	}
}

func TestMQTTNotConnectedKeepsHTTP(t *testing.T) {
	// Why: before the broker is up (and in the CLI) the router is the HTTP client it wraps.
	g := newRig(t)
	g.mq.down = true
	g.http.err = tasmota.ErrForbiddenAddr
	if _, err := g.r.Command(t.Context(), g.target(), "Status 2"); !errors.Is(err, tasmota.ErrForbiddenAddr) || g.mq.n() != 0 {
		t.Fatalf("err=%v", err)
	}
	g.r.SetMQTT(nil)
	if _, err := g.r.Command(t.Context(), g.target(), "Status 2"); !errors.Is(err, tasmota.ErrForbiddenAddr) {
		t.Fatalf("err=%v", err)
	}
}

func TestHTTPFailureMemory(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	m := NewMemory(10*time.Minute, func() time.Time { return now })
	m.Fail(1, HTTPFailUnreachable)
	now = now.Add(5 * time.Minute)
	m.Fail(1, HTTPFailAuth) // a second failure extends the series but keeps its start
	kind, since, ok := m.HTTPFailure(1)
	if !ok || kind != HTTPFailAuth || !since.Equal(now.Add(-5*time.Minute)) {
		t.Fatalf("%v %v %v", kind, since, ok)
	}
	now = now.Add(9 * time.Minute)
	if _, _, ok := m.HTTPFailure(1); !ok {
		t.Error("expired too early")
	}
	now = now.Add(2 * time.Minute)
	if _, _, ok := m.HTTPFailure(1); ok {
		t.Error("a failure lasts 10 minutes after the last one")
	}
	m.Fail(2, HTTPFailUnreachable)
	m.Clear(2)
	if _, _, ok := m.HTTPFailure(2); ok {
		t.Error("an answered call clears the failure")
	}
}

func TestObserverRemembersWhatHTTPShows(t *testing.T) {
	// Why: the health poll shares the memory, so a device whose port stopped answering is routed
	// to MQTT before anyone sends it a command, and a recovered one is not kept on MQTT.
	g := newRig(t)
	h := g.r.HTTPOnly()
	for _, tc := range []struct {
		err  error
		want HTTPFailKind
	}{{tasmota.ErrUnreachable, HTTPFailUnreachable}, {tasmota.ErrForbiddenAddr, HTTPFailOutside}, {tasmota.ErrHTTPAPIRefused, HTTPFailAPIRefused}, {tasmota.ErrAuth, HTTPFailAuth}} {
		g.mem.Clear(7)
		g.http.err = tc.err
		_, _ = h.Command(t.Context(), g.target(), "Status 11")
		if k, _, ok := g.mem.HTTPFailure(7); !ok || k != tc.want {
			t.Errorf("%v: %v %v", tc.err, k, ok)
		}
	}
	g.http.err = tasmota.ErrTimeout
	_, _ = h.Command(t.Context(), g.target(), "Status 11")
	if _, _, ok := g.mem.HTTPFailure(7); !ok {
		t.Error("a timeout says nothing; it must not clear a failure")
	}
	g.http.err = nil
	_, _ = h.Command(t.Context(), g.target(), "Status 11")
	if _, _, ok := g.mem.HTTPFailure(7); ok {
		t.Error("a successful call must clear the failure")
	}
}

// Why (#854): a device that restarts answers nothing for a few seconds, which says nothing about its HTTP API. A poll
// made while it is known to restart (a restore's wait, WithRestarting) that fails must not mark HTTP failing for ten
// minutes, or the backups after the restart leave the files out; its answer still clears a failure, and the same
// failure without the mark is remembered as before.
func TestAPollWhileTheDeviceRestartsIsNoHTTPFailure(t *testing.T) {
	g := newRig(t)
	h := g.r.HTTPOnly()
	poll := WithRestarting(t.Context())
	g.http.err = tasmota.ErrUnreachable
	_, _ = h.Command(poll, g.target(), "Status 1")
	if k, _, ok := g.mem.HTTPFailure(7); ok {
		t.Fatalf("a poll of a restarting device marked HTTP failing (%s)", k)
	}
	_, _ = h.Command(t.Context(), g.target(), "Status 1")
	if _, _, ok := g.mem.HTTPFailure(7); !ok {
		t.Fatal("the same failure outside a restart must be remembered")
	}
	g.http.err = nil
	_, _ = h.Command(poll, g.target(), "Status 1")
	if _, _, ok := g.mem.HTTPFailure(7); ok {
		t.Error("an answer to a poll of a restarting device must clear the failure")
	}
}

// Why (#854): only a poll left unanswered is explained by the restart. A refused web password during the wait is an
// answer of the device (or the host at its address), which a restart does not explain: it must be remembered as
// before, or the next HTTP call sends the stored credentials again although HTTP said they are wrong.
func TestARefusalWhileTheDeviceRestartsIsStillAnHTTPFailure(t *testing.T) {
	g := newRig(t)
	h := g.r.HTTPOnly()
	g.http.err = tasmota.ErrAuth
	_, _ = h.Command(WithRestarting(t.Context()), g.target(), "Status 1")
	if k, _, ok := g.mem.HTTPFailure(7); !ok || k != HTTPFailAuth {
		t.Fatalf("a refused password during the restart: remembered %v (%q), want %q", ok, k, HTTPFailAuth)
	}
}

func TestUploadAndBootSwitchPassThroughToHTTPOnly(t *testing.T) {
	// Why (D1, D4): uploads and the safeboot switch are HTTP only and never fail over.
	g := newRig(t)
	if err := g.r.UploadFirmware(t.Context(), g.target(), "x.bin", 1, strings.NewReader("x")); !errors.Is(err, tasmota.ErrUploadUnsupported) {
		t.Fatalf("a client that cannot upload: %v", err)
	}
	if g.mq.n() != 0 {
		t.Fatal("an upload reached MQTT")
	}
}

// Why (#1005): the router decides from a snapshot and checks right before it publishes that the device's MQTT settings
// are still those. A group topic set meanwhile (GroupTopic2 here) means another group now reaches the device, or the
// device's topic now reaches a group: the facts of the snapshot no longer hold, so nothing is published over MQTT.
func TestAGroupTopicSetWhileTheCommandIsPreparedStopsTheMQTTPublish(t *testing.T) {
	for _, cmd := range []string{"Status 2", "Power1 ON"} {
		g := newRig(t)
		g.devs.d.GroupTopic = "tasmotas"
		g.f.afterFacts = func() {
			g.devs.mu.Lock()
			g.devs.d.MoreGroupTopics = []string{"kitchen"}
			g.devs.mu.Unlock()
		}
		_, _ = g.r.Command(t.Context(), g.target(), cmd) // the outcome over HTTP is not the point here
		if g.mq.n() != 0 {
			t.Errorf("%s: published over MQTT although GroupTopic2 changed after the snapshot", cmd)
		}
	}
}

func TestMQTTBlockerMatchesChoose(t *testing.T) {
	// Why: the router's pinned calls use the same conditions Choose uses for its decision.
	f := Facts{MQTT: MQTTFacts{BusConnected: true, Ours: true, Topic: "plug", TopicExclusive: true, LWTOnline: true,
		GroupTopic: "g", GroupTopicReadAt: time.Now(), LastProbeAt: time.Now().Add(-time.Hour)}}
	if why := MQTTBlocker(f, true); why != "" {
		t.Fatal(why)
	}
	f.MQTT.GroupTopicReadAt = time.Time{}
	if MQTTBlocker(f, true) == "" || MQTTBlocker(f, false) != "" {
		t.Error("an unread group topic blocks writes only")
	}
}

func TestACutOffWriteNeedsAConfirmationOverMQTT(t *testing.T) {
	// Why (D13): a new topic, host or login published to a device that only MQTT reaches can cut it off
	// for good. The console's confirmation carries the consent; nothing else does, and a refusal
	// publishes nothing, over the routed path and after a failover alike. The failover is that of a
	// write that starts on HTTP (the device's MQTT reads go unanswered): a routed write goes MQTT first
	// while HTTP is not known to fail, and needs no consent there while HTTP answers right before (#605).
	for _, name := range []string{"routed", "failover"} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			base := t.Context()
			if name == "routed" {
				g.mem.Fail(7, HTTPFailUnreachable)
			} else {
				g.http.err = tasmota.ErrForbiddenAddr
				g.r.unanswered.Fail(7, HTTPFailUnreachable) // the write starts on HTTP
			}
			for _, c := range []string{"Topic other", "Backlog Power ON; MqttHost 10.0.0.9", "SetOption3 0", "Prefix1 x"} {
				ctx, tr := WithTrace(base)
				_, err := g.r.Command(ctx, g.target(), c)
				if !errors.Is(err, ErrCutOff) || g.mq.n() != 0 || tr.Via() != "none" {
					t.Fatalf("%q: err=%v mqtt=%d via=%s, want a refusal that published nothing", c, err, g.mq.n(), tr.Via())
				}
				if !strings.Contains(err.Error(), "not sent: this device is reached over MQTT only") || strings.Contains(err.Error(), "other") {
					t.Errorf("%q: text = %v", c, err)
				}
			}
			if _, err := g.r.Command(WithCutOffConsent(t.Context()), g.target(), "Topic other"); err != nil || g.mq.n() != 1 {
				t.Fatalf("with the consent: err=%v mqtt=%d", err, g.mq.n())
			}
			// a plain write and a query need no consent
			if _, err := g.r.Command(t.Context(), g.target(), "Topic"); err != nil {
				t.Fatalf("query: %v", err)
			}
		})
	}
}

func TestOverHTTPACutOffWriteIsSentAsAlways(t *testing.T) {
	// Why: the consent only concerns a device reached over MQTT only; a device whose HTTP answers takes the change
	// without a question. Since #605 it goes over MQTT first after HTTP answered one Status 11 (HTTP stays for the
	// next command if MQTT loses the device); a device that is not on our broker takes it over HTTP as always.
	g := newRig(t)
	g.f.httpOK = true
	if _, err := g.r.Command(t.Context(), g.target(), "Topic other"); err != nil || g.http.n() != 1 || g.http.calls[0] != "Status 11" || g.mq.n() != 1 {
		t.Fatalf("on our broker: err=%v http=%v mqtt=%d", err, g.http.calls, g.mq.n())
	}
	g = newRig(t)
	g.devs.d.MQTT = model.MQTTOtherBroker
	if _, err := g.r.Command(t.Context(), g.target(), "Topic other"); err != nil || g.http.n() != 1 || g.mq.n() != 0 {
		t.Fatalf("not on our broker: err=%v http=%d mqtt=%d", err, g.http.n(), g.mq.n())
	}
}

func TestAPIRefusedFailsOverOnlyForReadsOrAKnownRefusal(t *testing.T) {
	// Why (D4 amended): a device with SetOption128 0 sends nothing for a /cm request with the wrong
	// Referer, but the same silence can follow a command that ran. A write that gets that answer on its
	// first try is therefore not repeated over MQTT; reads are, and so is any call to a device the memory
	// already knows to refuse the API.
	g := newRig(t)
	g.http.err = tasmota.ErrHTTPAPIRefused
	g.r.unanswered.Fail(7, HTTPFailUnreachable) // the write starts on HTTP (#605: else it would go MQTT first)
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 TOGGLE"); !errors.Is(err, tasmota.ErrHTTPAPIRefused) || g.mq.n() != 0 {
		t.Fatalf("first-try write: err=%v mqtt=%d", err, g.mq.n())
	}
	g = newRig(t)
	g.http.err = tasmota.ErrHTTPAPIRefused
	g.r.unanswered.Fail(7, HTTPFailUnreachable) // reads go MQTT first since #456; marked, this one starts on HTTP
	if _, err := g.r.Command(t.Context(), g.target(), "Status 2"); err != nil || g.http.n() != 1 || g.mq.n() != 1 {
		t.Fatalf("read: err=%v http=%d mqtt=%d", err, g.http.n(), g.mq.n())
	}
	g = newRig(t)
	g.mem.Fail(7, HTTPFailAPIRefused)
	g.http.err = tasmota.ErrHTTPAPIRefused
	// memory says failing, so Choose already routes this write to MQTT up front
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 TOGGLE"); err != nil || g.mq.n() != 1 || g.http.n() != 0 {
		t.Fatalf("known refusal: err=%v mqtt=%d http=%d", err, g.mq.n(), g.http.n())
	}
}

func TestAPIRefusedWriteFailsOverWhenTheMemoryAlreadyKnewTheRefusal(t *testing.T) {
	// Why (D4 amended): the cheap HTTP check (a health poll newer than the failure) says "try HTTP", while
	// the memory still holds API-refused from before this call. The answer to the write is then the same
	// refusal the memory already knew, so the write goes over MQTT once. Without that history it does not.
	g := newRig(t)
	g.mem.Fail(7, HTTPFailAPIRefused)
	g.f.healthNewer = true
	g.http.err = tasmota.ErrHTTPAPIRefused
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 TOGGLE"); err != nil || g.http.n() != 1 || g.mq.n() != 1 {
		t.Fatalf("err=%v http=%d mqtt=%d", err, g.http.n(), g.mq.n())
	}
	g = newRig(t)
	g.mem.Fail(7, HTTPFailUnreachable) // failing, but not because of the API
	g.f.healthNewer = true
	g.http.err = tasmota.ErrHTTPAPIRefused
	if _, err := g.r.Command(t.Context(), g.target(), "Power1 TOGGLE"); !errors.Is(err, tasmota.ErrHTTPAPIRefused) || g.mq.n() != 0 {
		t.Fatalf("a write whose first refusal is this call: err=%v mqtt=%d", err, g.mq.n())
	}
}

func TestTraceSaysNoneWhenNothingWasSent(t *testing.T) {
	g := newRig(t)
	g.http.err = tasmota.ErrForbiddenAddr
	g.mq.down = true // no MQTT either
	ctx, tr := WithTrace(t.Context())
	_, _ = g.r.Command(ctx, g.target(), "Power1 ON")
	if tr.Via() != "none" {
		t.Fatalf("via = %s", tr.Via())
	}
	if (*Trace)(nil).Via() != "http" {
		t.Error("no trace reads as http")
	}
}
