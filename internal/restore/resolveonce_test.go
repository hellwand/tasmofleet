package restore

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/testutil/flipdns"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// hostSeen is one of the two hosts behind the changing DNS answer (flipdns.Pair). It records every request it gets and
// hands it on to the same simulated device, so both hosts are the device and only the address a request went to
// differs.
type hostSeen struct {
	proxy http.Handler
	mu    sync.Mutex
	got   []string // "Status 5", "GET /rs", "POST /u2", ...
}

func newHostSeen(device string) *hostSeen {
	p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: device})
	p.ErrorLog = log.New(io.Discard, "", 0) // a restarting device refuses connections for a moment; the client sees a 502
	return &hostSeen{proxy: p}
}

func (h *hostSeen) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	what := r.Method + " " + r.URL.Path
	if c := r.URL.Query().Get("cmnd"); c != "" {
		what = c
	}
	h.mu.Lock()
	h.got = append(h.got, what)
	h.mu.Unlock()
	h.proxy.ServeHTTP(w, r)
}

func (h *hostSeen) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.got...)
}

// Why (#1530, R14, R5): a restore over HTTP sends the stored web login and a dump that holds the Wi-Fi, MQTT and web
// passwords. For a device stored by hostname the restore resolves the name once when it starts, and the identity checks,
// BootCount, the safety and verification backups (GET /dl with the stored login) and the upload (GET /rs, POST /u2) all
// go to that one IP, so a DNS answer that changes during the run cannot carry any of them to a host that was never
// checked.
func TestARestoreOverHTTPSendsItsChecksAndUploadOnlyToTheAddressItResolvedAtTheStart(t *testing.T) {
	flipdns.Start(t) // before the clients are built, so they dial through it; not parallel: it replaces the resolver
	e := newFlow(t, "15.6.0")
	a := e.dumpBackup(t, e.dumpA) // the device is still stored by IP here
	e.sim.SetConfigDump(e.dumpB)
	device := net.JoinHostPort(e.device.Address, strconv.Itoa(e.device.Port))
	first, second := newHostSeen(device), newHostSeen(device)
	port := flipdns.Pair(t, first, second)
	dev, err := e.st.GetDevice(t.Context(), e.dev)
	if err != nil {
		t.Fatal(err)
	}
	dev.Address, dev.Port, dev.HTTPPassword = "plug.restore.test", port, "stored-web-password"
	if err := e.st.UpdateDevice(t.Context(), dev); err != nil {
		t.Fatal(err)
	}

	job, err := e.m.Start(t.Context(), "alice", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done := e.finish(t, job.ID); done.State != store.RestoreDone || !done.Verified {
		t.Fatalf("job: %+v", done)
	}
	if got := second.requests(); len(got) != 0 {
		t.Errorf("the host the name resolved to after the start got %q from the restore: its checks, a backup or its upload left the address it resolved", got)
	}
	if slices.Contains(second.requests(), "GET /dl") {
		t.Error("the safety or verification backup fetched the dump, with the stored login, from the host the name resolved to later")
	}
	got := first.requests()
	for _, want := range []string{"Status 5", "Status 1", "GET /dl", "GET /rs", "POST /u2"} {
		if !slices.Contains(got, want) {
			t.Errorf("the address the restore resolved at its start got %q, want %q among them", got, want)
		}
	}
}

// Why (#1530, R36, R14): a restore over MQTT whose backup changes the MQTT connection proves the restart over HTTP when
// the old topic goes silent, and its verification backup then runs over HTTP (GET /dl with the stored web login). The
// identity check before it proved the one IP the start resolved, so that backup must go to that resolved device
// (BackupOf, its Address the IP StartWith resolved), not by device ID or a fresh read of the stored record, which name
// whatever the inventory says by then. The safety backup before the upload still runs over MQTT and goes by device ID,
// as every backup over MQTT does. Both cases move the stored address to another host during the upload: a device
// stored by name (the resolved IP differs from what is stored) and one stored by IP with no DNS involved, where only a
// target taken from the start, not a stale or re-read one, still names the host the identity check proved.
func TestTheVerificationBackupOfAnMQTTRestoreProvedOverHTTPGoesToTheResolvedIP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored func(e *flowEnv) string // the address the inventory holds when the restore starts
	}{
		// localhost: the safety backup of this rig goes by device ID over plain HTTP and dials the stored name.
		{"stored by name", func(*flowEnv) string { return "localhost" }},
		{"stored by IP, no DNS", func(e *flowEnv) string { return e.device.Address }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newFlowWith(t, "15.6.0", topicDecoder{topic: "some-other-topic"})
			a := e.dumpBackup(t, e.dumpA)
			e.sim.SetConfigDump(e.dumpB)
			dev, err := e.st.GetDevice(t.Context(), e.dev)
			if err != nil {
				t.Fatal(err)
			}
			dev.Address = tc.stored(e)
			if err := e.st.UpdateDevice(t.Context(), dev); err != nil {
				t.Fatal(err)
			}
			u := &silencingUploader{fakeUploader: &fakeUploader{e: e, apply: true}}
			m := e.mqttManager(t, u.fakeUploader, transport.MQTT)
			// After the identity checks and the safety backup, the inventory moves the device to another host (a new
			// DHCP lease, an edit): the verification backup must still go to the IP the start resolved and proved.
			m.o.Uploader = &movingUploader{silencingUploader: u, move: func() {
				moved := dev
				moved.Address = "127.0.0.2"
				if err := e.st.UpdateDevice(context.WithoutCancel(t.Context()), moved); err != nil {
					t.Error(err)
				}
			}}
			var resolvedMu sync.Mutex
			var resolved []string
			// The name stands for the simulator's one IP (localhost may also answer ::1); an IP literal resolves to
			// itself as in production. Every answer is recorded: it is the IP the start resolved.
			m.o.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
				ips, err := resolveHost(ctx, host)
				if host == "localhost" {
					ips, err = []netip.Addr{netip.MustParseAddr(e.device.Address)}, nil
				}
				if err != nil {
					return nil, err
				}
				resolvedMu.Lock()
				defer resolvedMu.Unlock()
				for _, ip := range ips {
					resolved = append(resolved, ip.String())
				}
				return ips, nil
			}
			var mu sync.Mutex
			var order []string
			e.hb.hook = func(int) { mu.Lock(); order = append(order, "byID"); mu.Unlock() }
			e.hb.hookOf = func(int) { mu.Lock(); order = append(order, "resolved"); mu.Unlock() }
			job, err := m.Start(t.Context(), "alice", a.ID)
			if err != nil {
				t.Fatal(err)
			}
			done := e.finish(t, job.ID)
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"byID", "resolved"}; !slices.Equal(order, want) {
				t.Errorf("backups %v, want %v: the safety backup over MQTT by device ID, then the verification over HTTP to the IP the identity check proved", order, want)
			}
			resolvedMu.Lock()
			defer resolvedMu.Unlock()
			if len(resolved) != 1 || resolved[0] != e.device.Address {
				t.Fatalf("the start resolved %q, want the one IP %s", resolved, e.device.Address)
			}
			e.hb.mu.Lock()
			defer e.hb.mu.Unlock()
			if len(e.hb.ofSrc) != 1 {
				t.Fatalf("%d backups of the resolved device, want the verification backup alone", len(e.hb.ofSrc))
			}
			if src := e.hb.ofSrc[0]; src.Address != resolved[0] || src.Port != e.device.Port {
				t.Errorf("the verification backup fetched the dump, with the stored login, from %s:%d, want the IP the start resolved and the identity check proved, %s:%d", src.Address, src.Port, resolved[0], e.device.Port)
			}
			if done.State != store.RestoreDone || !done.Verified {
				t.Errorf("job: %+v: the device restarted with the backup", done)
			}
		})
	}
}

// movingUploader runs move before the upload: the stored record changes after the identity checks and the safety
// backup, before the verification.
type movingUploader struct {
	*silencingUploader
	move func()
}

func (u *movingUploader) UploadConfig(ctx context.Context, t tasmota.Target, dump []byte, bind transport.UploadBinding) error {
	u.move()
	return u.silencingUploader.UploadConfig(ctx, t, dump, bind)
}

// Why (#1530, R21): Replace device sends the entry's dump, with the passwords in it, to the board the admin names by
// its address, which may be a hostname. The job resolves the name once when it starts and binds that IP to the MAC the
// preview showed; the board's backup, the MAC checks and the upload go there, so a DNS answer that changes during the
// job cannot carry any of it to another host. The old entry is stored by IP, so only the board's name is looked up.
func TestReplaceSendsNothingToTheHostTheBoardsNameResolvesToLater(t *testing.T) {
	flipdns.Start(t) // before the clients are built, so they dial through it; not parallel: it replaces the resolver
	e := newReplaceFlow(t, "15.6.0", "15.6.0", simulator.ProfileESP8266_4M)
	e.dumpBackup(t, e.dumpA)
	e.newSim.SetConfigDump(e.dumpB)
	e.breakOld(t)
	board := net.JoinHostPort(e.newHost, strconv.Itoa(e.newPort))
	first, second := newHostSeen(board), newHostSeen(board)
	port := flipdns.Pair(t, first, second)
	req := e.req(0)
	req.Address, req.Port = "spare.replace.test", port

	job, err := e.m.StartReplace(t.Context(), "alice", req, StartOptions{ExpectMAC: e.newMAC, AllowUnknownFamily: true})
	if err != nil {
		t.Fatal(err)
	}
	if done := e.finish(t, job.ID); done.State != store.RestoreDone || !done.Verified {
		t.Fatalf("job: %+v", done)
	}
	if got := second.requests(); len(got) != 0 {
		t.Errorf("the host the board's name resolved to after the start got %q: the job left the IP bound to the previewed MAC", got)
	}
	got := first.requests()
	for _, want := range []string{"Status 5", "GET /dl", "GET /rs", "POST /u2"} {
		if !slices.Contains(got, want) {
			t.Errorf("the board's IP got %q, want %q among them", got, want)
		}
	}
}
