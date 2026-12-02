package tasmota

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/simulator"
)

// Why: Tasmota's default (SetOption128 0) refuses every request without a
// Referer naming the device (issues #45, #63). The client must send one, so
// devices work without anybody changing their settings.
func TestClientSendsARefererThatSatisfiesSetOption128Zero(t *testing.T) {
	c, tg := uploadSim(t, simulator.DeviceSpec{RefererCheck: true})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := newClient(Options{}).Command(ctx, tg, "Status 2"); err != nil {
		t.Fatalf("Command on a device with the referer check: %v", err)
	}
	if err := upload(uploader(t, Options{}), tg, simImage(t, "tasmota32.bin", "16.1.0")); err != nil {
		t.Fatalf("UploadFirmware on a device with the referer check: %v", err)
	}
	waitBoots(t, c, 1)
	if c.Version() != "16.1.0" {
		t.Errorf("version %s: the upload did not flash", c.Version())
	}
}

// Why (#1456): since GHSA-v6w4-vfv4-g4jr Tasmota accepts a request only when its hostname or IP is followed by "/"
// right after "http://". Devices on another port than 80 (the simulator always is) would be refused with the port in
// the Referer, and every write over HTTP, the backup download and the firmware upload would fail as "HTTP API off".
func TestRefererNamesTheDeviceIPWithoutThePort(t *testing.T) {
	c, tg := uploadSim(t, simulator.DeviceSpec{RefererCheck: true})
	if tg.port == 80 {
		t.Fatal("the simulator must listen on another port than 80 for this test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cl := newClient(Options{})
	if _, err := cl.Command(ctx, tg, "Status 2"); err != nil {
		t.Fatalf("Command: %v", err)
	}
	if _, err := cl.DownloadConfig(ctx, tg); err != nil {
		t.Fatalf("DownloadConfig: %v", err)
	}
	if err := upload(uploader(t, Options{}), tg, simImage(t, "tasmota32.bin", "16.1.0")); err != nil {
		t.Fatalf("UploadFirmware: %v", err)
	}
	waitBoots(t, c, 1)
}

// Why (#1456): devices are often stored by a DNS name with a domain (plug.home.internal for the Tasmota hostname
// plug). The firmware compares the Referer with its own hostname and IP, so the Referer must name the IP the name
// resolves to, not the stored name: otherwise the next Tasmota release refuses the whole fleet.
func TestRefererOfADeviceStoredByNameIsItsIP(t *testing.T) {
	_, sim := uploadSim(t, simulator.DeviceSpec{RefererCheck: true})
	tg := TargetFor(model.Device{ID: 7, Address: "localhost", Port: sim.port}) // resolves to the device's 127.0.0.1
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := newClient(Options{}).Command(ctx, tg, "Status 2"); err != nil {
		t.Fatalf("Command to a device stored by name: %v", err)
	}
}

// Why (#1456, GHSA-v6w4-vfv4-g4jr): the device accepts only "http://<its hostname or IP>/". The header names the IPv4
// address a stored name resolves to (the address the device has, and what it compares), never the port, never a
// user or password, and falls back to the stored host when no IPv4 address is known.
func TestRefererHeader(t *testing.T) {
	const pass = "s3cret-pass"
	answer := func(ips ...string) lookupFunc {
		return func(context.Context, string, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, ip := range ips {
				out = append(out, netip.MustParseAddr(ip))
			}
			return out, nil
		}
	}
	noLookup := func(t *testing.T) lookupFunc {
		return func(context.Context, string, string) ([]netip.Addr, error) {
			t.Error("an IP address must not be looked up")
			return nil, nil
		}
	}
	for _, tc := range []struct {
		name   string
		dev    model.Device
		lookup func(*testing.T) lookupFunc
		want   string
	}{
		{"name with a domain", model.Device{Address: "plug.home.internal"},
			func(*testing.T) lookupFunc { return answer("fd00::5", "10.0.0.5") }, "http://10.0.0.5/"},
		{"name with a domain on another port", model.Device{Address: "plug.home.internal", Port: 8080},
			func(*testing.T) lookupFunc { return answer("10.0.0.5") }, "http://10.0.0.5/"},
		{"IPv4 in IPv6 form", model.Device{Address: "plug.home.internal"},
			func(*testing.T) lookupFunc { return answer("::ffff:10.0.0.6") }, "http://10.0.0.6/"},
		{"IP address on another port", model.Device{Address: "10.0.0.5", Port: 8080}, noLookup, "http://10.0.0.5/"},
		{"IP address with credentials", model.Device{Address: "10.0.0.5", HTTPUser: "admin", HTTPPassword: pass}, noLookup, "http://10.0.0.5/"},
		{"IPv6 address stays well-formed", model.Device{Address: "fd00::5", Port: 8080}, noLookup, "http://[fd00::5]/"},
		{"lookup fails", model.Device{Address: "plug.home.internal", Port: 8080},
			func(*testing.T) lookupFunc {
				return func(context.Context, string, string) ([]netip.Addr, error) { return nil, errors.New("no such host") }
			}, "http://plug.home.internal/"},
		{"no IPv4 address", model.Device{Address: "plug", HTTPPassword: pass},
			func(*testing.T) lookupFunc { return answer() }, "http://plug/"},
	} {
		got := refererFor(context.Background(), TargetFor(tc.dev), tc.lookup(t))
		if got != tc.want {
			t.Errorf("%s: Referer %q, want %q", tc.name, got, tc.want)
		}
		if strings.Contains(got, pass) || strings.Contains(got, "@") || strings.Contains(got, ":8080") {
			t.Errorf("%s: the Referer carries a port or credentials: %q", tc.name, got)
		}
	}
}

// natClient resolves every name to 192.0.2.1, an address that is not the device's own: the device is reached
// through NAT or a proxy, as some homes do. The Referer then cannot match and the device stays silent.
func natClient(o Options) *httpClient {
	c := newClient(o).(*httpClient) //nolint:forcetypeassert // the production client
	c.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	}
	return c
}

// refusedTarget reaches the simulated device by a name ("localhost") that natClient resolves to an address other
// than the device's own IP, as through NAT. The Referer then cannot match and the device stays silent.
func refusedTarget(t *testing.T, password string) Target {
	t.Helper()
	_, tg := uploadSim(t, simulator.DeviceSpec{RefererCheck: true, Password: password})
	return TargetFor(model.Device{ID: 7, Address: "localhost", Port: tg.port, HTTPPassword: password})
}

// Why: a refusal looks like a dead device (the connection closes without a
// reply), which sent users hunting for network problems. The error must name
// the cause and the fix, yet stay an ErrUnreachable for every caller that
// handles unreachable devices.
func TestClientNamesTheRefererRefusal(t *testing.T) {
	tg := refusedTarget(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := natClient(Options{}).Command(ctx, tg, "Status 2")
	if !errors.Is(err, ErrHTTPAPIRefused) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Command: want ErrHTTPAPIRefused wrapping ErrUnreachable, got %v", err)
	}
	// the text reaches job notes and logs: the one wording of the tile and the buttons, with the fix (#659)
	if !strings.Contains(err.Error(), APIOffName) || !strings.Contains(err.Error(), APIOffFix) || strings.Contains(err.Error(), "likely refuses") {
		t.Errorf("the message must name the cause and tell the fix: %v", err)
	}
}

// Why: an EOF alone is also what a dropped link or a crashing device looks
// like; blaming SetOption128 then would send people to the wrong place. The
// SO128 hint needs proof that the device is up (its main page answers).
func TestDroppedCommandWithDeadMainPageIsNotReportedAsRefererRefusal(t *testing.T) {
	// A listener that accepts and closes at once: /cm and / both end in EOF.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = conn.Close() // deliberate: the peer answers nothing
		}
	}()
	_, ps, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(ps)
	tg := TargetFor(model.Device{ID: 8, Address: "127.0.0.1", Port: port})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = newClient(Options{}).Command(ctx, tg, "Status 2")
	if err == nil || errors.Is(err, ErrHTTPAPIRefused) || !errors.Is(err, ErrUnreachable) {
		t.Errorf("want plain ErrUnreachable, got %v", err)
	}
}

// Why: OtaUrl/Upgrade lose replies legitimately and the OTA engine probes after
// them (safety rule 3); the client must not add its own follow-up request or
// reinterpret that error.
func TestUpgradeNoReplyKeepsThePlainError(t *testing.T) {
	tg := refusedTarget(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := natClient(Options{}).Command(ctx, tg, "Upgrade 1")
	if err == nil || errors.Is(err, ErrHTTPAPIRefused) || !errors.Is(err, ErrUnreachable) {
		t.Errorf("want plain ErrUnreachable, got %v", err)
	}
	err = upload(natClient(Options{}), tg, simImage(t, "tasmota32.bin", "16.1.0"))
	if err == nil || errors.Is(err, ErrHTTPAPIRefused) || !errors.Is(err, ErrUnreachable) {
		t.Errorf("upload: want plain ErrUnreachable, got %v", err)
	}
}

// Why: only a refused GET is certain to have executed nothing. A cut or lost
// reply of the upload POST may mean the device flashes; it must not be
// reported as "refused, set SO128", or the caller would treat it as safe.
func TestLostUploadReplyIsNotReportedAsRefererRefusal(t *testing.T) {
	_, tg := uploadSim(t, simulator.DeviceSpec{Faults: []simulator.Fault{{Kind: simulator.FaultUploadCut}}})
	err := upload(uploader(t, Options{}), tg, simImage(t, "tasmota32.bin", "16.1.0"))
	if err == nil || errors.Is(err, ErrHTTPAPIRefused) {
		t.Errorf("want a non-refusal error, got %v", err)
	}
}

// Why: safety rule 3. After OtaUrl or Upgrade the client must not send any
// request of its own; the OTA engine probes. The follow-up GET / exists only
// for status-class commands, so this pins the exclusion (reordering the
// condition would leave every other test green).
func TestOnlyStatusCommandsGetTheMainPageFollowUp(t *testing.T) {
	var root atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			root.Add(1)
			_, _ = w.Write([]byte("ok"))
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close() // deliberate: a /cm that answers nothing
		}
	}))
	defer srv.Close()
	tg := target(t, srv, 9, "", "")
	c := newClient(Options{})
	for _, cmnd := range []string{"Upgrade 1", "OtaUrl http://x/y.bin", "otaurl", "upgrade"} {
		_, err := c.Command(context.Background(), tg, cmnd)
		if errors.Is(err, ErrHTTPAPIRefused) || !errors.Is(err, ErrUnreachable) {
			t.Errorf("%s: want plain ErrUnreachable, got %v", cmnd, err)
		}
	}
	if n := root.Load(); n != 0 {
		t.Fatalf("%d requests to / after OTA commands, want none", n)
	}
	if _, err := c.Command(context.Background(), tg, "Status 2"); !errors.Is(err, ErrHTTPAPIRefused) || root.Load() != 1 {
		t.Errorf("Status 2: want a refusal after exactly one GET /, got %v after %d", err, root.Load())
	}
}

// Why (#1062): TasmoFleet sends the Referer Tasmota checks, so adding the device by its own IP or hostname always
// ends the refusal and weakens nothing. SetOption128 1 instead switches off the Referer check, Tasmota's CSRF guard:
// on a device without a web password any page in a browser on the LAN can then send commands to it. The hint must
// never offer that first, and never without the web password.
func TestAPIOffFixLeadsWithTheOwnAddressAndNamesTheTradeOff(t *testing.T) {
	addr := strings.Index(APIOffFix, "own IP or hostname")
	so := strings.Index(APIOffFix, "SetOption128 1")
	if addr < 0 {
		t.Fatalf("the fix must name adding the device by its own IP or hostname: %q", APIOffFix)
	}
	if so >= 0 && so < addr {
		t.Errorf("the fix offers SetOption128 1 before the own address: %q", APIOffFix)
	}
	if so >= 0 && (!strings.Contains(APIOffFix, "Referer check") || !strings.Contains(APIOffFix, "web password")) {
		t.Errorf("SetOption128 1 must come with its trade-off (Referer check off, web password advised): %q", APIOffFix)
	}
}
