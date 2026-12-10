package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/transport"
)

type fakeFactsDevices struct{ devs []model.Device }

func (f fakeFactsDevices) GetDevice(_ context.Context, id model.DeviceID) (model.Device, error) {
	for _, d := range f.devs {
		if d.ID == id {
			return d, nil
		}
	}
	return model.Device{}, errors.New("not found")
}
func (f fakeFactsDevices) ListDevices(context.Context) ([]model.Device, error) { return f.devs, nil }

type fakeFactsHealth map[model.DeviceID]model.Health

func (f fakeFactsHealth) Get(id model.DeviceID) model.Health { return f[id] }

type fakeMemory struct {
	kind  transport.HTTPFailKind
	since time.Time
	ok    bool
}

func (m fakeMemory) HTTPFailure(model.DeviceID) (transport.HTTPFailKind, time.Time, bool) {
	return m.kind, m.since, m.ok
}

func (fakeMemory) LastFailure(model.DeviceID) (time.Time, bool) { return time.Time{}, false }

var factsNow = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func newFacts(devs []model.Device, h fakeFactsHealth, mem HTTPMemory) *TransportFacts {
	return &TransportFacts{
		Devices: fakeFactsDevices{devs}, Health: h, Memory: mem,
		BusConnected: func() bool { return true }, BusConnectedSince: func() time.Time { return factsNow.Add(-time.Hour) },
		// The bus heard the will of the desk (topic "a", the device most tests route for) and of nothing else (#972).
		BusWills:        func() mqttbus.Wills { return mqttbus.Wills{Up: []string{"a"}, Heard: true, Complete: true} },
		FullTopic:       func() string { return "%prefix%/%topic%/" },
		FirmwareBaseURL: func() string { return "http://fw" }, BrokerPassword: func() string { return "pw" }, Now: func() time.Time { return factsNow },
	}
}

// Why (review H1): a message to a topic another device listens on, as Topic or as GroupTopic
// (fresh or stale, own included), reaches the wrong device; Facts must say so for every shape of it.
func TestFactsTopicExclusive(t *testing.T) {
	cases := []struct {
		name string
		devs []model.Device
		want bool // for device 1
	}{
		{"alone", []model.Device{{ID: 1, Topic: "a"}}, true},
		{"others different, default group topics", []model.Device{{ID: 1, Topic: "a", GroupTopic: "tasmotas"}, {ID: 2, Topic: "b", GroupTopic: "tasmotas"}}, true},
		{"same topic", []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "a"}}, false},
		{"case differs: MQTT topics are case sensitive", []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "A"}}, true},
		{"B's GroupTopic is A's Topic", []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "b", GroupTopic: "a"}}, false},
		{"B's stale GroupTopic is A's Topic", []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "b", GroupTopic: "a", GroupTopicReadAt: time.Time{}, MoreGroupTopicsReadAt: time.Time{}}}, false},
		{"own GroupTopic is the Topic", []model.Device{{ID: 1, Topic: "a", GroupTopic: "a"}}, false},
		{"expanded topics collide through FullTopic", []model.Device{
			{ID: 1, Topic: "a", FullTopic: "%prefix%/%topic%/"},
			{ID: 2, Topic: "a", FullTopic: "x/%topic%/"}}, false},
		{"B's group topic expands to A's command topic", []model.Device{
			{ID: 1, Topic: "a"}, {ID: 2, Topic: "b", GroupTopic: "a", FullTopic: "%prefix%/%topic%"}}, false},
		{"trailing slash is not a difference", []model.Device{
			{ID: 1, Topic: "a", FullTopic: "%prefix%/%topic%"}, {ID: 2, Topic: "a"}}, false},
		{"FullTopic without %topic%", []model.Device{{ID: 1, Topic: "a", FullTopic: "%prefix%/room/"}}, false},
		{"FullTopic with an unexpandable placeholder", []model.Device{{ID: 1, Topic: "a", FullTopic: "%prefix%/%hostname%/%topic%/"}}, false},
		// Why (review recheck 1): unknown is not exclusive; a neighbour whose stem cannot be known
		// might listen on ours (fixed topic, %hostname%, %id%).
		{"B's FullTopic has no %topic%", []model.Device{{ID: 1, Topic: "kitchen"}, {ID: 2, Topic: "x", FullTopic: "%prefix%/kitchen/"}}, false},
		{"B's FullTopic is only the prefix", []model.Device{{ID: 1, Topic: "kitchen"}, {ID: 2, Topic: "", FullTopic: "%prefix%/"}}, false},
		{"B's FullTopic has %hostname%", []model.Device{{ID: 1, Topic: "kitchen"}, {ID: 2, Topic: "b", FullTopic: "%prefix%/%hostname%/"}}, false},
		// Why (review M2): GetTopic_P collapses "//", and a stem that is a level prefix of ours overlaps.
		{"B's // collapses onto A's stem", []model.Device{{ID: 1, Topic: "kitchen"}, {ID: 2, Topic: "chen", FullTopic: "%prefix%//kit%topic%/"}}, false},
		{"B's stem is a level prefix of A's", []model.Device{{ID: 1, Topic: "kitchen"}, {ID: 2, Topic: "k", FullTopic: "%prefix%/%topic%/%topic%/"}}, true},
		{"A's stem lies below B's", []model.Device{{ID: 1, Topic: "kitchen", FullTopic: "%prefix%/room/%topic%/"}, {ID: 2, Topic: "room", FullTopic: "%prefix%/%topic%/"}}, false},
		{"B listens on a fixed level above A", []model.Device{{ID: 1, Topic: "x", FullTopic: "%prefix%/kitchen/%topic%/"}, {ID: 2, Topic: "kitchen"}}, false},
		{"B without topic and FullTopic is HTTP only", []model.Device{{ID: 1, Topic: "a"}, {ID: 2}}, true},
		{"similar names do not overlap", []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "ab"}}, true},
		{"no topic", []model.Device{{ID: 1}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, err := newFacts(c.devs, fakeFactsHealth{}, nil).Facts(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if f.MQTT.TopicExclusive != c.want {
				t.Errorf("exclusive = %v", f.MQTT.TopicExclusive)
			}
		})
	}
	if _, err := newFacts(nil, fakeFactsHealth{}, nil).Facts(context.Background(), 99); err == nil {
		t.Error("unknown device must fail")
	}
}

func TestFactsHTTPState(t *testing.T) {
	d := []model.Device{{ID: 1}}
	since := factsNow.Add(-time.Hour)
	cases := []struct {
		name string
		h    model.Health
		mem  HTTPMemory
		want transport.HTTPState
	}{
		{"nothing known", model.Health{}, nil, transport.HTTPState{}},
		{"recent success", model.Health{SeenHTTP: factsNow.Add(-14 * time.Minute)}, nil, transport.HTTPState{State: transport.HTTPOK}},
		// Why: after 15 minutes without a success HTTP is unknown, not ok.
		{"old success", model.Health{SeenHTTP: factsNow.Add(-15 * time.Minute)}, nil, transport.HTTPState{}},
		{"failure remembered", model.Health{}, fakeMemory{transport.HTTPFailAuth, since, true},
			transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailAuth, Since: since}},
		// Why: a success after the failure began means the memory is stale; do not route around a working HTTP.
		{"success after failure", model.Health{SeenHTTP: factsNow.Add(-time.Minute)}, fakeMemory{transport.HTTPFailUnreachable, since, true},
			transport.HTTPState{State: transport.HTTPOK}},
		{"memory without failure", model.Health{}, fakeMemory{}, transport.HTTPState{}},
		// #416 decision: a router HTTP success only clears the remembered failure (Memory.Clear); it
		// does not refresh SeenHTTP, which stays "last successful health poll". So after the clear
		// HTTP is "not checked lately" until the next poll, never "ok" on the router's say-so
		// (a parsed error answer also clears, and proves reachability, not that HTTP works).
		{"failure cleared by a router answer, stale poll", model.Health{SeenHTTP: factsNow.Add(-2 * time.Hour)}, fakeMemory{}, transport.HTTPState{}},
		// Why (#447): the tracker keeps a refused HTTP API until HTTP answers again, the memory only ten minutes.
		// The router decides on these facts too: with the memory cold it would try HTTP first, and a backup's
		// /dl that Tasmota leaves unanswered is not "provably unsent", so a device MQTT can serve would fail.
		// Why (#645): "Since" is when the API was first found off, not the latest refusal, which moves with every poll.
		{"API off, the memory forgot", model.Health{State: model.HealthOnline, HTTPRefusedSince: factsNow.Add(-50 * time.Minute), HTTPRefusedAt: factsNow.Add(-20 * time.Minute)}, nil,
			transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailAPIRefused, Since: factsNow.Add(-50 * time.Minute)}},
		{"API off after a fresh answer", model.Health{State: model.HealthOnline, SeenHTTP: factsNow.Add(-12 * time.Minute), HTTPRefusedSince: factsNow.Add(-11 * time.Minute), HTTPRefusedAt: factsNow.Add(-11 * time.Minute)}, fakeMemory{},
			transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailAPIRefused, Since: factsNow.Add(-11 * time.Minute)}},
		{"an answer after the refusal", model.Health{State: model.HealthOnline, SeenHTTP: factsNow.Add(-time.Minute), HTTPRefusedAt: factsNow.Add(-20 * time.Minute)}, nil,
			transport.HTTPState{State: transport.HTTPOK}},
		{"refused, then the device went offline", model.Health{State: model.HealthOffline, Since: factsNow.Add(-5 * time.Minute), HTTPRefusedAt: factsNow.Add(-20 * time.Minute)}, nil,
			transport.HTTPState{}},
		{"a failure the memory holds comes first", model.Health{State: model.HealthOnline, HTTPRefusedAt: factsNow.Add(-20 * time.Minute)}, fakeMemory{transport.HTTPFailUnreachable, since, true},
			transport.HTTPState{State: transport.HTTPFailing, Kind: transport.HTTPFailUnreachable, Since: since}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, err := newFacts(d, fakeFactsHealth{1: c.h}, c.mem).Facts(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if f.HTTP != c.want {
				t.Errorf("HTTP = %+v, want %+v", f.HTTP, c.want)
			}
		})
	}
}

// Why: Choose can only judge a GroupTopic stale against the last Status 1 read; the Status 1 stamp
// (OTAURLReadAt) and an HTTP probe's DetectedAt both are such reads, the later one counts.
func TestFactsLastProbeAndMQTT(t *testing.T) {
	stamp := factsNow.Add(-2 * time.Hour)
	det := factsNow.Add(-time.Hour)
	d := model.Device{ID: 1, Topic: "t", MQTT: model.MQTTOurs, FullTopic: "x/%topic%/", GroupTopic: "g", GroupTopicReadAt: stamp, MoreGroupTopicsReadAt: stamp,
		OTAURLReadAt: stamp, Identity: model.Identity{DetectedAt: det}, MQTTPasswordMode: model.MQTTPasswordOwn,
		FWReach: model.FWReach{State: model.FWReachNo, At: stamp}}
	f, err := newFacts([]model.Device{d}, fakeFactsHealth{1: {LWT: "Online"}}, nil).Facts(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	m := f.MQTT
	if !m.LastProbeAt.Equal(det) || !m.LWTOnline || !m.Ours || m.GroupTopic != "g" || m.FullTopic != "x/%topic%/" || m.OurFullTopic != "%prefix%/%topic%/" || !m.BusConnected {
		t.Errorf("mqtt facts: %+v", m)
	}
	if f.Password.Mode != model.MQTTPasswordOwn || f.FWReach.State != model.FWReachNo || !f.FirmwareBaseURL || !f.Now.Equal(factsNow) {
		t.Errorf("facts: %+v", f)
	}
	d.OTAURLReadAt = factsNow // Status 1 newer than the identity
	f, _ = newFacts([]model.Device{d}, fakeFactsHealth{1: {LWT: "Offline"}}, nil).Facts(context.Background(), 1)
	if !f.MQTT.LastProbeAt.Equal(factsNow) || f.MQTT.LWTOnline {
		t.Errorf("mqtt facts: %+v", f.MQTT)
	}
	s := newFacts([]model.Device{d}, fakeFactsHealth{}, nil)
	s.FirmwareBaseURL = func() string { return "" }
	if f, _ = s.Facts(context.Background(), 1); f.FirmwareBaseURL {
		t.Error("empty FIRMWARE_BASE_URL must read as not configured")
	}
}

// Why: the fit comes from fwselect.MQTTUploadFits with the real identity, so a layout or free-space
// problem reaches Choose as data and the upload is refused before anything is sent (D19).
func TestForUpdateFitsFromIdentity(t *testing.T) {
	d := model.Device{ID: 1, Identity: model.Identity{Family: model.ChipESP32, Version: "16.0.0", Variant: "tasmota", FreeKB: 2000}}
	s := newFacts([]model.Device{d}, fakeFactsHealth{}, nil)
	f, err := s.ForUpdate(context.Background(), 1, UpdateRequest{Delivery: model.DeliveryPush, AllowMQTTUpload: true, ImageSize: 1 << 20,
		UpLayout: fwselect.UpLayoutUnknown, HTTPPush: transport.PushHTTP, HTTPPushNote: "n"})
	if err != nil {
		t.Fatal(err)
	}
	r := f.Request
	if !r.MQTTUploadFit.OK || r.MQTTUploadFit.NeedKB != 1024 || r.MQTTUploadFit.RoomKB != 2000-192 || r.Delivery != model.DeliveryPush || !r.AllowMQTTUpload || r.HTTPPush != transport.PushHTTP || r.HTTPPushNote != "n" {
		t.Errorf("request: %+v", r)
	}
	f, _ = s.ForUpdate(context.Background(), 1, UpdateRequest{ImageSize: 1 << 20, UpLayout: fwselect.UpLayoutSafeboot})
	if f.Request.MQTTUploadFit.OK || f.Request.MQTTUploadFit.Reason == "" {
		t.Errorf("safeboot layout must be refused with a reason: %+v", f.Request.MQTTUploadFit)
	}
	if _, err := s.ForUpdate(context.Background(), 9, UpdateRequest{}); err == nil {
		t.Error("unknown device must fail")
	}
}

// Why: broker mode sends MQTT_PASSWORD; with none configured a transfer would carry an empty
// password, so Facts must mark it unusable and Choose must say why.
func TestFactsBrokerModeWithoutBrokerPassword(t *testing.T) {
	d := model.Device{ID: 1, Topic: "t", MQTT: model.MQTTOurs, MQTTPasswordMode: model.MQTTPasswordBroker,
		GroupTopic: "g", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow, HTTPPassword: ""}
	s := newFacts([]model.Device{d}, fakeFactsHealth{1: {LWT: "Online"}}, fakeMemory{transport.HTTPFailUnreachable, factsNow.Add(-time.Hour), true})
	f, _ := s.Facts(context.Background(), 1)
	if f.Password.Unusable != "" {
		t.Fatalf("with a broker password: %+v", f.Password)
	}
	if p := transport.Choose(f); p.Backup != transport.MQTT {
		t.Fatalf("backup = %s", p.Backup)
	}
	s.BrokerPassword = func() string { return "" }
	f, _ = s.Facts(context.Background(), 1)
	p := transport.Choose(f)
	if p.Backup != transport.None || p.Commands != transport.MQTT {
		t.Fatalf("backup=%s commands=%s", p.Backup, p.Commands)
	}
	if got := p.Reason(transport.ActBackup); !contains(got, "TasmoFleet has no broker password configured") {
		t.Errorf("reason = %q", got)
	}
	d.MQTTPasswordMode = model.MQTTPasswordOwn // own mode does not depend on the broker password
	f, _ = newFacts([]model.Device{d}, fakeFactsHealth{}, nil).Facts(context.Background(), 1)
	s2 := newFacts([]model.Device{d}, fakeFactsHealth{}, nil)
	s2.BrokerPassword = func() string { return "" }
	if f, _ = s2.Facts(context.Background(), 1); f.Password.Unusable != "" {
		t.Errorf("own mode: %+v", f.Password)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// Why (review M3, 7): devices whose GroupTopic was never read are counted (HTTP-only ones are not),
// and the bus's real command prefix is what stems are expanded with.
func TestFactsOthersGroupUnreadAndPrefix(t *testing.T) {
	devs := []model.Device{
		{ID: 1, Topic: "a", GroupTopic: "g", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow},
		{ID: 2, Topic: "b"},                  // never read
		{ID: 3, Topic: "c", GroupTopic: "g"}, // not stamped
		{ID: 4, Topic: "d", GroupTopic: "g", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}, // read
		{ID: 5}, // HTTP only
	}
	f, err := newFacts(devs, fakeFactsHealth{}, nil).Facts(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.MQTT.OthersGroupUnread) != 2 {
		t.Errorf("unread = %d", len(f.MQTT.OthersGroupUnread))
	}
	// B's stem is "cmd/a/b/<prefix>": below A's stem only when the bus's prefix is "cmd".
	devs = []model.Device{{ID: 1, Topic: "a"}, {ID: 2, Topic: "b", FullTopic: "cmd/a/%topic%"}}
	s := newFacts(devs, fakeFactsHealth{}, nil)
	if f, _ := s.Facts(context.Background(), 1); !f.MQTT.TopicExclusive {
		t.Error("default prefix cmnd: stems cmnd/a and cmd/a/b/cmnd are apart")
	}
	s.CommandPrefix = func() string { return "cmd" }
	if f, _ := s.Facts(context.Background(), 1); f.MQTT.TopicExclusive {
		t.Error("prefix cmd: stem cmd/a is a level prefix of cmd/a/b/cmd")
	}
}

// Why (security scan, sibling-gate parity): another device's GroupTopic is trusted under the same rule
// as the device's own: stamped and not older than that device's last probe. A stale foreign value
// (a probe since had no GroupTopic) must count as unread, or a write could go to a topic that device
// shares.
func TestOthersGroupUnreadUsesTheOwnFreshnessRule(t *testing.T) {
	t0 := factsNow
	me := model.Device{ID: 1, Topic: "a", GroupTopic: "tasmotas", GroupTopicReadAt: t0, MoreGroupTopicsReadAt: t0}
	for _, tc := range []struct {
		name  string
		other model.Device
		want  int
	}{
		{"fresh", model.Device{ID: 2, Topic: "b", GroupTopic: "tasmotas", GroupTopicReadAt: t0, MoreGroupTopicsReadAt: t0}, 0},
		{"never stamped", model.Device{ID: 2, Topic: "b", GroupTopic: "tasmotas"}, 1},
		{"empty", model.Device{ID: 2, Topic: "b", GroupTopicReadAt: t0, MoreGroupTopicsReadAt: t0}, 1},
		{"older than its last Status 1", model.Device{ID: 2, Topic: "b", GroupTopic: "tasmotas", GroupTopicReadAt: t0.Add(-time.Hour), MoreGroupTopicsReadAt: t0.Add(-time.Hour), OTAURLReadAt: t0}, 1},
		{"older than its identity detection", model.Device{ID: 2, Topic: "b", GroupTopic: "tasmotas", GroupTopicReadAt: t0.Add(-time.Hour), MoreGroupTopicsReadAt: t0.Add(-time.Hour), Identity: model.Identity{DetectedAt: t0}}, 1},
		{"no topic: not in play", model.Device{ID: 2, GroupTopicReadAt: t0.Add(-time.Hour), MoreGroupTopicsReadAt: t0.Add(-time.Hour), OTAURLReadAt: t0}, 0},
	} {
		f, err := newFacts([]model.Device{me, tc.other}, nil, nil).Facts(t.Context(), 1)
		if err != nil || len(f.MQTT.OthersGroupUnread) != tc.want {
			t.Errorf("%s: unread = %d, want %d (%v)", tc.name, len(f.MQTT.OthersGroupUnread), tc.want, err)
		}
	}
}

// Why: a device whose last will says Offline cannot receive a command (ours are never retained), so one
// dead device must not block MQTT writes for the fleet. An unknown will still counts, and the dead
// device's topic still collides in TopicExclusive.
func TestOthersGroupUnreadSkipsBrokerConfirmedOfflineDevices(t *testing.T) {
	me := model.Device{ID: 1, Topic: "a", GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	other := model.Device{ID: 2, Topic: "b", GroupTopic: "a"} // unread (never stamped) and its group is a's topic
	for _, tc := range []struct {
		lwt  string
		want int
	}{{"Offline", 0}, {"", 1}, {"Online", 1}} {
		f, err := newFacts([]model.Device{me, other}, fakeFactsHealth{2: {LWT: tc.lwt}}, nil).Facts(t.Context(), 1)
		if err != nil || len(f.MQTT.OthersGroupUnread) != tc.want {
			t.Errorf("LWT %q: unread = %d, want %d (%v)", tc.lwt, len(f.MQTT.OthersGroupUnread), tc.want, err)
		}
		if f.MQTT.TopicExclusive {
			t.Errorf("LWT %q: the offline device's GroupTopic is a's topic; exclusivity must stay false", tc.lwt)
		}
	}
}

// Why (#812, the issue's acceptance test): one device whose GroupTopic cannot be read held back the writes of the whole
// fleet. A device that is provably not on TasmoFleet's broker (Status 6 put it on another broker, and nothing from its
// topic was ever heard on ours although its last will would be) cannot receive a message published there, whatever
// its GroupTopic is, so it must not hold back another device: that device changes over MQTT first.
func TestAnUnreadGroupTopicOffOurBrokerDoesNotHoldBackOtherDevices(t *testing.T) {
	d := model.Device{ID: 1, Name: "desk", Topic: "a", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	x := model.Device{ID: 2, Name: "garage", Topic: "b", MQTT: model.MQTTOtherBroker} // GroupTopic never read
	f, err := newFacts([]model.Device{d, x}, fakeFactsHealth{1: {LWT: "Online"}}, nil).Facts(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.MQTT.OthersGroupUnread) != 0 {
		t.Errorf("held back by %v, want nobody: garage is not on our broker", f.MQTT.OthersGroupUnread)
	}
	if p := transport.Choose(f); p.Writes != transport.MQTT {
		t.Errorf("writes = %s (%s), want MQTT", p.Writes, p.Reason(transport.ActWrites))
	}
}

// Why (#812): the exemption of an unread device rests on two facts that each rule out that it is on our broker; every
// row where one of them is missing or cannot be trusted must keep holding back the others (the strict rule: never
// publish where two devices could act on it). Its GroupTopic could be anything, so no row may depend on it.
func TestOnlyADeviceProvablyOffOurBrokerIsExemptFromTheUnreadGroupTopicRule(t *testing.T) {
	d := model.Device{ID: 1, Name: "desk", Topic: "a", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	heard := factsNow.Add(-time.Minute)
	// ours is a device Status 6 put on our broker, configured for the broker host 192.168.1.5:1883.
	ours := model.Device{ID: 3, Name: "porch", Topic: "c", MQTT: model.MQTTOurs, MQTTHost: "192.168.1.5", MQTTPort: 1883,
		GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	oursTLS := ours
	oursTLS.MQTTPort = 8883
	alias := func(host string, port int) bool { return host == "192.168.1.5" && port == 1883 }
	for _, tc := range []struct {
		name   string
		x      model.Device
		h      model.Health
		others []model.Device
		same   func(host string, port int) bool // liveBroker.Same; nil: none
		want   []string
	}{
		{"other broker, never heard: exempt", model.Device{MQTT: model.MQTTOtherBroker}, model.Health{}, nil, nil, nil},
		{"no MQTT, never heard: exempt", model.Device{MQTT: model.MQTTNone}, model.Health{}, nil, nil, nil},
		{"last will Offline: exempt (as before)", model.Device{MQTT: model.MQTTUnknown}, model.Health{LWT: "Offline"}, nil, nil, nil},
		{"not probed yet: counted", model.Device{MQTT: model.MQTTUnknown}, model.Health{}, nil, nil, []string{"garage"}},
		{"ours, no will heard: counted", model.Device{MQTT: model.MQTTOurs}, model.Health{}, nil, nil, []string{"garage"}},
		// Status 6 is compared without broker aliases (#597) and can be stale: a will heard on our broker wins.
		{"other broker, will Online heard: counted", model.Device{MQTT: model.MQTTOtherBroker}, model.Health{LWT: "Online"}, nil, nil, []string{"garage"}},
		{"no MQTT, telemetry heard without a will: counted", model.Device{MQTT: model.MQTTNone}, model.Health{SeenMQTT: heard}, nil, nil, []string{"garage"}},
		// Its will would not be heard: the bus decodes only topics under MQTT_FULLTOPIC with a one-level topic.
		{"other broker, FullTopic not ours: counted", model.Device{MQTT: model.MQTTOtherBroker, FullTopic: "site/%prefix%/%topic%/"}, model.Health{}, nil, nil, []string{"garage"}},
		{"other broker, topic with a slash: counted", model.Device{MQTT: model.MQTTOtherBroker, Topic: "b/c"}, model.Health{}, nil, nil, []string{"garage"}},
		// The health tracker files a topic's will under one of the devices that share the topic.
		{"other broker, its topic heard under another device: counted", model.Device{MQTT: model.MQTTOtherBroker}, model.Health{},
			[]model.Device{{ID: 3, Name: "twin", Topic: "b", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}}, nil, []string{"garage"}},
		// Status 6 is classified without broker aliases (#597): a device configured with the broker host's LAN address is
		// stored as "other" while it is on our broker. Evidence TasmoFleet already holds that its broker is ours wins
		// over "never heard", which may only mean its will goes to a telemetry prefix the bus does not decode.
		{"other broker, the host:port of a device stored as ours: counted",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5", MQTTPort: 1883}, model.Health{}, []model.Device{ours}, nil, []string{"garage"}},
		{"other broker, the same host with the default port: counted",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5"}, model.Health{}, []model.Device{ours}, nil, []string{"garage"}},
		{"no MQTT, the host:port of a device stored as ours: counted",
			model.Device{MQTT: model.MQTTNone, MQTTHost: "192.168.1.5", MQTTPort: 1883}, model.Health{}, []model.Device{ours}, nil, []string{"garage"}},
		// 1883 and 8883 of one host are the plain and the TLS listener of one broker (#1634), the same rule the matcher
		// applies to MQTT_URL: a device on the other listener of a broker a device stored as ours names is on our
		// broker, and exempting it would let a write for D reach it through its unread GroupTopic. Other ports stay exact.
		{"other broker, the TLS listener of the host of a device stored as ours: counted",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5", MQTTPort: 8883}, model.Health{}, []model.Device{ours}, nil, []string{"garage"}},
		{"other broker on the default port, a device stored as ours on the TLS listener: counted",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5"}, model.Health{}, []model.Device{oursTLS}, nil, []string{"garage"}},
		{"other broker, another port of the host of a device stored as ours: exempt",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5", MQTTPort: 1884}, model.Health{}, []model.Device{ours}, nil, nil},
		{"other broker, a host no device stored as ours has: exempt",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "10.0.0.9", MQTTPort: 1883}, model.Health{}, []model.Device{ours}, nil, nil},
		{"other broker, its host an alias of our broker: counted",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "192.168.1.5", MQTTPort: 1883}, model.Health{}, nil, alias, []string{"garage"}},
		{"other broker, its host not an alias of our broker: exempt",
			model.Device{MQTT: model.MQTTOtherBroker, MQTTHost: "10.0.0.9", MQTTPort: 1883}, model.Health{}, nil, alias, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := tc.x
			x.ID, x.Name = 2, "garage"
			if x.Topic == "" {
				x.Topic = "b"
			}
			h := fakeFactsHealth{1: {LWT: "Online"}, 2: tc.h, 3: {LWT: "Online"}}
			facts := newFacts(append([]model.Device{d, x}, tc.others...), h, nil)
			facts.BrokerSame = tc.same
			f, err := facts.Facts(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.MQTT.OthersGroupUnread, tc.want) {
				t.Errorf("held back by %v, want %v", f.MQTT.OthersGroupUnread, tc.want)
			}
		})
	}
}

// Why (#812, review): "nothing heard from its topic" proves a device is off our broker only once the broker has had time
// to replay the retained wills to the bus. The health tracker is empty at every start, and after a reconnect or a broker
// switch it has not yet seen the new connection's replay; a device that moved to our broker meanwhile, whose unread
// GroupTopic equals D's topic, would run a write meant for D. Until the subscriptions have been in place for the grace
// time, the device must hold D back (fail closed), and so must a bus that is not subscribed or cannot say since when.
func TestNothingHeardCountsOnlyAfterTheBrokerHadTimeToReplayTheWills(t *testing.T) {
	d := model.Device{ID: 1, Name: "desk", Topic: "a", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	x := model.Device{ID: 2, Name: "garage", Topic: "b", MQTT: model.MQTTOtherBroker} // GroupTopic never read
	for _, tc := range []struct {
		name  string
		since func() time.Time // TransportFacts.BusConnectedSince
		want  []string
	}{
		{"subscribed a second ago (start, reconnect, broker switch): counted", func() time.Time { return factsNow.Add(-time.Second) }, []string{"garage"}},
		{"subscribed ten minutes ago: exempt", func() time.Time { return factsNow.Add(-10 * time.Minute) }, nil},
		{"not subscribed (zero time): counted", func() time.Time { return time.Time{} }, []string{"garage"}},
		{"the bus cannot say (nil): counted", nil, []string{"garage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := newFacts([]model.Device{d, x}, fakeFactsHealth{1: {LWT: "Online"}}, nil)
			facts.BusConnectedSince = tc.since
			f, err := facts.Facts(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.MQTT.OthersGroupUnread, tc.want) {
				t.Errorf("held back by %v, want %v", f.MQTT.OthersGroupUnread, tc.want)
			}
			if p := transport.Choose(f); tc.want != nil && p.Writes == transport.MQTT {
				t.Errorf("writes = MQTT while garage may still be on our broker")
			}
		})
	}
}

// Why (#972): "nothing heard under its stored topic" does not prove a device is off our broker when the device moved to
// our broker and got a new topic at the same time (re-flashed or reconfigured during a migration): its will arrives
// under a topic no stored device has, nothing ties it to the stored device, and its unread GroupTopic could be D's
// topic. While anything that is not Offline was heard under such a topic, an unknown device is on our broker and could
// be any of the exempt ones, so none is exempt (fail closed). Wills under stored topics say nothing new, and an Offline
// one cannot receive a command (ours are never retained). A ledger that hit its cap may have missed such a topic.
func TestAWillHeardUnderATopicNoStoredDeviceHasEndsTheOffBrokerExemption(t *testing.T) {
	d := model.Device{ID: 1, Name: "desk", Topic: "a", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	x := model.Device{ID: 2, Name: "garage", Topic: "b", MQTT: model.MQTTOtherBroker} // GroupTopic never read, never heard as "b"
	porch := model.Device{ID: 3, Name: "porch", Topic: "c", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	for _, tc := range []struct {
		name  string
		wills mqttbus.Wills
		want  []string
	}{
		{"the garage came back on our broker under its new topic (Online will under an unknown topic): counted",
			mqttbus.Wills{Up: []string{"a", "c", "garage-new"}, Heard: true, Complete: true}, []string{"garage"}},
		{"Online wills only under stored topics: exempt",
			mqttbus.Wills{Up: []string{"a", "c"}, Heard: true, Complete: true}, nil},
		// The ledger reports only topics whose latest will is not Offline; Tasmota leaves a retained Offline on its old
		// topic at every topic change (#119), and an Offline device cannot receive a command.
		{"an unknown topic heard only with an Offline will (cannot receive a command): exempt",
			mqttbus.Wills{Up: []string{"a"}, Heard: true, Complete: true}, nil},
		{"the ledger overflowed and may have missed an unknown topic: counted",
			mqttbus.Wills{Up: []string{"a", "c"}, Heard: true, Complete: false}, []string{"garage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := newFacts([]model.Device{d, x, porch}, fakeFactsHealth{1: {LWT: "Online"}, 3: {LWT: "Online"}}, nil)
			facts.BusWills = func() mqttbus.Wills { return tc.wills }
			f, err := facts.Facts(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.MQTT.OthersGroupUnread, tc.want) {
				t.Errorf("held back by %v, want %v", f.MQTT.OthersGroupUnread, tc.want)
			}
			if p := transport.Choose(f); tc.want != nil && p.Writes == transport.MQTT {
				t.Errorf("writes = MQTT while garage may be on our broker under its new topic")
			}
		})
	}
}

// Why (#972): a broker ACL that lets TasmoFleet publish commands but not read the devices' topics makes every device look
// "never heard", although each listens on our broker and an unread GroupTopic could be D's topic. Silence proves
// something only when the bus has heard at least one will on its current connection (an Offline one too: a denial of
// reads lets no will of any kind through); a bus that heard none, or cannot say, exempts nobody.
func TestNoWillHeardOnOurBrokerEndsTheOffBrokerExemption(t *testing.T) {
	d := model.Device{ID: 1, Name: "desk", Topic: "a", MQTT: model.MQTTOurs, GroupTopic: "tasmotas", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	x := model.Device{ID: 2, Name: "garage", Topic: "b", MQTT: model.MQTTOtherBroker} // GroupTopic never read
	for _, tc := range []struct {
		name  string
		wills func() mqttbus.Wills // TransportFacts.BusWills
		want  []string
	}{
		{"nothing heard since the bus subscribed (reads denied): counted",
			func() mqttbus.Wills { return mqttbus.Wills{Complete: true} }, []string{"garage"}},
		{"the bus cannot say (nil): counted", nil, []string{"garage"}},
		{"only Offline wills heard, so reads work: exempt",
			func() mqttbus.Wills { return mqttbus.Wills{Heard: true, Complete: true} }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The desk's health has no will either: with reads denied the tracker hears nothing of it.
			facts := newFacts([]model.Device{d, x}, fakeFactsHealth{}, nil)
			facts.BusWills = tc.wills
			f, err := facts.Facts(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.MQTT.OthersGroupUnread, tc.want) {
				t.Errorf("held back by %v, want %v", f.MQTT.OthersGroupUnread, tc.want)
			}
		})
	}
}

// Why (#818): the router forgets an HTTP failure for routing after ten minutes, but an answer from before that failure
// is not "Reachable" now: the tile showed it for the rest of the fifteen minutes after the answer. Measured by walking
// the clock after one failed attempt: no minute after the failure may read OK from an answer that came before it, and
// an answer that comes after it is believed at once. Unknown is routed like OK, so only the wording changes; the
// console now asks up front for a change that can cut the device off (reachedOnlyOverMQTT) in the minutes this covers,
// the stricter side.
func TestAnExpiredFailureNewerThanTheAnswerIsNotReachable(t *testing.T) {
	failedAt := factsNow
	answer := failedAt.Add(-3 * time.Minute) // the last poll, before the failed call
	now := failedAt
	mem := transport.NewMemory(transport.DefaultFailFor, func() time.Time { return now })
	mem.Fail(1, transport.HTTPFailUnreachable)
	dev := model.Device{ID: 1, Topic: "plug", MQTT: model.MQTTOurs}
	state := func(h model.Health) (transport.Facts, transport.HTTPState) {
		f := newFacts([]model.Device{dev}, fakeFactsHealth{1: h}, mem)
		f.Now = func() time.Time { return now }
		hs := f.HTTPState(1)
		facts, err := f.Facts(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		return facts, hs
	}
	routedAway := false
	for minute := 0; minute <= 40; minute++ {
		now = failedAt.Add(time.Duration(minute) * time.Minute)
		facts, hs := state(model.Health{SeenHTTP: answer, LWT: "Online", State: model.HealthOnline})
		if hs.State == transport.HTTPOK {
			t.Fatalf("%d min after a failed call, an answer from before it reads Reachable", minute)
		}
		if hs.State == transport.HTTPFailing {
			routedAway = true
		} else if minute < int(transport.DefaultFailFor/time.Minute) {
			t.Errorf("%d min: state %v, the routing window is still open", minute, hs.State)
		}
		if minute == 12 { // the window the memory has forgotten the failure, the old answer still inside 15 minutes
			if hs.State != transport.HTTPUnknown {
				t.Errorf("12 min: state %v, want unknown (not checked lately)", hs.State)
			}
			if !reachedOnlyOverMQTT(facts) && transport.MQTTBlocker(facts, false) == "" {
				t.Error("12 min: unknown HTTP and usable MQTT, the console must ask up front")
			}
		}
	}
	if !routedAway {
		t.Error("the routing window never opened")
	}
	// an answer after the failure ends it: believed at once, the memory is cleared by it in the router
	now = failedAt.Add(12 * time.Minute)
	if _, hs := state(model.Health{SeenHTTP: failedAt.Add(time.Minute), LWT: "Online"}); hs.State != transport.HTTPOK {
		t.Errorf("an answer after the failed call reads %v, want OK", hs.State)
	}
}

// Why (#609): a password learned from a backup is the device's truth, whatever it holds; one that the
// transfer command cannot carry must be shown as unusable before any transfer, so Choose sends the backup
// over HTTP with a sentence instead of choosing MQTT and failing late. The sentence never holds the value.
// The empty mode is a password like any other.
func TestALearnedPasswordTheCommandCannotCarryIsUnusable(t *testing.T) {
	d := model.Device{ID: 1, Topic: "t", MQTT: model.MQTTOurs, MQTTPasswordMode: model.MQTTPasswordOwn, MQTTPassword: `pa"ss`,
		GroupTopic: "g", GroupTopicReadAt: factsNow, MoreGroupTopicsReadAt: factsNow}
	f, _ := newFacts([]model.Device{d}, fakeFactsHealth{1: {LWT: "Online"}}, nil).Facts(context.Background(), 1)
	if f.Password.Unusable == "" || strings.Contains(f.Password.Unusable, `pa"ss`) {
		t.Fatalf("unusable = %q", f.Password.Unusable)
	}
	if p := transport.Choose(f); p.Backup != transport.HTTP || !contains(p.Reason(transport.ActBackup), "cannot be sent") {
		t.Fatalf("backup = %s, %q", p.Backup, p.Reason(transport.ActBackup))
	}
	d.MQTTPasswordMode, d.MQTTPassword = model.MQTTPasswordEmpty, ""
	f, _ = newFacts([]model.Device{d}, fakeFactsHealth{1: {LWT: "Online"}}, nil).Facts(context.Background(), 1)
	if p := transport.Choose(f); f.Password.Unusable != "" || p.Backup != transport.MQTT {
		t.Fatalf("empty mode: %+v, backup %s (%q)", f.Password, p.Backup, p.Reason(transport.ActBackup))
	}
}
