package web

import (
	"context"
	"html"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/devicecmd"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// lateInv is the test inventory for the services this file wires (the router, the Settings service, the console),
// which exist before setupWith has built the env's inventory: it reads the env's once it is there.
type lateInv struct{ inv **fakeInv }

func (l lateInv) Get(ctx context.Context, id model.DeviceID) (model.Device, error) {
	return (*l.inv).Get(ctx, id)
}
func (l lateInv) GetDevice(ctx context.Context, id model.DeviceID) (model.Device, error) {
	return (*l.inv).Get(ctx, id)
}

// macWebEnv is the web handler with the real Settings service and console service over the real router, which
// reaches a simulated device over HTTP only (no MQTT channel). Device 1 is stored at the simulator's address with
// storedMAC (the simulator's own MAC when empty), as the app wires it.
func macWebEnv(t *testing.T, storedMAC string) (*env, simulator.Device) {
	t.Helper()
	fleet, err := simulator.NewFleet(simulator.FleetOptions{FixturesDir: "../../testdata/fixtures"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fleet.Close() }) // test teardown
	dev, err := fleet.Add(t.Context(), simulator.DeviceSpec{Name: "macplug", Profile: simulator.ProfileESP8266_4M})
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
	var inv *fakeInv
	devs := lateInv{&inv}
	router := transport.NewRouter(transport.Options{HTTP: tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: loopback()}), Devices: devs})
	e := setupWith(t, func(d *Deps) {
		d.Settings = settings.New(settings.Options{Devices: devs, Client: router})
		d.DeviceCmd = devicecmd.New(devicecmd.Options{Devices: devs, Client: router, Audit: d.Recorder})
	})
	inv = e.inv
	host, portS, err := net.SplitHostPort(dev.Addr())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portS)
	if err != nil {
		t.Fatal(err)
	}
	inv.mu.Lock()
	d := inv.devs[1]
	d.Address, d.Port, d.HTTPUser, d.HTTPPassword, d.MAC, d.MACs = host, port, "", "", storedMAC, []string{storedMAC}
	inv.devs[1] = d
	inv.mu.Unlock()
	return e, dev
}

// settingsChange is the Settings form with one change: PowerOnState from the device's value to 2.
func settingsChange() url.Values {
	return url.Values{"csrf": {"tok"}, "PowerOnState": {"2"}, origPrefix + "PowerOnState": {"1"}}
}

func sentSince(dev simulator.Device, before int) []string { return dev.Commands()[before:] }

// Why (#1395): the Settings form and the console sent their writes over HTTP to whatever host held the stored address,
// with no question first: a host that took the address over (a DHCP lease handed on) received the new values, an MQTT
// password among them. The router now asks Status 5 first, and a host that reports another MAC receives nothing after
// it; the person reads why on the page instead of "the device answered with an error" or "The command failed.".
func TestAWriteFromThePageReachesNoHostWithAnotherMAC(t *testing.T) {
	const reason = "Not sent: the device at "
	e, dev := macWebEnv(t, "de:ad:be:ef:00:01")

	before := len(dev.Commands())
	_, body := e.do(t, "POST", "/devices/1/settings", "admin", settingsChange())
	got := sentSince(dev, before)
	if !slices.Contains(got, "Status 5") || slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, "PowerOnState 2") }) {
		t.Fatalf("Settings: the host received %v, want nothing written after the MAC question", got)
	}
	if !strings.Contains(html.UnescapeString(body), "not sent: the device at ") || !strings.Contains(html.UnescapeString(body), "could not be shown to be kitchen (it reports another MAC address; if the address now belongs to another device, correct it on the Edit page; if the device was replaced, use Replace device)") {
		t.Fatalf("Settings: the page does not say why: %s", body)
	}

	before = len(dev.Commands())
	resp, body := e.do(t, "POST", "/devices/1/console", "admin", consoleForm("PowerOnState 2", "confirm", "1"))
	got = sentSince(dev, before)
	if slices.Contains(got, "PowerOnState 2") || !slices.Contains(got, "Status 5") {
		t.Fatalf("console: the host received %v, want the MAC question and no write", got)
	}
	// The console breaks long lines after commas (<wbr>); the sentence is read without them.
	if text := strings.ReplaceAll(html.UnescapeString(body), "<wbr>", ""); resp.StatusCode != 409 || !strings.Contains(text, reason) || !strings.Contains(text, "(it reports another MAC address; if the address now belongs to another device, correct it on the Edit page; if the device was replaced, use Replace device).") {
		t.Fatalf("console: status %d, the page does not say why: %s", resp.StatusCode, body)
	}
}

// Why (#1395): the check must not stop the stored device: with its own MAC at the address, Settings and the console
// write as before (the MAC question, then the write).
func TestAWriteFromThePageStillReachesTheStoredDevice(t *testing.T) {
	e, dev := macWebEnv(t, "")

	before := len(dev.Commands())
	if resp, body := e.do(t, "POST", "/devices/1/settings", "admin", settingsChange()); resp.StatusCode != 200 || strings.Contains(body, "could not be shown") {
		t.Fatalf("Settings: status %d: %s", resp.StatusCode, body)
	}
	if got := sentSince(dev, before); !slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, "PowerOnState 2") }) {
		t.Fatalf("Settings: the device received %v, want the write", got)
	}

	before = len(dev.Commands())
	if resp, body := e.do(t, "POST", "/devices/1/console", "admin", consoleForm("PowerOnState 1", "confirm", "1")); resp.StatusCode != 200 {
		t.Fatalf("console: status %d: %s", resp.StatusCode, body)
	}
	if got := sentSince(dev, before); !slices.Equal(got, []string{"Status 5", "PowerOnState 1"}) {
		t.Fatalf("console: the device received %v, want the MAC question and the write", got)
	}
}
