package builder

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderd"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

const testToken = "0123456789abcdef0123456789abcdef-token"

var ctx = context.Background()

// fakeSource writes the sample files a Tasmota tree has, so builderd can place the profile files, and the
// version header a development build reads (16.0.0.1); every tree reports the same commit.
type fakeSource struct{}

func (fakeSource) Fetch(_ context.Context, _, dir string, _ io.Writer) error {
	for p, content := range map[string]string{
		"tasmota/user_config_override_sample.h": "", "platformio_tasmota_cenv_sample.ini": "",
		"tasmota/include/local_ca_descriptor_sample.h": "", "tasmota/include/local_ca_data_sample.h": "",
		"tasmota/include/tasmota_version.h": "const uint32_t TASMOTA_VERSION = 0x10000001;   // 16.0.0.1\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (fakeSource) Commit(context.Context, string) (string, error) {
	return "0123456789abcdef0123456789abcdef01234567", nil
}

// fakeRunner is "pio run": it echoes the placed override file (as a failing compile would) and writes
// build_output/firmware/<env>.bin from a header fixture padded to 1 KiB. gate, when set, holds the build until
// it is closed or the build is cancelled.
type fakeRunner struct {
	mu    sync.Mutex
	hdr   string // fixture file name, e.g. tasmota.bin.gz.hdr
	stamp string // written into the padding; "" = the same bytes every time
	gate  chan struct{}
	fail  bool
}

func (f *fakeRunner) Run(ctx context.Context, dir string, argv, _ []string, out io.Writer) error {
	f.mu.Lock()
	hdr, stamp, gate, fail := f.hdr, f.stamp, f.gate, f.fail
	f.mu.Unlock()
	env := argv[slices.Index(argv, "-e")+1]
	override, _ := os.ReadFile(filepath.Join(dir, "tasmota", "user_config_override.h")) //nolint:gosec // test tree
	_, _ = fmt.Fprintf(out, "Compiling %s\n%s", env, override)
	_, _ = fmt.Fprint(out, "xtensa-gcc -DSTA_PASS1=\\\"wifi-secret-1\\\" -c x.c\n")
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail {
		_, _ = fmt.Fprint(out, "error: 'x' undeclared\n")
		return fmt.Errorf("exit 1")
	}
	h, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "firmware-headers", hdr))
	if err != nil {
		return err
	}
	img := make([]byte, 1100)
	copy(img, h)
	copy(img[600:], stamp)
	if err := os.MkdirAll(filepath.Join(dir, "build_output", "firmware"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "build_output", "firmware", env+".bin"), img, 0o600)
}

func (f *fakeRunner) set(fn func(*fakeRunner)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// counter counts the requests a test server got, by method and with the token they carried.
type counter struct {
	mu   sync.Mutex
	reqs []string // "METHOD path token"
}

func (c *counter) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.reqs = append(c.reqs, r.Method+" "+r.URL.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		c.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

func (c *counter) n() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reqs)
}

func (c *counter) has(prefix string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.reqs {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

type harness struct {
	t      *testing.T
	st     *store.SQLite
	fw     firmware.Cache
	svc    *Service
	srv    *httptest.Server
	count  *counter
	runner *fakeRunner
	aud    *auditLog
}

// auditLog keeps the audit rows the service records.
type auditLog struct {
	mu     sync.Mutex
	events []model.AuditEvent
}

func (a *auditLog) Record(_ context.Context, e model.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

// ends returns the build.end rows of a build.
func (a *auditLog) ends(id model.BuildID) []model.AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []model.AuditEvent
	for _, e := range a.events {
		if e.Action == "firmware.builder.build.end" && e.Target == fmt.Sprintf("build:%d", id) {
			out = append(out, e)
		}
	}
	return out
}

func newStore(t *testing.T) *store.SQLite {
	t.Helper()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "t.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newFirmware(t *testing.T, st *store.SQLite) firmware.Cache {
	t.Helper()
	fw, err := firmware.New(firmware.Options{Dir: t.TempDir(), BaseURL: "http://127.0.0.1:1",
		Inspect: func(h []byte) (model.ChipFamily, error) {
			info, err := fwselect.InspectImage(h)
			return info.Family, err
		}}, st)
	if err != nil {
		t.Fatal(err)
	}
	return fw
}

// startBuilder runs a real builderd with fake git and pio behind a counting test server.
func startBuilder(t *testing.T, tls bool, runner *fakeRunner) (*httptest.Server, *counter) {
	t.Helper()
	b, err := builderd.New(builderd.Config{Token: testToken, WorkDir: t.TempDir(), CacheDir: t.TempDir(), Jobs: 1, Timeout: time.Minute,
		Source: fakeSource{}, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	c := &counter{}
	srv := httptest.NewUnstartedServer(c.wrap(b.Handler()))
	if tls {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(func() {
		_ = b.Close(context.Background())
		srv.Close()
	})
	return srv, c
}

func newHarness(t *testing.T, tls bool) *harness {
	t.Helper()
	st := newStore(t)
	h := &harness{t: t, st: st, fw: newFirmware(t, st), runner: &fakeRunner{hdr: "tasmota.bin.gz.hdr", stamp: "1"}, aud: &auditLog{}}
	h.srv, h.count = startBuilder(t, tls, h.runner)
	h.svc = newService(t, Options{Store: st, Images: h.fw.(Images), Poll: 5 * time.Millisecond, Audit: h.aud})
	if tls {
		pool := x509.NewCertPool()
		pool.AddCert(h.srv.Certificate())
		h.svc.roots = pool
	}
	t.Cleanup(h.svc.Close)
	h.svc.Configure(h.srv.URL, testToken)
	return h
}

// newService is New for a test: a nil service fails the test at once instead of panicking later (a panic would stop
// every other test of the package).
func newService(t *testing.T, o Options) *Service {
	t.Helper()
	svc := New(o)
	if svc == nil {
		t.Fatal("New returned no service")
	}
	return svc
}

func (h *harness) profile(name string, fam model.ChipFamily, env string) model.BuildProfile {
	h.t.Helper()
	p, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Name: name, Family: fam, Env: env, TasmotaTag: "v15.0.1",
		Files: map[string][]byte{"user_config_override.h": []byte(overrideH), "platformio_tasmota_cenv.ini": []byte(cenvIni)}})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// wait returns the build once it has ended.
func (h *harness) wait(id model.BuildID) model.FirmwareBuild {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := h.svc.Build(ctx, id)
		if err != nil {
			h.t.Fatal(err)
		}
		h.svc.mu.Lock()
		idle := h.svc.cur == nil
		h.svc.mu.Unlock()
		if !b.State.Active() && idle {
			return b
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("build %d did not end", id)
	return model.FirmwareBuild{}
}

// waitRunning waits until the builder reports the build as running (the runner is held at its gate).
func (h *harness) waitRunning(id model.BuildID) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := h.svc.Build(ctx, id); b.State == model.BuildRunning {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("build %d never ran", id)
}

func contains(b []byte, s string) bool { return bytes.Contains(b, []byte(s)) }

// The passwords of the shared part fixture: one with a quote and a backslash (C-escaped in the generated file), one
// under minSecretLen (hidden only where it stands as a value of a secret name).
const (
	fixtureWiFiPass = `wifi"pass\word-42`
	fixtureMQTTPass = `ab"`
)

// shared stores a shared part with every field set and a line in each box.
func (h *harness) shared(name string) model.BuildProfile {
	h.t.Helper()
	p, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Kind: model.BuildKindShared, Name: name,
		Fields: SharedFields{MQTTHost: "broker.lan", MQTTPort: 1883, MQTTUser: "fleet", MQTTPassword: fixtureMQTTPass, WiFiSSID: "Home", WiFiPassword: fixtureWiFiPass},
		Files:  map[string][]byte{"user_config_override.h": []byte("#define USE_RULES_COMPRESSION\n"), "platformio_tasmota_cenv.ini": []byte("[env:tasmota-fleet]\nextends = env:tasmota\n")}})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// generated stores a generated profile on the shared part sharedID.
func (h *harness) generated(name string, sharedID model.BuildProfileID) model.BuildProfile {
	h.t.Helper()
	p, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Kind: model.BuildKindGenerated, Name: name, Family: model.ChipESP8266, Env: "tasmota",
		TasmotaTag: "v15.0.1", SharedID: sharedID, Files: map[string][]byte{"user_config_override.h": []byte("#define USE_EXPRESSION\n")}})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}
