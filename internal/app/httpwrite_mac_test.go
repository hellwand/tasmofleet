package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// macSim is one simulated device reached over HTTP only through the router (no MQTT channel: every write goes to the
// address), stored with storedMAC (the simulator's own MAC when empty) and the stored variant.
type macSim struct {
	router *transport.Router
	ctl    simulator.Controller
	dev    simulator.Device
	stored model.Device
}

func newMACSim(t *testing.T, spec simulator.DeviceSpec, storedVariant, storedMAC string) *macSim {
	t.Helper()
	fleet, err := simulator.NewFleetWith(simulator.FleetOptions{FixturesDir: "../../testdata/fixtures", TelePeriod: time.Hour}, simulator.Extra{TimeScale: 0.02})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fleet.Close() }) // test teardown
	dev, err := fleet.Add(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _ := simulator.Control(dev)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := ctl.WaitFor(ctx, func(c simulator.Controller) bool { return c.Phase() == simulator.PhaseRun }); err != nil {
		t.Fatalf("simulated device never ran: %v", err)
	}
	if storedMAC == "" {
		storedMAC = ctl.MAC()
	}
	host, port := splitAddr(t, dev.Addr())
	d := model.Device{ID: 1, Name: "plug", Address: host, Port: port, MAC: storedMAC, MACs: []string{storedMAC},
		Identity: model.Identity{Family: model.ChipESP8266, Variant: storedVariant}}
	st := &gtStore{now: time.Now, devs: []model.Device{d}}
	r := transport.NewRouter(transport.Options{HTTP: tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: loopbackNets()}), Devices: st})
	return &macSim{router: r, ctl: ctl, dev: dev, stored: d}
}

func (s *macSim) received(before int) []string { return s.dev.Commands()[before:] }

// Why (#1395, plan-83): the router now refuses a write over HTTP whose host cannot show the stored MAC, and minimal
// firmware answers Status 5 with Unknown. During the ESP8266 two-step update the device runs minimal firmware while the
// inventory still names the full one, so without the update engine's own mark the second step (the probe's bare
// Upgrade, OtaUrl, Upgrade 1) would be asked for a MAC first. The engine's device access, as the app wires it, carries
// the mark: every call goes out, none after a Status 5. The same calls without the wrapper get the question first.
func TestTheSecondStepOfAnESP8266UpdateGoesToMinimalFirmwareOverHTTP(t *testing.T) {
	s := newMACSim(t, simulator.DeviceSpec{Name: "mini", Profile: simulator.ProfileESP8266_4M, Variant: "minimal"}, "tasmota", "")
	api := (&runtime{svc: &Services{Client: s.router}}).otaDeviceAPI()
	const url = "http://127.0.0.1:1/tasmota.bin.gz"

	bare := ota.NewDeviceAPI(s.router)
	before := len(s.dev.Commands())
	if err := bare.SetOtaURL(t.Context(), s.stored, url); err != nil {
		t.Fatalf("OtaUrl without the engine's mark: %v", err)
	}
	if got := s.received(before); len(got) != 2 || got[0] != "Status 5" {
		t.Fatalf("without the engine's mark the device received %v: want the MAC question before OtaUrl", got)
	}

	before = len(s.dev.Commands())
	if _, _, err := api.Probe(t.Context(), s.stored, model.ChipESP8266); err != nil {
		t.Fatalf("the engine's probe of the minimal firmware: %v", err)
	}
	if err := api.SetOtaURL(t.Context(), s.stored, url); err != nil {
		t.Fatalf("the engine's OtaUrl: %v", err)
	}
	if _, err := api.Upgrade(t.Context(), s.stored); err != nil {
		t.Fatalf("the engine's Upgrade 1: %v", err)
	}
	got := s.received(before)
	if slices.Contains(got, "Status 5") || !slices.Contains(got, "Upgrade") || !slices.Contains(got, "OtaUrl "+url) || !slices.Contains(got, "Upgrade 1") {
		t.Fatalf("the device received %v: want the probe, OtaUrl and Upgrade 1, and no MAC check", got)
	}
}

// Why (#1395, #1328): a device on safeboot firmware cannot report its MAC, and Restart is how a person brings it back
// to its normal firmware from the console. It goes out over HTTP without a MAC check; any other write is refused with
// the reason and never reaches the device.
func TestARestartOfASafebootDeviceGoesOutOverHTTP(t *testing.T) {
	s := newMACSim(t, simulator.DeviceSpec{Name: "safe", Profile: simulator.ProfileESP32, Variant: "minimal"}, "safeboot", "")
	before := len(s.dev.Commands())
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "Power1 ON"); !errors.As(err, new(*transport.WriteRefusedError)) ||
		!strings.Contains(err.Error(), "safeboot firmware") {
		t.Fatalf("Power1 ON: err=%v, want it refused with the reason", err)
	}
	if got := s.received(before); len(got) != 0 {
		t.Fatalf("the device received %v for a refused write", got)
	}
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "Restart 1"); err != nil {
		t.Fatalf("Restart 1: %v", err)
	}
	if got := s.received(before); len(got) != 1 || got[0] != "Restart 1" {
		t.Fatalf("the device received %v, want Restart 1 alone", got)
	}
}

// Why (#1328, #1395): an identity read from limited firmware is never stored (#558), so a device of the inventory that
// rebooted into safeboot is still stored as regular firmware, and its Status 5 answers Unknown. The Restart its page
// offers (Restart 1) must reach the device although it does not leave safeboot; before the fix the MAC check refused it
// ("could not be shown to be"), because only the stored variant counted as limited firmware. It now goes out after the question and the device
// restarts; any other write is still refused and nothing but the question reaches the device.
func TestARestartReachesARegularStoredDeviceNowInSafeboot(t *testing.T) {
	s := newMACSim(t, simulator.DeviceSpec{Name: "safe", Profile: simulator.ProfileESP32, Variant: "minimal"}, "tasmota", "")
	if s.ctl.Image() != "safeboot" {
		t.Fatalf("the simulated device runs %q, want safeboot", s.ctl.Image())
	}
	before, boots := len(s.dev.Commands()), s.ctl.Boots()
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "MqttPassword x"); !errors.As(err, new(*transport.WriteRefusedError)) ||
		!strings.Contains(err.Error(), "could not be shown to be") {
		t.Fatalf("MqttPassword x: err=%v, want it refused with the reason", err)
	}
	if got := s.received(before); len(got) != 1 || got[0] != "Status 5" {
		t.Fatalf("the device received %v for a refused write, want the MAC question alone", got)
	}
	before = len(s.dev.Commands())
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "Restart 1"); err != nil {
		t.Fatalf("Restart 1: %v", err)
	}
	if got := s.received(before); len(got) != 2 || got[0] != "Status 5" || got[1] != "Restart 1" {
		t.Fatalf("the device received %v, want the MAC question, then Restart 1", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.ctl.WaitFor(ctx, func(c simulator.Controller) bool { return c.Boots() > boots }); err != nil {
		t.Fatalf("the device never restarted: %v", err)
	}
}

// Why (#1328, #1395): the same for an ESP8266 on minimal firmware still stored as its full firmware: a person's OtaUrl
// (the next step out of minimal firmware) reaches it and the device takes the URL.
func TestAnOtaURLReachesARegularStoredDeviceNowOnMinimalFirmware(t *testing.T) {
	s := newMACSim(t, simulator.DeviceSpec{Name: "mini", Profile: simulator.ProfileESP8266_4M, Variant: "minimal"}, "tasmota", "")
	if s.ctl.Image() != "minimal" {
		t.Fatalf("the simulated device runs %q, want minimal", s.ctl.Image())
	}
	const url = "http://127.0.0.1:1/tasmota.bin.gz"
	before := len(s.dev.Commands())
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "OtaUrl "+url); err != nil {
		t.Fatalf("OtaUrl: %v", err)
	}
	if got := s.received(before); len(got) != 2 || got[0] != "Status 5" || got[1] != "OtaUrl "+url {
		t.Fatalf("the device received %v, want the MAC question, then OtaUrl", got)
	}
	if s.ctl.OtaURL() != url {
		t.Fatalf("the device holds OtaUrl %q, want %q", s.ctl.OtaURL(), url)
	}
	before = len(s.dev.Commands())
	if _, err := s.router.Command(t.Context(), tasmota.TargetFor(s.stored), "MqttPassword x"); !errors.As(err, new(*transport.WriteRefusedError)) {
		t.Fatalf("MqttPassword x: err=%v, want it refused", err)
	}
	if got := s.received(before); len(got) != 1 || got[0] != "Status 5" {
		t.Fatalf("the device received %v for a refused write, want the MAC question alone", got)
	}
}

// Why (#1395): Make compliant over HTTP sent its chunks to whatever host held the stored address, settings that can
// carry an MQTT password among them. A host that reports another MAC must receive nothing but the MAC question, and the
// job must end with the reason, which the transaction page shows (the engine shows err.Error()).
func TestMakeCompliantOverHTTPSendsNothingToAHostWithAnotherMAC(t *testing.T) {
	g := newFixRig(t, false)
	g.st.devs[0].MAC = "de:ad:be:ef:00:01" // the device that was at this address; the simulator is another one
	before := len(g.dev.Commands())
	err := g.apply.Apply(t.Context(), g.device(), fixLines)
	if !errors.As(err, new(*transport.WriteRefusedError)) || !strings.Contains(err.Error(), "could not be shown to be") {
		t.Fatalf("Apply = %v, want it refused with the reason", err)
	}
	// Before the first chunk the fixer reads the current SaveData (a read, unchecked); after the MAC question nothing.
	if got := g.dev.Commands()[before:]; len(got) == 0 || got[len(got)-1] != "Status 5" || len(backlogs(got)) != 0 {
		t.Fatalf("the host received %v, want nothing after the MAC question and no chunk", got)
	}
}
