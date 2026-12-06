package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/metrics"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

type memSettings struct {
	mu   sync.Mutex
	rows map[string]store.SystemSetting
}

func (m *memSettings) LoadSystemSettings(context.Context) (map[string]store.SystemSetting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]store.SystemSetting{}
	for k, v := range m.rows {
		out[k] = v
	}
	return out, nil
}

func (m *memSettings) SaveSystemSettings(_ context.Context, actor string, ch []store.SystemSettingChange) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range ch {
		if c.Delete {
			delete(m.rows, c.Key)
		} else {
			m.rows[c.Key] = store.SystemSetting{Key: c.Key, Value: c.Value, UpdatedBy: actor}
		}
	}
	return nil
}

type nopAudit struct{}

func (nopAudit) Record(context.Context, model.AuditEvent) {}

func liveRuntime(t *testing.T) *runtime {
	t.Helper()
	cfg, err := config.Load([]string{
		"TASMOFLEET_DATA_DIR=/nonexistent-tasmofleet-test", "TASMOFLEET_CONFIG_FILE=/dev/null", "TASMOFLEET_AUTH_MODE=header",
		"TASMOFLEET_TRUSTED_PROXIES=172.31.12.20/32", "TASMOFLEET_OPERATOR_GROUPS=ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	sys, err := sysconfig.New(context.Background(), sysconfig.Options{Base: cfg, Store: &memSettings{rows: map[string]store.SystemSetting{}}, Audit: nopAudit{}})
	if err != nil {
		t.Fatal(err)
	}
	return &runtime{svc: &Services{Sys: sys}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// Why: a schedule that is switched on or changed on the settings page must
// start working at once, and switching it off must stop it, without a restart.
func TestScheduleFollowsTheSettingsPageLive(t *testing.T) {
	a := liveRuntime(t)
	var every atomic.Int64 // 0 = off
	var runs atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		a.everyLive(ctx, func() time.Duration { return time.Duration(every.Load()) }, []string{"POLICY_LIVE_INTERVAL"}, false, func(context.Context) { runs.Add(1) })
		close(done)
	}()
	apply := func(v string) {
		t.Helper()
		if _, err := a.svc.Sys.Apply(ctx, sysconfig.Request{Actor: "a", Values: map[string]string{"POLICY_LIVE_INTERVAL": v}}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(60 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("a schedule that is off must not run")
	}
	every.Store(int64(20 * time.Millisecond))
	apply("2h") // the page saved a new interval
	waitFor(t, func() bool { return runs.Load() >= 3 }, "the schedule must start and tick after the change")
	every.Store(0)
	apply("0s")
	time.Sleep(40 * time.Millisecond)
	n := runs.Load()
	time.Sleep(80 * time.Millisecond)
	if runs.Load() != n {
		t.Fatal("a schedule switched off must stop")
	}
	cancel()
	<-done
}

func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

// Why (review F4): the connection test must not reach the host itself, the
// cloud metadata service or NAT64 aliases of it, but a broker on the LAN or on
// the internet is fine.
func TestBrokerAddressRule(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "64:ff9b::a9fe:a9fe", "::10.0.0.1", "0.0.0.0", "224.0.0.1"} {
		if brokerAddrAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("%s must be refused", ip)
		}
	}
	for _, ip := range []string{"172.31.13.5", "10.1.2.3", "203.0.113.9", "2001:db8::1"} {
		if !brokerAddrAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("%s must be allowed", ip)
		}
	}
}

// Why: the MQTT broker can be changed on the settings page while the server runs:
// consumers (health, discovery, console) keep one subscription and must follow.
func TestMQTTFollowsTheSettingsPageLive(t *testing.T) {
	br, err := simulator.StartBroker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = br.Close() })
	a := liveRuntime(t)
	a.bgContext = t.Context()
	a.svc.Std = metrics.NewStandard(metrics.NewRegistry(), "test", false)
	a.mqttKnown = newKnownIndex()
	a.sw = mqttbus.NewSwitch()
	a.bus = a.sw
	a.broker = newBrokerWatch(a.sw, nil)
	a.connectMQTT(t.Context(), a.svc.Sys.Snapshot())
	if a.sw.Enabled() {
		t.Fatal("no broker configured: MQTT is off")
	}
	a.followMQTT(t.Context())
	if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "t", Values: map[string]string{"MQTT_URL": br.URL()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return a.sw.Enabled() && a.sw.Connected() }, "the new broker must be connected without a restart")
	if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "t", Values: map[string]string{"MQTT_URL": ""}}); err != nil {
		t.Fatal(err)
	}
	if a.sw.Enabled() || a.sw.Connected() {
		t.Fatal("an empty URL turns MQTT off")
	}
}

// Why: the always-blocked ranges stay blocked whatever the configuration says; the
// live broker connection may reach loopback (same host) but never the metadata
// service or link-local space.
func TestRuntimeBrokerAddressRule(t *testing.T) {
	for _, ip := range []string{"169.254.169.254", "fe80::1", "64:ff9b::a9fe:a9fe", "::10.0.0.1", "0.0.0.0", "224.0.0.1"} {
		if runtimeBrokerAddrAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("%s must be refused", ip)
		}
	}
	for _, ip := range []string{"127.0.0.1", "::1", "172.31.12.11", "203.0.113.9"} {
		if !runtimeBrokerAddrAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("%s must be allowed", ip)
		}
	}
}

// Why: the setup suggests the networks the container itself sits in, and Finish scans what is
// ticked. A suggestion the scan refuses (above /22) would be a trap: a container on the default
// Docker bridge (172.17.0.2/16) must not be offered the bridge, which holds no devices. Only
// private IPv4 subnets that one scan accepts qualify.
func TestPrivateSubnetsSuggestion(t *testing.T) {
	mk := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	pfx := func(ss ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		addrs []net.Addr
		want  []netip.Prefix
	}{
		{"private /24, duplicates, and everything that never qualifies", []net.Addr{mk("172.31.12.61/24"), mk("127.0.0.1/8"), mk("169.254.3.4/16"), mk("203.0.113.9/24"), mk("fd00::5/64"),
			mk("172.31.12.99/24"), &net.UnixAddr{Name: "x", Net: "unix"}}, pfx("172.31.12.0/24")},
		{"a /8 interface gets no suggestion", []net.Addr{mk("10.1.2.3/8")}, nil},
		{"a /16 interface gets no suggestion", []net.Addr{mk("10.1.2.3/16")}, nil},
		{"the default Docker bridge is not suggested, the LAN is", []net.Addr{mk("172.17.0.2/16"), mk("192.168.1.5/24")}, pfx("192.168.1.0/24")},
		{"a /22 is the largest suggestion", []net.Addr{mk("172.31.12.5/22"), mk("172.31.8.5/21")}, pfx("172.31.12.0/22")},
		{"a custom address pool of /24 is still suggested", []net.Addr{mk("172.30.0.2/24")}, pfx("172.30.0.0/24")},
	} {
		if got := privateSubnets(tc.addrs); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Why (#896): BUILDER_URL and BUILDER_TOKEN apply live. Saving them on the settings page must turn the running
// builder service on, and clearing them must turn it off at once (no request leaves after that), without a restart.
func TestBuilderFollowsTheSettingsPageLive(t *testing.T) {
	a := liveRuntime(t)
	a.builder = builder.New(builder.Options{})
	t.Cleanup(a.builder.Close)
	a.svc.Sys.Subscribe(a.applyLiveSettings)
	apply := func(v map[string]string, clear ...string) {
		t.Helper()
		if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "a", Values: v, Clear: clear, StepUp: sysconfig.StepUp{Done: true, Possible: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if a.builder.Enabled() {
		t.Fatal("the builder is on by default")
	}
	apply(map[string]string{"BUILDER_URL": "http://builder:8095", "BUILDER_TOKEN": "0123456789abcdef0123456789abcdef"})
	if !a.builder.Enabled() {
		t.Fatal("saving the address and the token did not turn the builder on")
	}
	apply(map[string]string{"BUILDER_URL": ""}, "BUILDER_TOKEN")
	if a.builder.Enabled() {
		t.Fatal("clearing the address left the builder on")
	}
}

// Why (#856): a broker with the admin's own CA must become reachable the moment the CA is saved on the settings
// page, without a restart, and until then the Broker card must be able to say why it is not (the certificate is not
// trusted), not "unreachable". The test runs the production reconnect (followMQTT), a real TLS broker on loopback
// and a real saved setting.
func TestSavedCAConnectsAPrivateTLSBrokerWithoutARestart(t *testing.T) {
	url, caPEM := capem.TLSBroker(t)
	a := liveRuntime(t)
	a.bgContext = t.Context()
	a.svc.Std = metrics.NewStandard(metrics.NewRegistry(), "test", false)
	a.mqttKnown = newKnownIndex()
	a.sw = mqttbus.NewSwitch()
	a.bus = a.sw
	a.broker = newBrokerWatch(a.sw, nil)
	t.Cleanup(func() { a.sw.Replace(nil, nil) }) // disconnect before the broker closes
	a.connectMQTT(t.Context(), a.svc.Sys.Snapshot())
	a.followMQTT(t.Context())
	if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "t", Values: map[string]string{"MQTT_URL": url}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return errors.Is(a.mqttConnectError(), mqttbus.ErrCertUntrusted) }, "the card must be able to name the untrusted certificate")
	if a.sw.Connected() {
		t.Fatal("a broker whose certificate nobody trusts must not connect")
	}
	if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "t", Values: map[string]string{"MQTT_CA": caPEM}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return a.sw.Connected() }, "the saved CA must connect the broker without a restart")
	if err := a.mqttConnectError(); err != nil {
		t.Fatalf("a connected broker has no cause, got %v", err)
	}
	if _, err := a.svc.Sys.Apply(t.Context(), sysconfig.Request{Actor: "t", Values: map[string]string{"MQTT_URL": ""}}); err != nil {
		t.Fatal(err)
	}
	if err := a.mqttConnectError(); err != nil {
		t.Fatalf("with MQTT off there is no cause, got %v", err)
	}
}
