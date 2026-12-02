package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// macHost is the host at a stored device's address, as the raw HTTP client reaches it: it reports mac in Status 5 (an
// answer without a MAC when mac is empty, Unknown when unknown is set) and answers every other command. When password
// is set it refuses every request without credentials with a 401; credsTimeout makes the request with credentials time
// out. It records every command with whether its target carried the stored web credentials.
type macHost struct {
	mac, password string
	unknown       bool
	down          bool // nothing answers at the address: every request is refused before it is sent
	credsTimeout  bool
	wrongPassword bool // the stored password is not this host's: a 401 to the credentials too

	mu    sync.Mutex
	calls []hostCall
}

type hostCall struct {
	cmnd  string
	creds bool
}

func (h *macHost) Command(_ context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, hostCall{cmnd: c, creds: t.HasCredentials()})
	switch {
	case h.down:
		return nil, tasmota.ErrUnreachable
	case h.password != "" && !t.HasCredentials():
		return nil, tasmota.ErrAuth
	case h.wrongPassword:
		return nil, tasmota.ErrAuth
	case h.credsTimeout && t.HasCredentials():
		return nil, tasmota.ErrTimeout
	case c != "Status 5":
		return json.RawMessage(`{"Done":"yes"}`), nil
	case h.unknown:
		return nil, tasmota.ErrUnknownCommand
	case h.mac == "":
		return json.RawMessage(`{"StatusNET":{"Hostname":"plug"}}`), nil
	}
	return json.RawMessage(`{"StatusNET":{"Mac":"` + h.mac + `"}}`), nil
}
func (h *macHost) DownloadConfig(context.Context, tasmota.Target) ([]byte, error) { return nil, nil }
func (h *macHost) RootPage(context.Context, tasmota.Target) (tasmota.RootInfo, error) {
	return tasmota.RootInfo{}, nil
}

func (h *macHost) log() []hostCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hostCall(nil), h.calls...)
}

func (h *macHost) cmnds() []string {
	var out []string
	for _, c := range h.log() {
		out = append(out, c.cmnd)
	}
	return out
}

// storedDevices is an inventory that returns its device as stored, MAC and all (fakeDevices fills in a MAC).
type storedDevices struct{ d model.Device }

func (s storedDevices) GetDevice(context.Context, model.DeviceID) (model.Device, error) {
	return s.d, nil
}

const storedPlugMAC = "a4:cf:12:34:56:78"

// storedPlug is a device on full firmware with its MAC stored, a web password, and no MQTT: its writes go over HTTP.
func storedPlug() model.Device {
	return model.Device{ID: 7, Name: "plug", Address: "192.0.2.7", MAC: storedPlugMAC, MACs: []string{storedPlugMAC},
		HTTPUser: "admin", HTTPPassword: "stored-pw", Identity: model.Identity{Variant: "tasmota"}}
}

func httpRouter(h tasmota.Client, d model.Device) *Router {
	return NewRouter(Options{HTTP: h, Devices: storedDevices{d}})
}

// Why (#1395): a write over HTTP goes to whatever host holds the stored address now (a DHCP lease handed on, any host
// on the network). Before #1395 the router sent it there unchecked: a Settings value such as an MQTT password, a
// console command or a Make compliant chunk reached a host that is not the device, and so did the device's web password
// with it. Now the host must report one of the stored MACs in Status 5 first. A foreign MAC, an answer without a MAC
// (also Unknown, the answer of a firmware that cannot report it), a device stored without a MAC and a target that is
// no longer the stored device's all refuse the write before any of it is sent, with a sentence for the person. A host
// that asks for no password never sees the stored one (#1409's order).
func TestAWriteOverHTTPIsRefusedUnlessTheHostShowsItIsTheDevice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		host   *macHost
		device func(*model.Device)
		target func(model.Device) tasmota.Target
		asked  []string // what the host received: never the write
		why    string
	}{
		{"another MAC at the address", &macHost{mac: "DE:AD:BE:EF:00:01"}, nil, nil, []string{"Status 5"}, "it reports another MAC address; if the address now belongs to another device, correct it on the Edit page; if the device was replaced, use Replace device"},
		{"an answer without a MAC", &macHost{}, nil, nil, []string{"Status 5"}, "it did not report a MAC address; if it now runs minimal or safeboot firmware, a firmware update reaches it"},
		{"Unknown: firmware that cannot report its MAC", &macHost{unknown: true}, nil, nil, []string{"Status 5"}, "it did not report a MAC address; if it now runs minimal or safeboot firmware, a firmware update reaches it"},
		{"no MAC stored", &macHost{mac: storedPlugMAC}, func(d *model.Device) { d.MAC, d.MACs = "", nil }, nil, nil,
			"no MAC address is stored for it; Refresh identity on its page stores it"},
		{"the target carries a login the device no longer has", &macHost{mac: storedPlugMAC}, nil,
			func(d model.Device) tasmota.Target { d.HTTPPassword = "old-pw"; return tasmota.TargetFor(d) }, nil,
			"its address or web login changed while the command was prepared; try again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := storedPlug()
			if tc.device != nil {
				tc.device(&d)
			}
			tg := tasmota.TargetFor(d)
			if tc.target != nil {
				tg = tc.target(d)
			}
			r := httpRouter(tc.host, d)
			ctx, tr := WithTrace(t.Context())
			_, err := r.Command(ctx, tg, "MqttPassword new-secret")
			var refused *WriteRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("err=%v, want the write refused", err)
			}
			want := "Not sent: the device at 192.0.2.7 could not be shown to be plug (" + tc.why + ")"
			if refused.UserReason() != want || !strings.HasPrefix(err.Error(), "not sent: ") {
				t.Errorf("reason %q, want %q (error %q)", refused.UserReason(), want, err)
			}
			if strings.Contains(err.Error(), "stored-pw") || strings.Contains(strings.ToLower(err.Error()), "de:ad") {
				t.Errorf("the error carries the password or the foreign MAC: %q", err)
			}
			if tasmota.NotSent(err) {
				t.Error("a refusal must not count as an HTTP failure that MQTT may carry instead")
			}
			if got := tc.host.cmnds(); strings.Join(got, "|") != strings.Join(tc.asked, "|") {
				t.Errorf("the host received %v, want %v", got, tc.asked)
			}
			for _, c := range tc.host.log() {
				if c.creds {
					t.Errorf("the host received the stored credentials with %q although it asked for none", c.cmnd)
				}
			}
			if tr.Via() != "none" {
				t.Errorf("via %q: the audit must not say HTTP carried a write that was refused", tr.Via())
			}
		})
	}
}

// Why (#1395): the check must not stop the stored device. Its MAC is compared whatever notation the inventory and the
// device use (model.Device.HasMAC compares the stored colon notation and would never match the normalised answer),
// and any of its MACs counts (an Ethernet device reports its Ethernet MAC). A device with a web password answers the
// credential-free question with a 401; only then do the credentials go, and the write follows with them.
func TestTheStoredDeviceStillGetsItsWriteOverHTTP(t *testing.T) {
	for _, tc := range []struct {
		name   string
		host   *macHost
		device func(*model.Device)
		calls  []hostCall
	}{
		{"same MAC in upper case", &macHost{mac: strings.ToUpper(storedPlugMAC)}, nil,
			[]hostCall{{"Status 5", false}, {"Power1 ON", true}}},
		{"stored without separators", &macHost{mac: storedPlugMAC}, func(d *model.Device) { d.MAC, d.MACs = "a4cf12345678", nil },
			[]hostCall{{"Status 5", false}, {"Power1 ON", true}}},
		{"the Ethernet MAC of the MAC set", &macHost{mac: "A4:CF:12:34:56:7B"}, func(d *model.Device) { d.MACs = append(d.MACs, "a4:cf:12:34:56:7b") },
			[]hostCall{{"Status 5", false}, {"Power1 ON", true}}},
		{"a device that asks for its password", &macHost{mac: storedPlugMAC, password: "stored-pw"}, nil,
			[]hostCall{{"Status 5", false}, {"Status 5", true}, {"Power1 ON", true}}},
		{"only the MAC set is stored", &macHost{mac: storedPlugMAC}, func(d *model.Device) { d.MAC = "" },
			[]hostCall{{"Status 5", false}, {"Power1 ON", true}}},
		{"a device without a password", &macHost{mac: storedPlugMAC}, func(d *model.Device) { d.HTTPUser, d.HTTPPassword = "", "" },
			[]hostCall{{"Status 5", false}, {"Power1 ON", false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := storedPlug()
			if tc.device != nil {
				tc.device(&d)
			}
			r := httpRouter(tc.host, d)
			ctx, tr := WithTrace(t.Context())
			if _, err := r.Command(ctx, tasmota.TargetFor(d), "Power1 ON"); err != nil || tr.Via() != "http" {
				t.Fatalf("err=%v via=%s, want the write sent over HTTP", err, tr.Via())
			}
			if got := tc.host.log(); len(got) != len(tc.calls) || !equalCalls(got, tc.calls) {
				t.Errorf("the host received %+v, want %+v", got, tc.calls)
			}
		})
	}
}

func equalCalls(a, b []hostCall) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Why (#1395, plan-83): minimal and safeboot firmware answer Status 5 with Unknown, so such a device can never prove
// its MAC. It still has to get its recovery commands (Restart into normal firmware, the second step of the ESP8266
// update, a SerialLog), which are its whole command table: those go without the question, one command at a time.
// Anything else is refused with the reason: another command, a Backlog (also of recovery commands only, which could hide
// another command behind a Restart), and a line the shared command parser rejects (cmdpolicy, #1452 F5), where a
// newline, a tab or a look-alike separator would put a second command behind the first.
func TestADeviceOnLimitedFirmwareGetsOnlyItsRecoveryCommandsWithoutProof(t *testing.T) {
	for _, variant := range []string{"safeboot", "minimal"} {
		for _, tc := range []struct {
			cmd  string
			sent bool
		}{
			{"Restart 1", true},
			{"OtaUrl http://192.0.2.1/fw.bin.gz", true},
			{"Upgrade 1", true},
			{"SerialLog 2", true},
			{"restart 1", true},
			{"OtaUrl http://u:p@192.0.2.1/fw.bin.gz", true},
			{"Backlog Restart 1", false},
			{"Backlog Restart 1;", false},
			{"Backlog Restart 1; Upgrade 1", false},
			{"Backlog2 Restart 1", false},
			{"backlog2restart 1", false},
			{"Restart 1\nWebPassword x", false},
			{"Backlog Restart 1\nWebPassword x", false},
			{"Restart 1\uff1bWebPassword x", false}, // fullwidth semicolon
			{"Restart 1%3bWebPassword x", false},
			{"Restart\tWebPassword x", false},
			{"Restart=1", false},
			{"WebPassword x;Restart 1", false},
			{"", false},
			{";", false},
			{"Power1 ON", false},
			{"Backlog Restart 1; Power1 ON", false},
			{"Restart 1;Power1 ON", false},
			{"WebPassword new", false},
		} {
			t.Run(variant+"/"+tc.cmd, func(t *testing.T) {
				d := storedPlug()
				d.Identity.Variant = variant
				h := &macHost{unknown: true}
				_, err := httpRouter(h, d).Command(t.Context(), tasmota.TargetFor(d), tc.cmd)
				got := h.cmnds()
				if tc.sent {
					if err != nil || len(got) != 1 || got[0] != tc.cmd {
						t.Fatalf("err=%v, the host received %v: want %q alone, without a MAC check", err, got, tc.cmd)
					}
					return
				}
				var refused *WriteRefusedError
				if !errors.As(err, &refused) || len(got) != 0 || !strings.Contains(refused.UserReason(), "it runs "+variant+" firmware") {
					t.Fatalf("err=%v, the host received %v: want it refused with the reason and nothing sent", err, got)
				}
			})
		}
	}
}

// Why (#1452 F1): a device stored as minimal or safeboot firmware gets its recovery command without any proof that the
// host at its address is the device: the address may belong to another host by now (a DHCP lease handed on, a device
// flashed back outside TasmoFleet). Such a host must not receive the stored web user and password with it unless it
// asks for a password: the command goes without them first and with them only after a 401 from that host, which ran
// nothing. Sent with the credentials straight away, a host that asks for none collects them.
func TestARecoveryCommandWithoutProofCarriesNoPasswordToAHostThatAsksNone(t *testing.T) {
	for _, variant := range []string{"minimal", "safeboot"} {
		t.Run(variant, func(t *testing.T) {
			d := storedPlug() // web user and password stored
			d.Identity.Variant = variant
			foreign := &macHost{mac: "de:ad:be:ef:00:01"} // full firmware, another MAC, no password
			if _, err := httpRouter(foreign, d).Command(t.Context(), tasmota.TargetFor(d), "Restart 1"); err != nil {
				t.Fatalf("err=%v", err)
			}
			if got := foreign.log(); len(got) != 1 || got[0] != (hostCall{cmnd: "Restart 1"}) {
				t.Fatalf("a host that asks for no password received %+v: want Restart 1 alone, without the credentials", got)
			}
			device := &macHost{unknown: true, password: "stored-pw"}
			r := httpRouter(device, d)
			if _, err := r.Command(t.Context(), tasmota.TargetFor(d), "Restart 1"); err != nil {
				t.Fatalf("the device that asks for its password: err=%v", err)
			}
			if got := device.log(); len(got) != 2 || got[0] != (hostCall{cmnd: "Restart 1"}) || got[1] != (hostCall{cmnd: "Restart 1", creds: true}) {
				t.Fatalf("the device received %+v: want Restart 1 without the credentials, its 401, then with them", got)
			}
			if kind, _, ok := r.Memory().HTTPFailure(d.ID); ok {
				t.Fatalf("the memory holds %q after a 401 to a send without credentials", kind)
			}
		})
	}
}

// Why (#1452 F2): the update engine's own writes (OtaUrl, Upgrade 1) carry no MAC check, so nothing shows that the host
// at the address is the device either. They go without the stored web credentials first, like any unproven write: a
// host that asks for no password never receives them, and a device that asks for its password still gets the update.
func TestTheUpdateEnginesWritesCarryNoPasswordToAHostThatAsksNone(t *testing.T) {
	d := storedPlug()
	foreign := &macHost{mac: "de:ad:be:ef:00:01"}
	r := httpRouter(foreign, d)
	for _, c := range []string{"OtaUrl http://192.0.2.1/fw.bin.gz", "Upgrade 1"} {
		if _, err := r.Command(WithOTAEngine(t.Context()), tasmota.TargetFor(d), c); err != nil {
			t.Fatalf("%s: %v", c, err)
		}
	}
	if got := foreign.log(); len(got) != 2 || got[0].creds || got[1].creds {
		t.Fatalf("a host that asks for no password received %+v: want both writes without the credentials", got)
	}
	device := &macHost{unknown: true, password: "stored-pw"}
	if _, err := httpRouter(device, d).Command(WithOTAEngine(t.Context()), tasmota.TargetFor(d), "Upgrade 1"); err != nil {
		t.Fatalf("the device that asks for its password: %v", err)
	}
	if got := device.log(); len(got) != 2 || got[0].creds || !got[1].creds {
		t.Fatalf("the device received %+v: want Upgrade 1 without the credentials, its 401, then with them", got)
	}
}

// Why (#1395): the firmware update engine checks the device itself and fwselect.Guard runs right before its OtaUrl and
// Upgrade (safety rule 1). During the ESP8266 two-step update the device runs minimal firmware while the inventory still
// names the full one, so a MAC check would stop the update half way. Its writes carry the engine's mark and go without
// the question; the same write without the mark is checked.
func TestTheUpdateEnginesOwnWritesCarryNoMACCheck(t *testing.T) {
	d := storedPlug() // stored as full firmware
	h := &macHost{unknown: true}
	r := httpRouter(h, d)
	if _, err := r.Command(WithOTAEngine(t.Context()), tasmota.TargetFor(d), "OtaUrl http://192.0.2.1/fw.bin.gz"); err != nil {
		t.Fatalf("the engine's OtaUrl: %v", err)
	}
	if _, err := r.Command(WithOTAEngine(t.Context()), tasmota.TargetFor(d), "Upgrade 1"); err != nil {
		t.Fatalf("the engine's Upgrade 1: %v", err)
	}
	if got := h.cmnds(); strings.Join(got, "|") != "OtaUrl http://192.0.2.1/fw.bin.gz|Upgrade 1" {
		t.Fatalf("the host received %v, want the two writes alone", got)
	}
	if _, err := r.Command(t.Context(), tasmota.TargetFor(d), "OtaUrl http://192.0.2.1/fw.bin.gz"); !errors.As(err, new(*WriteRefusedError)) {
		t.Fatalf("an OtaUrl without the engine's mark: err=%v, want the MAC check", err)
	}
}

// Why (#1395, plan-83 risks): the update engine's mark lets a write go over HTTP without the MAC check. Set anywhere a
// person's request reaches (a web handler, the console, a bulk command), it would turn the check off for whatever that
// request sends. Only the app's wrapper of the engine's device access may set it.
func TestOnlyTheUpdateEnginesWrapperSetsItsMark(t *testing.T) {
	allowed := map[string]bool{"internal/app/writersforget.go": true, "internal/transport/writecheck.go": true}
	err := filepath.WalkDir("../../internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.ToSlash(path), "../../")
		if strings.Contains(string(src), "WithOTAEngine(") && !allowed[rel] {
			t.Errorf("%s sets the update engine's mark", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Why (#1395): the check guards writes over HTTP only. A read changes nothing and is asked as before, and a write over
// MQTT goes to the device's topic, which the topic checks guard (#852): neither asks a Status 5 first.
func TestReadsAndWritesOverMQTTAskNoMAC(t *testing.T) {
	d := storedPlug()
	d.MAC, d.MACs = "", nil // a MAC check would refuse: none is asked
	h := &macHost{}
	if _, err := httpRouter(h, d).Command(t.Context(), tasmota.TargetFor(d), "Status 11"); err != nil || strings.Join(h.cmnds(), "|") != "Status 11" {
		t.Fatalf("a read over HTTP: err=%v, the host received %v", err, h.cmnds())
	}
	g := newRig(t)
	ctx, tr := WithTrace(t.Context())
	if _, err := g.r.Command(ctx, g.target(), "Power1 ON"); err != nil || tr.Via() != "mqtt" || g.http.macAsks != 0 || g.http.n() != 0 {
		t.Fatalf("a write over MQTT: err=%v via=%s, MAC checks %d, HTTP %v", err, tr.Via(), g.http.macAsks, g.http.calls)
	}
}

// Why (#1438): the question without credentials comes first so that a host that asks for no password never gets one.
// Its 401 says nothing about the stored password (none was sent), so the memory must not record it as a refused
// password: when the question with the credentials then gets no answer (a timeout says nothing either), the device's
// HTTP must not read as "refused the web password", which would turn its reads and writes to MQTT. A 401 to the
// question that carried the credentials is that refusal and is recorded.
func TestA401ToTheQuestionWithoutCredentialsIsNotARefusedPassword(t *testing.T) {
	d := storedPlug()
	h := &macHost{mac: storedPlugMAC, password: "stored-pw", credsTimeout: true}
	r := httpRouter(h, d)
	if _, err := r.Command(t.Context(), tasmota.TargetFor(d), "Power1 ON"); !errors.Is(err, tasmota.ErrTimeout) {
		t.Fatalf("err=%v, want the timeout of the question with the credentials", err)
	}
	if kind, _, ok := r.Memory().HTTPFailure(7); ok {
		t.Fatalf("the memory holds %q after a 401 to a question without credentials", kind)
	}
	h2 := &macHost{mac: storedPlugMAC, password: "another-pw", wrongPassword: true}
	r2 := httpRouter(h2, d)
	if _, err := r2.Command(t.Context(), tasmota.TargetFor(d), "Power1 ON"); !errors.Is(err, tasmota.ErrAuth) {
		t.Fatalf("err=%v, want the refused password", err)
	}
	if kind, _, ok := r2.Memory().HTTPFailure(7); !ok || kind != HTTPFailAuth {
		t.Fatalf("memory %q %v: a refused stored password must be recorded", kind, ok)
	}
	if got := h2.log(); len(got) != 2 || got[0].creds || !got[1].creds {
		t.Fatalf("the host received %+v: the credentials only after the 401", got)
	}
}

// Why (#1438): before a change of the MQTT connection, and before a backup only MQTT could carry, the router asks HTTP
// one Status 11 to prove that it works right now. It sent that question with the stored web user and password, so a
// host at the address that asks for none received them. It now asks without them first.
func TestTheHTTPProbeOfTheRouterSendsNoPasswordToAHostThatAsksNone(t *testing.T) {
	g := newRig(t)
	g.devs.d.HTTPUser, g.devs.d.HTTPPassword = "admin", "stored-pw"
	if _, err := g.r.Command(t.Context(), g.target(), "MqttPassword new"); err != nil || g.http.n() != 1 || g.http.calls[0] != "Status 11" {
		t.Fatalf("err=%v HTTP %v, want the probe and one publish", err, g.http.calls)
	}
	if g.http.creds[0] {
		t.Fatal("the probe before a change of the MQTT connection carried the stored credentials")
	}

	b := newDLRig(t)
	b.devs.d.HTTPUser, b.devs.d.HTTPPassword = "admin", "stored-pw"
	b.mem.Clear(7)
	b.devs.d.MQTTPasswordMode = model.MQTTPasswordNone
	b.http.err = tasmota.ErrTimeout
	if _, err := b.r.DownloadConfig(t.Context(), b.target()); err == nil || b.http.n() != 1 || b.http.calls[0] != "Status 11" {
		t.Fatalf("err=%v HTTP %v, want the probe and the refusal", err, b.http.calls)
	}
	if b.http.creds[0] {
		t.Fatal("the probe before a backup carried the stored credentials")
	}
}

// Why (#1438): a device with a web password still answers the probe: the 401 to the question without credentials
// brings the question with them, and its answer proves HTTP.
func TestTheHTTPProbeStillReachesADeviceWithAPassword(t *testing.T) {
	d := storedPlug()
	h := &macHost{mac: storedPlugMAC, password: "stored-pw"}
	r := httpRouter(h, d)
	if !r.httpAnswers(t.Context(), tasmota.TargetFor(d)) {
		t.Fatal("the device with a password did not count as answering")
	}
	if got := h.log(); len(got) != 2 || got[0] != (hostCall{"Status 11", false}) || got[1] != (hostCall{"Status 11", true}) {
		t.Fatalf("the host received %+v", got)
	}
}

// Why (#1395): when the MAC question itself fails (nothing answers at the address), the write was not sent either. The
// question's error is what the caller gets, unchanged, so the router's rules for it hold as before (a refused
// connection proves nothing left, T2), and the write never goes out after it.
func TestAFailedMACQuestionSendsNothingAndReturnsItsError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		device func(*model.Device)
	}{
		{"with a web password", nil},
		{"without a web password", func(d *model.Device) { d.HTTPUser, d.HTTPPassword = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := storedPlug()
			if tc.device != nil {
				tc.device(&d)
			}
			h := &macHost{down: true}
			_, err := httpRouter(h, d).Command(t.Context(), tasmota.TargetFor(d), "Power1 ON")
			if !errors.Is(err, tasmota.ErrUnreachable) || strings.Join(h.cmnds(), "|") != "Status 5" {
				t.Fatalf("err=%v, the host received %v: want the question's error and no write", err, h.cmnds())
			}
		})
	}
}

// Why (#1395): the sentence names the device; one stored without a name is still named, never left blank.
func TestARefusalNamesADeviceWithoutAName(t *testing.T) {
	d := storedPlug()
	d.Name, d.MAC, d.MACs = "", "", nil
	_, err := httpRouter(&macHost{}, d).Command(t.Context(), tasmota.TargetFor(d), "Power1 ON")
	var refused *WriteRefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.UserReason(), "could not be shown to be the stored device (") {
		t.Fatalf("err=%v", err)
	}
}

// Why (#1438): the router's HTTP probe sends credentials only to the stored device's own target. A target whose login
// is not the stored one any more (an edit since the caller read the device), or a device that cannot be read, gets no
// question at all: it could only be asked with credentials nothing vouches for. HTTP then counts as not proven.
func TestTheHTTPProbeAsksNothingWithCredentialsNothingVouchesFor(t *testing.T) {
	d := storedPlug()
	h := &macHost{mac: storedPlugMAC}
	stale := d
	stale.HTTPPassword = "old-pw"
	if httpRouter(h, d).httpAnswers(t.Context(), tasmota.TargetFor(stale)) || len(h.log()) != 0 {
		t.Fatalf("a stale login: the host received %+v", h.log())
	}
	r := NewRouter(Options{HTTP: h, Devices: unreadableDevices{}})
	if r.httpAnswers(t.Context(), tasmota.TargetFor(d)) || len(h.log()) != 0 {
		t.Fatalf("an unreadable device: the host received %+v", h.log())
	}
}

// LimitedFirmwareForTest is limitedFirmware for the drift test in writecheck_policy_test.go.
var LimitedFirmwareForTest = limitedFirmware
