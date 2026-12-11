package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

type fakeSetup struct {
	done bool
	none bool // the machine has no subnet to suggest
	svc  *sysconfig.Service
}

func (f *fakeSetup) Done() bool { return f.done }
func (f *fakeSetup) Finish(context.Context, string) error {
	f.done = true
	return nil
}
func (f *fakeSetup) Suggestions() []netip.Prefix {
	if f.none {
		return nil
	}
	return []netip.Prefix{netip.MustParsePrefix("192.168.7.0/24")}
}
func (f *fakeSetup) NetworksConfigured() bool { return len(f.svc.Snapshot().DeviceNetworks) > 0 }

func setupHandlerEnv(t *testing.T) (*env, *sysconfig.Service, *fakeSetup) {
	t.Helper()
	return setupHandlerEnvWith(t, nil)
}

// setupHandlerEnvWith is setupHandlerEnv with more dependencies (discovery) and a say over the fake setup.
func setupHandlerEnvWith(t *testing.T, mutate func(*Deps, *fakeSetup)) (*env, *sysconfig.Service, *fakeSetup) {
	t.Helper()
	fs := &fakeSetup{}
	var svc *sysconfig.Service
	e, svc2, _, _ := sysEnvWithDeps(t, func(d *Deps) {
		d.Setup = fs
		if mutate != nil {
			mutate(d, fs)
		}
	})
	svc = svc2
	fs.svc = svc
	clear(e.inv.devs) // a fresh install holds no device; the base env seeds two
	if _, err := svc.Apply(context.Background(), sysconfig.Request{Actor: "t", Clear: []string{"DEVICE_NETWORKS"}}); err != nil {
		t.Fatal(err)
	}
	return e, svc, fs
}

// Why: a fresh install must lead the admin to the setup, with suggestions that are only
// suggestions: nothing is configured until the admin saves.
func TestSetupGuidesAFreshInstallAndOnlySuggests(t *testing.T) {
	e, svc, fs := setupHandlerEnv(t)
	r, _ := e.do(t, "GET", "/", "admin", nil)
	if r.StatusCode != 303 || !strings.HasSuffix(r.Header.Get("Location"), "/setup") {
		t.Fatalf("an admin on a fresh install goes to the setup: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r, _ := e.do(t, "GET", "/", "operator", nil); r.StatusCode != 200 {
		t.Fatalf("operators are not sent to the setup: %d", r.StatusCode)
	}
	r, body := e.do(t, "GET", "/setup", "admin", nil)
	if r.StatusCode != 200 || !strings.Contains(body, "192.168.7.0/24") {
		t.Fatalf("setup page: %d\n%s", r.StatusCode, body)
	}
	// The banner points at the setup from every other page, never from the setup itself,
	// and it is a warning, not the green success notice.
	if strings.Contains(body, "Open the setup") {
		t.Fatal("the setup page must not link to itself")
	}
	if _, other := e.do(t, "GET", "/devices", "admin", nil); !strings.Contains(other, `<div class="banner t-warn" role="status"><span class="banner-dot" aria-hidden="true"></span><div class="banner-text">No device networks`) || !strings.Contains(other, "Open the setup") {
		t.Fatalf("the banner on other pages is a warning with a link: %s", other)
	}
	if len(svc.Snapshot().DeviceNetworks) != 0 {
		t.Fatal("a suggestion must not configure anything")
	}
	if r, _ := e.do(t, "GET", "/setup", "operator", nil); r.StatusCode != 403 {
		t.Fatalf("operator: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}}); r.StatusCode != 303 || !fs.done {
		t.Fatalf("finish: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 200 {
		t.Fatalf("after the setup the dashboard opens: %d", r.StatusCode)
	}
}

// Why: the setup is one form (design v2 step 3). Finish saves the networks and the broker and
// ends the setup; a refused value ends nothing and keeps what was typed; the form may carry only
// the setup's own settings (no mass assignment), and only admins may post it.
func TestSetupFinishSavesAndRejectsOtherKeys(t *testing.T) {
	e, svc, fs := setupHandlerEnv(t)
	r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"not-a-cidr"}, "mqtt.host": {"broker.lan"}})
	if r.StatusCode != 422 || !strings.Contains(body, `id="err-v.DEVICE_NETWORKS"`) || fs.done || len(svc.Snapshot().DeviceNetworks) != 0 {
		t.Fatalf("invalid: %d, done %v", r.StatusCode, fs.done)
	}
	if !strings.Contains(body, `>not-a-cidr</textarea>`) || !strings.Contains(body, `value="broker.lan"`) {
		t.Error("a refused form must keep what was typed")
	}
	for _, f := range []url.Values{{"v.BACKUP_KEEP": {"3"}}, {"v.OIDC_ISSUER": {"https://x/"}}, {"evil": {"1"}}} {
		f.Set("csrf", "tok")
		if r, _ := e.do(t, "POST", "/setup/finish", "admin", f); r.StatusCode != 400 || fs.done {
			t.Errorf("%v: %d", f, r.StatusCode)
		}
	}
	if r, _ := e.do(t, "POST", "/setup/finish", "operator", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"10.0.0.0/8"}}); r.StatusCode != 403 {
		t.Fatalf("operator: %d", r.StatusCode)
	}
	r, body = e.do(t, "POST", "/setup/mqtt-test", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}, "mqtt.host": {"broker.lan"}, "mqtt.port": {"1883"}})
	if r.StatusCode != 200 || !strings.Contains(body, "Connected to tcp://broker.lan:1883") || fs.done || len(svc.Snapshot().DeviceNetworks) != 0 {
		t.Fatalf("mqtt test: %d; a test saves nothing and finishes nothing", r.StatusCode)
	}
	// The stored password belongs to the old broker: a new broker without one is refused at the field.
	r, body = e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}, "mqtt.host": {"broker2.lan"}})
	if r.StatusCode != 422 || !strings.Contains(body, `id="err-v.MQTT_PASSWORD"`) || fs.done {
		t.Fatalf("new broker without its password: %d", r.StatusCode)
	}
	r, body = e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}, "mqtt.host": {"broker2.lan"}, "mqtt.port": {""}, "v.MQTT_PASSWORD": {"fake-new-pw"}})
	if r.StatusCode != 303 || !fs.done || len(svc.Snapshot().DeviceNetworks) != 1 || svc.Snapshot().MQTTURL != "tcp://broker2.lan:1883" {
		t.Fatalf("finish: %d, done %v, url %q: %s", r.StatusCode, fs.done, svc.Snapshot().MQTTURL, body)
	}
}

// Why: the setup is a page of its own (the prototype's card without navigation); it shows the
// three steps with the first two done, so the admin knows this is the last one.
func TestSetupIsTheLastStepWithoutNavigation(t *testing.T) {
	e, _, _ := setupHandlerEnv(t)
	_, body := e.do(t, "GET", "/setup", "admin", nil)
	for _, want := range []string{`<main id="main" class="bare">`, `aria-label="Setup steps"`, `aria-current="step"`, "Basic settings", "Finish setup"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup page lacks %q", want)
		}
	}
	if strings.Contains(body, `<header class="top">`) {
		t.Error("the setup has no navigation")
	}
}

// Why: "Scan when I finish" may only cover what a scan accepts: IPv4 ranges of at most /22.
func TestSetupScanRanges(t *testing.T) {
	got := setupScanRanges([]sysconfig.FieldState{{Field: sysconfig.Field{Key: "DEVICE_NETWORKS"}, Value: "192.168.7.0/24, 10.0.0.0/8,fd00::/64,172.31.12.0/22"}})
	if len(got) != 2 || got[0].String() != "192.168.7.0/24" || got[1].String() != "172.31.12.0/22" {
		t.Fatalf("%v", got)
	}
}

var reScanBox = regexp.MustCompile(`<input type="checkbox" name="scan" value="1"( checked)?`)

// scanBoxTicked reports whether the setup page renders the scan box ticked; it fails when there is no box.
func scanBoxTicked(t *testing.T, body string) bool {
	t.Helper()
	m := reScanBox.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the setup page has no scan box:\n%s", body)
	}
	return m[1] != ""
}

const wantScanTooWide = "A scan covers at most /22 (1,024 addresses) per range. Enter smaller ranges or untick the scan."

// Why (#1325): "Scan these networks" used to drop every range above /22 after the settings were saved and
// the setup was over, so Finish ended on the dashboard with no scan and no word. A refusal that comes after
// the save is worse than none, so with the scan ticked the setup refuses the range itself, before anything
// is stored; with the scan off a network above /22 stays legal (it is only the scan that cannot cover it).
func TestSetupFinishRefusesAScanItCannotRun(t *testing.T) {
	for _, nets := range []string{"10.0.0.0/16", "192.168.7.0/24,10.0.0.0/16"} {
		fd := &fakeDiscovery{}
		e, svc, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = fd })
		r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {nets}, "scan": {"1"}})
		if r.StatusCode != 422 || !strings.Contains(body, `id="err-v.DEVICE_NETWORKS"`) || !strings.Contains(body, wantScanTooWide) {
			t.Fatalf("%s: a scan above /22 must be refused at the field: %d\n%s", nets, r.StatusCode, body)
		}
		if !strings.Contains(body, ">"+nets+"</textarea>") || !scanBoxTicked(t, body) {
			t.Errorf("%s: a refused form keeps the typed networks and the ticked box", nets)
		}
		if len(svc.Snapshot().DeviceNetworks) != 0 || fs.done || len(fd.started) != 0 {
			t.Errorf("%s: a refused form stores nothing, ends nothing and starts no scan (networks %v, done %v, scans %v)", nets, svc.Snapshot().DeviceNetworks, fs.done, fd.started)
		}
	}

	t.Run("the same value without the scan saves", func(t *testing.T) {
		fd := &fakeDiscovery{}
		e, svc, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = fd })
		r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"10.0.0.0/16"}})
		if r.StatusCode != 303 || !fs.done || len(svc.Snapshot().DeviceNetworks) != 1 || len(fd.started) != 0 {
			t.Fatalf("a /16 device network without the scan: %d, done %v, scans %v\n%s", r.StatusCode, fs.done, fd.started, body)
		}
	})

	t.Run("a /22 is the largest scan", func(t *testing.T) {
		fd := &fakeDiscovery{}
		e, svc, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = fd })
		r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"172.31.12.0/22"}, "scan": {"1"}})
		if r.StatusCode != 303 || !fs.done || len(svc.Snapshot().DeviceNetworks) != 1 || len(fd.started) != 1 {
			t.Fatalf("a /22 with the scan: %d, done %v, scans %v\n%s", r.StatusCode, fs.done, fd.started, body)
		}
	})

	t.Run("a value the settings refuse keeps their message", func(t *testing.T) {
		e, _, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = &fakeDiscovery{} })
		r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"not-a-cidr"}, "scan": {"1"}})
		if r.StatusCode != 422 || strings.Contains(body, wantScanTooWide) || !strings.Contains(body, `id="err-v.DEVICE_NETWORKS"`) || fs.done {
			t.Fatalf("an unparsable range: %d, done %v", r.StatusCode, fs.done)
		}
	})

	t.Run("an IPv6 range is not scanned and not refused", func(t *testing.T) {
		fd := &fakeDiscovery{}
		e, _, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = fd })
		r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"fd00::/64"}, "scan": {"1"}})
		if r.StatusCode != 303 || !fs.done || len(fd.started) != 0 {
			t.Fatalf("an IPv6 network with the scan: %d, done %v, scans %v\n%s", r.StatusCode, fs.done, fd.started, body)
		}
	})
}

// Why (#1325): the scan box is ticked beforehand only when there is a range to scan. With nothing to suggest the
// field is empty, and a ticked box over an empty field promises a scan that cannot happen. A box the admin posted
// stays as posted: a refused form must not change it under their hands.
func TestSetupPreticksTheScanOnlyWithASuggestion(t *testing.T) {
	fd := &fakeDiscovery{}
	e, _, _ := setupHandlerEnvWith(t, func(d *Deps, fs *fakeSetup) { d.Discovery = fd; fs.none = true })
	_, body := e.do(t, "GET", "/setup", "admin", nil)
	if scanBoxTicked(t, body) {
		t.Error("nothing is suggested, yet the scan box is ticked")
	}
	if !strings.Contains(body, `placeholder="192.168.1.0/24"></textarea>`) {
		t.Errorf("with nothing suggested the field is empty and shows its placeholder:\n%s", body)
	}
	r, body := e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"not-a-cidr"}, "scan": {"1"}})
	if r.StatusCode != 422 || !scanBoxTicked(t, body) {
		t.Errorf("a refused form keeps the box as posted: %d", r.StatusCode)
	}
	r, body = e.do(t, "POST", "/setup/finish", "admin", url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"not-a-cidr"}})
	if r.StatusCode != 422 || scanBoxTicked(t, body) {
		t.Errorf("a refused form keeps an unticked box unticked: %d", r.StatusCode)
	}

	e, _, _ = setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = fd })
	_, body = e.do(t, "GET", "/setup", "admin", nil)
	if !scanBoxTicked(t, body) || !strings.Contains(body, "192.168.7.0/24") {
		t.Error("with a suggestion the field holds it and the scan box is ticked")
	}
}

// Why (#1693): a container that sets wide device networks now leads its first admin to the setup. The field holds
// that stored value, so the scan must not be promised for a range one scan cannot cover (the first click on Finish
// would be refused), and the page must not call the stored value a suggestion of this machine.
func TestSetupDoesNotPretickAScanForAStoredWideNetwork(t *testing.T) {
	e, svc, _ := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) { d.Discovery = &fakeDiscovery{} })
	for _, tc := range []struct {
		nets string
		scan bool
	}{{"10.0.0.0/16", false}, {"192.168.1.0/24,10.0.0.0/16", false}, {"192.168.1.0/24", true}, {"fd00::/48", true}} {
		if _, err := svc.Apply(context.Background(), sysconfig.Request{Actor: "t", Values: map[string]string{"DEVICE_NETWORKS": tc.nets}}); err != nil {
			t.Fatal(err)
		}
		_, body := e.do(t, "GET", "/setup", "admin", nil)
		if got := scanBoxTicked(t, body); got != tc.scan {
			t.Errorf("stored %s: scan ticked = %v, want %v", tc.nets, got, tc.scan)
		}
		if strings.Contains(body, "Suggested from this machine") || !strings.Contains(body, "Already set for this installation.") {
			t.Errorf("stored %s is not a suggestion and must be labelled as set:\n%s", tc.nets, body)
		}
	}
}

func setupAccountBody(t *testing.T, d auth.SetupAccountData) string {
	t.Helper()
	w := httptest.NewRecorder()
	NewPages().SetupAccount(w, httptest.NewRequest("GET", "/setup/account", nil), 200, d)
	return w.Body.String()
}

// Why (N12): without the token from the container log nobody may set the first admin's password,
// so the page without a valid token explains where the link is and offers no form at all.
func TestSetupStepOneWithoutTokenHasNoForm(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		body := setupAccountBody(t, auth.SetupAccountData{BasePath: "/tf", NeedToken: true, TokenInvalid: invalid, Username: "admin"})
		if strings.Contains(body, "<form") || strings.Contains(body, `name="password"`) {
			t.Errorf("invalid=%v: a form without a token", invalid)
		}
		if !strings.Contains(body, "TasmoFleet log") || !strings.Contains(body, "docker logs tasmofleet") {
			t.Errorf("invalid=%v: the page does not say where the link is", invalid)
		}
		// #1325: the command names the container; anyone who named theirs differently must be told to change it.
		if !strings.Contains(body, "Use your container’s name if you named it differently.") {
			t.Errorf("invalid=%v: the page does not say the container name may differ", invalid)
		}
		if invalid != strings.Contains(body, "That link is not valid.") {
			t.Errorf("invalid=%v: wrong token state", invalid)
		}
		if !strings.Contains(body, `<li class="is-current" aria-current="step">`) || strings.Contains(body, "is-done") {
			t.Errorf("invalid=%v: step 1 is not the current step", invalid)
		}
	}
}

// Why (N12): the token is a credential (it sets the admin password). It travels only in the hidden
// form field, never as text on the page; a refused field gets the focus and its message.
func TestSetupStepOneKeepsTheTokenHiddenAndFocusesTheError(t *testing.T) {
	const tok = "fake-setup-token-7KQ2M9XW"
	body := setupAccountBody(t, auth.SetupAccountData{BasePath: "/tf", CSRFToken: "csrf-tok", Token: tok, Username: "admin",
		DisplayName: "Maren", ErrField: "confirm", Error: "The two passwords differ."})
	if n := strings.Count(body, tok); n != 1 || !strings.Contains(body, `<input type="hidden" name="token" value="`+tok+`">`) {
		t.Errorf("the token must appear once, in the hidden field (found %d)", n)
	}
	if !strings.Contains(body, `action="/tf/setup/account"`) || !strings.Contains(body, `name="csrf" value="csrf-tok"`) {
		t.Error("the form does not post to the setup step with its CSRF token")
	}
	if strings.Count(body, "autofocus") != 1 || !regexp.MustCompile(`name="confirm"[^>]*autofocus`).MatchString(body) {
		t.Error("the refused field does not get the focus")
	}
	if !strings.Contains(body, "The two passwords differ.") || !strings.Contains(body, `value="Maren"`) {
		t.Error("the error or the typed name is lost")
	}
	if !strings.Contains(body, `<li class="is-done">`) || !strings.Contains(body, "Admin account") {
		t.Error("step 2 must follow a done step 1")
	}
}

// setupLockedEnv is setupHandlerEnv with extra environment (a setting the container configuration fixes) and the
// mode read from the stored setting as internal/app wires it.
func setupLockedEnv(t *testing.T, extraEnv ...string) (*env, *sysconfig.Service, *fakeSetup) {
	t.Helper()
	fs := &fakeSetup{}
	e, svc, _, _ := sysEnvFull(t, true, func(d *Deps) { d.Setup = fs; modeFromSettings(d) }, extraEnv...)
	fs.svc = svc
	clear(e.inv.devs)
	if _, err := svc.Apply(context.Background(), sysconfig.Request{Actor: "t", Clear: []string{"DEVICE_NETWORKS"}}); err != nil {
		t.Fatal(err)
	}
	return e, svc, fs
}

// Why (#1051): a new installation starts in Simple; the setup is where an installation becomes new, so finishing it
// stores the mode. A mode the container configuration fixes wins: the setup still finishes (Apply refuses a whole
// request that names a locked setting, so storing the mode there would block the setup) and the installation stays
// as configured. An installation that had its setup before (an upgrade, or the setup opened again by its address)
// keeps the mode it has: only the first setup decides.
func TestSetupStartsSimpleUnlessFixedOrDoneBefore(t *testing.T) {
	finish := url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}}

	e, svc, fs := setupLockedEnv(t)
	if svc.Snapshot().UIMode != "full" {
		t.Fatalf("before the setup: mode %q, want full", svc.Snapshot().UIMode)
	}
	if r, body := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 303 || !fs.done || svc.Snapshot().UIMode != "simple" {
		t.Fatalf("setup: %d, done %v, mode %q, want simple: %s", r.StatusCode, fs.done, svc.Snapshot().UIMode, body)
	}

	e, svc, fs = setupLockedEnv(t, "TASMOFLEET_UI_MODE=full")
	if r, body := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 303 || !fs.done || len(svc.Snapshot().DeviceNetworks) != 1 || svc.Snapshot().UIMode != "full" {
		t.Fatalf("locked full: %d, done %v, networks %v, mode %q: the setup must finish, store the networks and stay full: %s",
			r.StatusCode, fs.done, svc.Snapshot().DeviceNetworks, svc.Snapshot().UIMode, body)
	}

	e, svc, fs = setupLockedEnv(t)
	fs.done = true // an upgraded installation: the setup ran in an earlier version, or was skipped
	if _, body := e.do(t, "GET", "/", "admin", nil); svc.Snapshot().UIMode != "full" || !strings.Contains(body, `href="/tf/audit"`) {
		t.Fatalf("upgrade: mode %q; it must stay full and show everything", svc.Snapshot().UIMode)
	}
	if r, _ := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 303 || svc.Snapshot().UIMode != "full" || len(svc.Snapshot().DeviceNetworks) != 1 {
		t.Fatalf("setup opened again: %d, mode %q; it saves the networks and leaves the mode alone", r.StatusCode, svc.Snapshot().UIMode)
	}
}

// Why (#1693, follow-up of #1378): an installation whose container sets the device networks has them from the first
// start, so the networks cannot tell a new installation from an old one. Before, the dashboard asked only for the
// networks: such an admin was never sent to the setup, and the install never got the Simple default of a new
// installation. What decides is the setup marker and the devices: no marker and no device is new, so the admin is sent
// to the setup and finishing it stores Simple. An installation with devices and no marker is an upgrade (S17): it is not
// sent into the setup, and finishing the setup by its address keeps its mode, as the settings of the upgrade are its own.
func TestNewInstallIsTheMarkerAndTheDevicesNotTheNetworks(t *testing.T) {
	networks := map[string]string{"DEVICE_NETWORKS": "192.168.7.0/24"}
	finish := url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}}

	e, svc, fs := setupHandlerEnv(t)
	if _, err := svc.Apply(context.Background(), sysconfig.Request{Actor: "t", Values: networks}); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 303 || !strings.HasSuffix(r.Header.Get("Location"), "/setup") {
		t.Fatalf("networks without a device: an admin is sent to the setup: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r, _ := e.do(t, "GET", "/", "operator", nil); r.StatusCode != 200 {
		t.Fatalf("operators are never sent to the setup: %d", r.StatusCode)
	}
	if r, body := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 303 || !fs.done || svc.Snapshot().UIMode != "simple" {
		t.Fatalf("networks without a device: setup %d, done %v, mode %q, want simple: %s", r.StatusCode, fs.done, svc.Snapshot().UIMode, body)
	}
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 200 {
		t.Fatalf("after the setup the dashboard opens: %d", r.StatusCode)
	}

	e, svc, fs = setupHandlerEnv(t)
	e.inv.devs[1] = model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1"}
	if _, err := svc.Apply(context.Background(), sysconfig.Request{Actor: "t", Values: networks}); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 200 {
		t.Fatalf("networks and devices, no marker: an upgraded installation is not sent to the setup: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r, body := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 303 || !fs.done || svc.Snapshot().UIMode != "full" {
		t.Fatalf("networks and devices, no marker: setup %d, done %v, mode %q, want full: %s", r.StatusCode, fs.done, svc.Snapshot().UIMode, body)
	}

	// Without networks the setup is still needed, devices or not (the rule before #1693).
	e, _, _ = setupHandlerEnv(t)
	e.inv.devs[1] = model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1"}
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 303 {
		t.Fatalf("no networks: an admin is sent to the setup: %d", r.StatusCode)
	}
}

// unreadableInv makes the stored inventory unreadable on demand.
type unreadableInv struct {
	inventory.Service
	fail atomic.Bool
}

func (l *unreadableInv) List(ctx context.Context) ([]model.Device, error) {
	if l.fail.Load() {
		return nil, errors.New("inventory unreadable")
	}
	return l.Service.List(ctx)
}

// Why (#1693): whether an installation is new is read from the stored devices. A failed read must not be answered by a
// guess: the dashboard shows the error instead of the page or the setup, and finishing the setup stores nothing (no
// mode, no marker), so a retry decides on the real inventory.
func TestSetupDoesNotGuessWhenTheInventoryCannotBeRead(t *testing.T) {
	var inv *unreadableInv
	e, svc, fs := setupHandlerEnvWith(t, func(d *Deps, _ *fakeSetup) {
		inv = &unreadableInv{Service: d.Inventory}
		d.Inventory = inv
	})
	inv.fail.Store(true)
	if r, _ := e.do(t, "GET", "/", "admin", nil); r.StatusCode != 500 {
		t.Fatalf("dashboard with an unreadable inventory: %d, want the error page", r.StatusCode)
	}
	finish := url.Values{"csrf": {"tok"}, "v.DEVICE_NETWORKS": {"192.168.7.0/24"}}
	if r, _ := e.do(t, "POST", "/setup/finish", "admin", finish); r.StatusCode != 500 || fs.done || svc.Snapshot().UIMode != "full" || len(svc.Snapshot().DeviceNetworks) != 0 {
		t.Fatalf("finish with an unreadable inventory: %d, done %v, mode %q, networks %v: it must store nothing", r.StatusCode, fs.done, svc.Snapshot().UIMode, svc.Snapshot().DeviceNetworks)
	}
}

// Why (#1130, A7-018): the first account's name was a read-only input between two editable ones: a new admin clicked it,
// typed, and nothing happened. A value that cannot be edited is text, and the form posts only what can be typed.
func TestSetupAccountShowsTheUsernameAsText(t *testing.T) {
	body := setupAccountBody(t, auth.SetupAccountData{BasePath: "/tf", CSRFToken: "csrf-tok", Token: "tok-1", Username: "admin"})
	form := body[strings.Index(body, `<form class="auth-form"`):]
	if strings.Contains(form, "readonly") {
		t.Errorf("a read-only input is back in the setup form")
	}
	if !regexp.MustCompile(`(?s)Username</span>\s*<span class="sf-ro mono">admin</span>`).MatchString(form) {
		t.Errorf("the username is not shown as text: %s", form)
	}
}
