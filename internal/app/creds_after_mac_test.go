package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// #1409, CLAUDE.md safety rule 4 (device credentials): the identity checks of the background reads (VerifyAddress, the
// check of VerifyRead and of verifyAndPin) and ReadNet asked their Status 5 with the stored web user and password, so
// whatever host holds the stored address now (a DHCP lease handed to another device, any host on the network) received
// the device's web password in clear before its MAC was compared. A forged restart message every 30 s made that 2880
// requests a day. The check must ask the way the identity probe (probeAddress) and transport.AskMAC ask: without the
// credentials first, and with them only after a 401 from the host, so a host that needs no password never sees them
// and a host that demands one sees them in this one command at most, before its MAC is compared; a device that
// answered without a password gets none on the reads that follow it.
//
// The tests drive the real router and the real HTTP client as openServices wires them (the prober's Client is the
// router's raw HTTP client, Reads the router) against a loopback host the test starts, which records the credentials
// of every request it receives.

const credsPassword = "stored-pw"

// credsHost is the host at a stored device's address: it reports mac in Status 5 and, when password is set, refuses
// every request without it with Tasmota's 401 (xdrv_01_9_webserver.ino HandleHttpCommand).
type credsHost struct {
	mac, password string
	// hang leaves every request that carries the right password unanswered until the client gives up.
	hang bool

	mu   sync.Mutex
	reqs []credsReq
}

type credsReq struct {
	cmnd  string
	creds bool // the request carried a web user or password (Basic auth, or the legacy user/password parameters)
}

func (h *credsHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	_, pass, basic := r.BasicAuth()
	cmnd := q.Get("cmnd")
	h.mu.Lock()
	h.reqs = append(h.reqs, credsReq{cmnd: cmnd, creds: basic || q.Has("user") || q.Has("password")})
	h.mu.Unlock()
	if h.hang && h.password != "" && pass == h.password {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second): // bounded: the client's timeout ends it long before
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if h.password != "" && pass != h.password {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"WARNING":"Need user=<username>&password=<password>"}`)) // test host: the client reads the status
		return
	}
	var body string
	switch cmnd {
	case "Status 5":
		body = `{"StatusNET":{"Hostname":"plug","IPAddress":"192.0.2.7","Gateway":"192.0.2.1","Subnetmask":"255.255.255.0","Mac":"` + h.mac + `"}}`
	case "Status 11":
		body = `{"StatusSTS":{"Wifi":{"SSId":"IoT","BSSId":"AA:BB:CC:00:00:01","Channel":6}}}`
	default:
		body = `{"Command":"Unknown"}`
	}
	_, _ = w.Write([]byte(body)) // test host: the client reads the status
}

func (h *credsHost) log() []credsReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]credsReq(nil), h.reqs...)
}

func (h *credsHost) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reqs = nil
}

type credsRig struct {
	p      *Prober
	router *transport.Router
	st     *store.SQLite
	d      model.Device
	host   *credsHost
}

// newCredsRig stores a device (stored MAC storedMAC, web password credsPassword unless open) at a loopback host that
// reports mac and demands hostPassword, and wires the prober as openServices does. No MQTT channel: the router's
// routed calls go to the address, as for a device MQTT does not serve.
func newCredsRig(t *testing.T, mac, hostPassword string, open bool) *credsRig {
	t.Helper()
	return newCredsRigWith(t, &credsHost{mac: mac, password: hostPassword}, open, 5*time.Second, nil)
}

// newCredsRigWith is newCredsRig with the host, the HTTP client's timeout and a change to the stored device (edit, may
// be nil) given.
func newCredsRigWith(t *testing.T, h *credsHost, open bool, timeout time.Duration, edit func(*model.Device)) *credsRig {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "t.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // temp DB
	d := model.Device{Name: "plug", Address: u.Hostname(), Port: port, MAC: storedMAC, MACs: []string{storedMAC}}
	if !open {
		d.HTTPUser, d.HTTPPassword = "admin", credsPassword
	}
	if edit != nil {
		edit(&d)
	}
	if d.ID, err = st.CreateDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if d, err = st.GetDevice(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	// The loopback host must be inside the device networks: a refused address (ErrForbiddenAddr) sends nothing at all,
	// which would make every case pass without showing anything.
	nets := tasmota.NewNetworkSet([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	router := transport.NewRouter(transport.Options{HTTP: tasmota.NewHTTPClient(tasmota.Options{Networks: nets, Timeout: timeout}), Devices: st})
	p := &Prober{Client: router.HTTPOnly(), Reads: router, Devices: st, Gap: time.Millisecond}
	return &credsRig{p: p, router: router, st: st, d: d, host: h}
}

// credsCallers are the ways the background reads ask the identity check (and ReadNet, whose Status 5 is its check).
// followUps says whether the caller's reads after the check are part of #1409 (ReadNet's Status 11); the broker read's
// reads after verifyAndPin and the reads before VerifyRead are not, and the test clears what they sent.
var credsCallers = []struct {
	name      string
	followUps bool
	run       func(t *testing.T, g *credsRig) error
}{
	{"VerifyAddress", true, func(t *testing.T, g *credsRig) error { return g.p.VerifyAddress(t.Context(), g.d) }},
	{"VerifyRead through the router", true, func(t *testing.T, g *credsRig) error {
		// The read it vouches for (a Settings or policy read) went to the address; what that read sent is not the
		// check's, so the host's record starts after it.
		ctx, read := transport.WithTrace(t.Context())
		if _, err := g.router.Command(ctx, tasmota.TargetFor(g.d), "Status 11"); err != nil {
			t.Fatalf("the read before the check failed: %v", err)
		}
		g.host.reset()
		return g.p.VerifyRead(t.Context(), g.d, read)
	}},
	{"VerifyRead without a router", true, func(t *testing.T, g *credsRig) error {
		g.p.Reads = nil // the command line: the reads went to the address by the prober's own client
		_, read := transport.WithTrace(t.Context())
		return g.p.VerifyRead(t.Context(), g.d, read)
	}},
	{"ReadBroker (verifyAndPin)", false, func(t *testing.T, g *credsRig) error { return g.p.ReadBroker(t.Context(), g.d.ID) }},
	{"ReadNet", true, func(t *testing.T, g *credsRig) error { return g.p.ReadNet(t.Context(), g.d.ID) }},
}

// checkAsks are the requests up to and including the last Status 5: the check, without what the caller read after it.
func checkAsks(reqs []credsReq) []credsReq {
	last := -1
	for i, r := range reqs {
		if r.cmnd == "Status 5" {
			last = i
		}
	}
	return reqs[:last+1]
}

func withCreds(reqs []credsReq) (n int) {
	for _, r := range reqs {
		if r.creds {
			n++
		}
	}
	return n
}

// Why (#1409, safety rule 4): a host at the stored address that reports another MAC and asks for no password is not
// the device and has no reason to receive its web password. Before the fix every caller sent Status 5 with it.
func TestAForeignHostWithoutAPasswordNeverReceivesTheStoredCredentials(t *testing.T) {
	for _, c := range credsCallers {
		t.Run(c.name, func(t *testing.T) {
			g := newCredsRig(t, otherMAC, "", false)
			err := c.run(t, g)
			if err == nil {
				t.Fatal("another device's answer was accepted")
			}
			reqs := g.host.log()
			if len(reqs) == 0 {
				t.Fatal("nothing reached the host: the test shows nothing")
			}
			if n := withCreds(reqs); n != 0 {
				t.Errorf("%d of %d requests carried the stored credentials to a host that is not the device: %+v", n, len(reqs), reqs)
			}
			if len(checkAsks(reqs)) != len(reqs) {
				t.Errorf("the refused host was asked more after its Status 5: %+v", reqs)
			}
			if got, _ := g.st.GetDevice(t.Context(), g.d.ID); got.Net.IP != "" {
				t.Errorf("facts of another device were stored: %+v", got.Net)
			}
		})
	}
}

// Why (#1409): the stored device with a web password must keep working: its first Status 5 goes without the password,
// gets the 401, and exactly one Status 5 carries the password; the check passes. The router's HTTP memory holds no
// failure afterwards, so a device with a password is not left looking as if it refused its password.
func TestTheStoredDeviceWithAPasswordStillPassesTheCheck(t *testing.T) {
	for _, c := range credsCallers {
		t.Run(c.name, func(t *testing.T) {
			g := newCredsRig(t, storedMAC, credsPassword, false)
			if err := c.run(t, g); err != nil {
				t.Fatalf("the stored device was refused: %v", err)
			}
			reqs := g.host.log()
			if len(reqs) < 2 || reqs[0] != (credsReq{"Status 5", false}) || reqs[1] != (credsReq{"Status 5", true}) {
				t.Fatalf("want Status 5 without the credentials, then once with them; got %+v", reqs)
			}
			if n := withCreds(checkAsks(reqs)); n != 1 {
				t.Errorf("%d Status 5 carried the credentials, want exactly one: %+v", n, reqs)
			}
			if kind, _, had := g.router.Memory().HTTPFailure(g.d.ID); had {
				t.Errorf("the router still remembers an HTTP failure (%s) after the device answered", kind)
			}
		})
	}
}

// Why (#1409): a host that demands a password cannot show its MAC without it (Tasmota answers /cm with 401 and runs
// nothing), so it receives the password once, in the Status 5 that shows its MAC, and nothing after the refusal.
func TestAForeignHostThatDemandsAPasswordGetsItOnceAndNothingAfter(t *testing.T) {
	for _, c := range credsCallers {
		t.Run(c.name, func(t *testing.T) {
			g := newCredsRig(t, otherMAC, credsPassword, false)
			if err := c.run(t, g); err == nil {
				t.Fatal("another device's answer was accepted")
			}
			reqs := g.host.log()
			if len(reqs) == 0 || reqs[0].creds {
				t.Fatalf("the first request carried the credentials: %+v", reqs)
			}
			if n := withCreds(reqs); n != 1 {
				t.Errorf("%d requests carried the credentials, want exactly one: %+v", n, reqs)
			}
			if last := reqs[len(reqs)-1]; last != (credsReq{"Status 5", true}) {
				t.Errorf("the host was asked after its refused Status 5: %+v", reqs)
			}
		})
	}
}

// Why (#1409): the stored device without a web password answers without one, so nothing it is asked carries the stored
// credentials (stale ones, or ones for a device that has none now): not the check, and not ReadNet's Status 11 after
// it. The check passes and ReadNet stores the facts.
func TestTheStoredDeviceWithoutAPasswordGetsNoCredentials(t *testing.T) {
	for _, c := range credsCallers {
		t.Run(c.name, func(t *testing.T) {
			g := newCredsRig(t, storedMAC, "", false)
			if err := c.run(t, g); err != nil {
				t.Fatalf("the stored device was refused: %v", err)
			}
			reqs := g.host.log()
			if !c.followUps {
				reqs = checkAsks(reqs)
			}
			if len(reqs) == 0 {
				t.Fatal("nothing reached the host: the test shows nothing")
			}
			if n := withCreds(reqs); n != 0 {
				t.Errorf("%d requests carried the credentials to a device that needs none: %+v", n, reqs)
			}
		})
	}
	t.Run("ReadNet stores the facts", func(t *testing.T) {
		g := newCredsRig(t, storedMAC, "", false)
		if err := g.p.ReadNet(t.Context(), g.d.ID); err != nil {
			t.Fatal(err)
		}
		got, err := g.st.GetDevice(t.Context(), g.d.ID)
		if err != nil || got.Net.IP != "192.0.2.7" || got.Net.SSID != "IoT" {
			t.Fatalf("Net = %+v, err = %v", got.Net, err)
		}
		if reqs := g.host.log(); fmt.Sprint(reqs) != fmt.Sprint([]credsReq{{"Status 5", false}, {"Status 11", false}}) {
			t.Errorf("requests = %+v, want Status 5 and Status 11, both without credentials", reqs)
		}
	})
}

// Why (#1409): the ask without the password is a plain address check. Its 401 must not reach the router's HTTP memory
// as "the device refused its web password": that password was never sent, and only an answer to the credentialed ask
// would clear the entry. When that ask goes unanswered (a timeout, a caller that gave up) the device would look for the
// memory's TTL as if it refused its password: the transport panel says so, and an update of a device without MQTT is
// refused. A timeout itself is recorded by nothing (T8), so after the check nothing may be remembered.
func TestAnUnansweredCredentialedCheckLeavesNoRefusedPasswordBehind(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(t *testing.T, g *credsRig) error
	}{
		{"VerifyAddress", func(t *testing.T, g *credsRig) error { return g.p.VerifyAddress(t.Context(), g.d) }},
		{"ReadNet", func(t *testing.T, g *credsRig) error { return g.p.ReadNet(t.Context(), g.d.ID) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newCredsRigWith(t, &credsHost{mac: storedMAC, password: credsPassword, hang: true}, false, 300*time.Millisecond, nil)
			if err := c.run(t, g); err == nil {
				t.Fatal("the check passed although the credentialed Status 5 went unanswered")
			}
			if reqs := g.host.log(); fmt.Sprint(reqs) != fmt.Sprint([]credsReq{{"Status 5", false}, {"Status 5", true}}) {
				t.Fatalf("requests = %+v, want Status 5 without the credentials, then once with them", reqs)
			}
			if kind, _, had := g.router.Memory().HTTPFailure(g.d.ID); had {
				t.Errorf("the router remembers %q for a device whose password was never refused", kind)
			}
		})
	}
}

// Why (#1409, #804): the check of a device with a web password goes to the address, and only there. Through the router
// the 401 of the ask without the password is an HTTP failure, and a routed ask would be answered on the topic, where one
// reply is whichever device answered first and vouches for nothing. The prober decided the device is read over HTTP,
// while the router would read it over MQTT (its facts changed since): the check must still be one Status 5 without the
// password and one with it at the address, nothing on the topic. A wrong stored password (401 twice) ends in the
// HTTP refusal, not in an answer on the topic.
func TestTheCheckOfADeviceWithAPasswordStaysAtTheAddress(t *testing.T) {
	setup := func(t *testing.T, hostPassword string) (*credsRig, *sharedTopic) {
		t.Helper()
		g := newCredsRigWith(t, &credsHost{mac: storedMAC, password: hostPassword}, false, 5*time.Second, func(d *model.Device) {
			d.Topic, d.MQTT, d.MQTTHost, d.MQTTPort = "plug", model.MQTTOurs, "mqtt.home", 1883
			d.Identity = model.Identity{Version: "15.1.0", Variant: "tasmota", Family: "esp8266"}
		})
		facts := routerFacts(g.st, g.router, g.d.ID, "Online")
		g.router.SetFacts(facts)
		topic := &sharedTopic{}
		g.router.SetMQTT(topic)
		if !(&runtime{facts: facts}).readsOverMQTT(t.Context(), g.d) {
			t.Fatal("the router does not read the device over MQTT: the rig does not show the case it is about")
		}
		g.p.Topics = g.router.TopicTaken()
		g.p.ReadsOverMQTT = func(context.Context, model.Device) bool { return false } // decided before the facts changed
		return g, topic
	}
	callers := []struct {
		name string
		run  func(t *testing.T, g *credsRig) error
	}{
		{"verifyAndPin", func(t *testing.T, g *credsRig) error {
			ctx, err := g.p.verifyAndPin(t.Context(), g.d)
			if path, ok := transport.PathFrom(ctx); err == nil && (!ok || path != transport.HTTP) {
				t.Errorf("the reads after the check are pinned to %v (%v), want HTTP, where the check was answered", path, ok)
			}
			return err
		}},
		{"ReadNet", func(t *testing.T, g *credsRig) error { return g.p.ReadNet(t.Context(), g.d.ID) }},
	}
	for _, c := range callers {
		t.Run(c.name+": the stored password", func(t *testing.T) {
			g, topic := setup(t, credsPassword)
			if err := c.run(t, g); err != nil {
				t.Fatalf("the stored device was refused: %v", err)
			}
			if reqs := checkAsks(g.host.log()); fmt.Sprint(reqs) != fmt.Sprint([]credsReq{{"Status 5", false}, {"Status 5", true}}) {
				t.Errorf("check at the address = %+v, want Status 5 without the credentials, then once with them", reqs)
			}
			if slices.Contains(topic.asked(), "Status 5") {
				t.Errorf("asked %v on the topic: the check left the address", topic.asked())
			}
		})
		t.Run(c.name+": a wrong stored password", func(t *testing.T) {
			g, topic := setup(t, "another-pw")
			if err := c.run(t, g); !errors.Is(err, tasmota.ErrAuth) {
				t.Errorf("err = %v, want the HTTP refusal of the password", err)
			}
			if reqs := g.host.log(); fmt.Sprint(reqs) != fmt.Sprint([]credsReq{{"Status 5", false}, {"Status 5", true}}) {
				t.Errorf("requests at the address = %+v, want Status 5 without the credentials, then once with them", reqs)
			}
			if asked := topic.asked(); len(asked) != 0 {
				t.Errorf("asked %v on the topic after the address refused the password", asked)
			}
		})
	}
}
