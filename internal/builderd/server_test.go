package builderd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

const testToken = "0123456789abcdef0123456789abcdef"

// fakeSource writes a small Tasmota tree with the sample files where Tasmota keeps them (checked upstream at
// v12.0.0, v13.0.0 and v16.0.0) and the version header, counts the fetches per tag and records where each
// fetch and each commit read went.
type fakeSource struct {
	mu        sync.Mutex
	fetches   map[string]int
	fetchDirs []string
	noCA      bool  // a tag from before the local CA samples
	err       error // fail the fetch after writing part of the tree
	fetchLog  string
	header    string // tasmota/include/tasmota_version.h; "" = 16.0.0.1 as upstream writes it
	commitErr error
	// commitSawProfile is set when Commit found a placed profile file in the tree: the commit and the version
	// must be read before profile files or build code can change the tree.
	commitSawProfile bool
}

// fakeCommit is the commit fakeSource reports for every tree.
const fakeCommit = "0123456789abcdef0123456789abcdef01234567"

func (f *fakeSource) Fetch(_ context.Context, tag, dir string, log io.Writer) error {
	f.mu.Lock()
	if f.fetches == nil {
		f.fetches = map[string]int{}
	}
	f.fetches[tag]++
	f.fetchDirs = append(f.fetchDirs, dir)
	header := f.header
	f.mu.Unlock()
	if header == "" {
		header = "#define TASMOTA_SHA_SHORT\n\nconst uint32_t TASMOTA_VERSION = 0x10000001;   // 16.0.0.1\n"
	}
	files := map[string]string{
		"tasmota/user_config_override_sample.h": "// sample",
		"platformio_tasmota_cenv_sample.ini":    "; sample",
		"platformio.ini":                        "[platformio]",
		".git/HEAD":                             "ref",
		versionHeader:                           header,
	}
	if !f.noCA {
		files["tasmota/include/local_ca_data_sample.h"] = "// sample"
		files["tasmota/include/local_ca_descriptor_sample.h"] = "// sample"
	}
	for p, c := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(c), 0o600); err != nil {
			return err
		}
	}
	if f.fetchLog != "" {
		_, _ = io.WriteString(log, f.fetchLog) // a test writer into a file
	}
	return f.err
}

func (f *fakeSource) Commit(_ context.Context, dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "tasmota", builderapi.FileUserConfigOverride)); err == nil {
		f.commitSawProfile = true
	}
	if f.commitErr != nil {
		return "", f.commitErr
	}
	return fakeCommit, nil
}

func (f *fakeSource) count(tag string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches[tag]
}

func (f *fakeSource) lastFetchDir() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fetchDirs) == 0 {
		return ""
	}
	return f.fetchDirs[len(f.fetchDirs)-1]
}

type runCall struct {
	dir  string
	argv []string
	env  []string
}

// fakeRunner records every call and runs fn (default: write <env>.bin.gz like pio does).
type fakeRunner struct {
	mu    sync.Mutex
	calls []runCall
	fn    func(ctx context.Context, dir string, argv []string, out io.Writer) error
}

func (f *fakeRunner) Run(ctx context.Context, dir string, argv, env []string, out io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, runCall{dir, slices.Clone(argv), slices.Clone(env)})
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return writeOutput(dir, argv[6]+".bin.gz", "image")
	}
	return fn(ctx, dir, argv, out)
}

func (f *fakeRunner) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func writeOutput(dir, name, content string) error {
	fw := filepath.Join(dir, "build_output", "firmware")
	if err := os.MkdirAll(fw, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(fw, name), []byte(content), 0o600)
}

type harness struct {
	t      *testing.T
	s      *Server
	ts     *httptest.Server
	src    *fakeSource
	run    *fakeRunner
	work   string
	cache  string
	logBuf *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newHarness(t *testing.T, mod func(*Config)) *harness {
	t.Helper()
	h := &harness{t: t, src: &fakeSource{}, run: &fakeRunner{}, work: t.TempDir(), cache: t.TempDir(), logBuf: &syncBuffer{}}
	cfg := Config{
		Token: testToken, WorkDir: h.work, CacheDir: h.cache, Jobs: 3, Timeout: time.Minute,
		Version: "1.2.3", PlatformIO: "6.1.18", Source: h.src, Runner: h.run,
		Logger: slog.New(slog.NewTextHandler(h.logBuf, nil)),
	}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.s = s
	h.ts = httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
		h.ts.Close()
	})
	return h
}

// reply is a finished response: the body is read and closed in do.
type reply struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func (h *harness) do(method, path string, body []byte, auth string) reply {
	h.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, h.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	c := *h.ts.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // a redirect is an answer too
	resp, err := c.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // fully read below
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, b}
}

func (h *harness) call(method, path string, body []byte) reply {
	return h.do(method, path, body, "Bearer "+testToken)
}

func reqBody(t *testing.T, tag, env string, files map[string]string) []byte {
	t.Helper()
	enc := map[string]string{}
	for n, c := range files {
		enc[n] = base64.StdEncoding.EncodeToString([]byte(c))
	}
	b, err := json.Marshal(builderapi.BuildRequest{Tasmota: tag, Env: env, Files: enc})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (h *harness) start(tag, env string, files map[string]string) string {
	h.t.Helper()
	resp := h.call(http.MethodPost, "/v1/builds", reqBody(h.t, tag, env, files))
	if resp.StatusCode != http.StatusAccepted {
		h.t.Fatalf("POST /v1/builds = %d, want 202", resp.StatusCode)
	}
	var c builderapi.BuildCreated
	if err := json.Unmarshal(resp.Body, &c); err != nil || c.ID == "" {
		h.t.Fatalf("POST answer: %v %+v", err, c)
	}
	return c.ID
}

func (h *harness) status(id string) builderapi.Build {
	h.t.Helper()
	resp := h.call(http.MethodGet, "/v1/builds/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("GET build = %d", resp.StatusCode)
	}
	var b builderapi.Build
	if err := json.Unmarshal(resp.Body, &b); err != nil {
		h.t.Fatal(err)
	}
	return b
}

// wait polls until the build has a final state (bounded).
func (h *harness) wait(id string) builderapi.Build {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b := h.status(id)
		if b.State != builderapi.StateQueued && b.State != builderapi.StateRunning {
			return b
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("build %s did not end", id)
	return builderapi.Build{}
}

func (r reply) text() string { return string(r.Body) }

// Docker's HEALTHCHECK (tasmofleet-builder-probe, #1563) cannot hold the token without handing it to build
// code, so GET /v1/live answers without it. That is safe only while the answer says nothing at all: 204 and an
// empty body, whatever Authorization header comes along. Only that method and path are open (see
// TestEveryRouteNeedsTheBearerToken), and the answer does not wait for a running build, so a long build never
// turns the container unhealthy.
func TestLiveAnswersWithoutTheToken(t *testing.T) {
	h := newHarness(t, nil)
	for _, a := range []string{"", "Bearer wrong", "Bearer " + testToken} {
		resp := h.do(http.MethodGet, "/v1/live", nil, a)
		if resp.StatusCode != http.StatusNoContent || len(resp.Body) != 0 {
			t.Errorf("GET /v1/live with %q = %d %q, want 204 and no body", a, resp.StatusCode, resp.Body)
		}
		if resp.Header.Get("WWW-Authenticate") != "" {
			t.Errorf("GET /v1/live with %q asked for the token", a)
		}
	}
	h.s.mu.Lock() // a build holding the server's lock must not block the probe (Docker would kill it at 5 s)
	defer h.s.mu.Unlock()
	if resp := h.do(http.MethodGet, "/v1/live", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Errorf("GET /v1/live while the server is locked = %d, want 204", resp.StatusCode)
	}
}

// The token is all that stands between a peer on the network and running code in the builder (a profile is
// compiled, its scripts run), so every route refuses a request without exactly that bearer token. The one
// exception is GET /v1/live (TestLiveAnswersWithoutTheToken), and only that exact method and path: the other
// methods on it and every path that merely starts like it stay behind the token, so nothing more opens by accident.
// The paths that are not clean (double slash, dot segments) and HEAD are here because a router in front of the token
// check answers them by itself (a 307 to the clean path, HEAD for a GET route): nothing may answer before authorize.
func TestEveryRouteNeedsTheBearerToken(t *testing.T) {
	h := newHarness(t, nil)
	id := h.start("v15.0.1", "tasmota32", nil)
	h.wait(id)
	routes := []struct{ method, path string }{
		{http.MethodPost, "/v1/live"},
		{http.MethodDelete, "/v1/live"},
		{http.MethodHead, "/v1/live"},
		{http.MethodGet, "/v1//live"},
		{http.MethodGet, "/v1/x/../live"},
		{http.MethodGet, "/v1//health"},
		{http.MethodGet, "/v1/x/../health"},
		{http.MethodPost, "/v1//builds"},
		{http.MethodGet, "/v1/live/"},
		{http.MethodGet, "/v1/live/x"},
		{http.MethodGet, "/v1/livez"},
		{http.MethodGet, "/v1/health"},
		{http.MethodPost, "/v1/builds"},
		{http.MethodGet, "/v1/builds/" + id},
		{http.MethodGet, "/v1/builds/" + id + "/log"},
		{http.MethodGet, "/v1/builds/" + id + "/image"},
		{http.MethodDelete, "/v1/builds/" + id},
	}
	bad := []string{"", "Basic " + testToken, "Bearer " + testToken[:31], "Bearer " + testToken + "x", "Bearer", testToken}
	runs := h.run.n()
	for _, r := range routes {
		for _, a := range bad {
			resp := h.do(r.method, r.path, reqBody(t, "v15.0.1", "tasmota32", nil), a)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s with %q = %d, want 401", r.method, r.path, a, resp.StatusCode)
			}
		}
	}
	if h.run.n() != runs {
		t.Fatal("a request without the token started a build")
	}
	if st := h.status(id); st.Image == nil {
		t.Fatal("a request without the token removed the build")
	}
	for _, r := range routes {
		resp := h.do(r.method, r.path, nil, "bearer "+testToken) // the scheme is case-insensitive
		if resp.StatusCode == http.StatusUnauthorized {
			t.Errorf("%s %s with the token = 401", r.method, r.path)
		}
	}
	resp := h.call(http.MethodGet, "/v1/health", nil)
	var hl builderapi.Health
	if err := json.Unmarshal(resp.Body, &hl); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %d %v", resp.StatusCode, err)
	}
	if hl.Version != "1.2.3" || hl.PlatformIO != "6.1.18" || hl.Busy {
		t.Fatalf("health = %+v", hl)
	}
}

// Why (#898): TasmoFleet offers the development channel only when the builder says it can build it. A builder
// from before this change answers health without the feature, so the word in the list is the only way a
// TasmoFleet can tell the two apart before it sends a request the older builder would refuse.
func TestHealthListsTheDevelopmentFeature(t *testing.T) {
	h := newHarness(t, nil)
	var hl builderapi.Health
	if err := json.Unmarshal(h.call(http.MethodGet, "/v1/health", nil).Body, &hl); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hl.Features, []string{builderapi.Development}) {
		t.Fatalf("features = %v, want [development]", hl.Features)
	}
}

// An empty token would let "Authorization: Bearer " through, so the builder never starts without one.
func TestNewRefusesAnEmptyToken(t *testing.T) {
	_, err := New(Config{WorkDir: t.TempDir(), CacheDir: t.TempDir(), Jobs: 1, Timeout: time.Minute})
	if err == nil {
		t.Fatal("New accepted an empty token")
	}
}

// One build at a time protects the host (PlatformIO takes every core and gigabytes of disk); a second POST
// while one runs is refused, and once it ended the next one is accepted.
func TestSecondBuildIsRefusedWhileOneRuns(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, nil)
	h.run.fn = func(ctx context.Context, dir string, argv []string, _ io.Writer) error {
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return writeOutput(dir, argv[6]+".bin", "image")
	}
	id := h.start("v15.0.1", "tasmota32", nil)
	resp := h.call(http.MethodPost, "/v1/builds", reqBody(t, "v15.0.1", "tasmota", nil))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second POST = %d, want 409", resp.StatusCode)
	}
	var hl builderapi.Health
	if err := json.Unmarshal(h.call(http.MethodGet, "/v1/health", nil).Body, &hl); err != nil || !hl.Busy {
		t.Fatalf("health while building = %+v %v, want busy", hl, err)
	}
	close(release)
	if st := h.wait(id); st.State != builderapi.StateSucceeded {
		t.Fatalf("first build = %+v", st)
	}
	h.start("v15.0.1", "tasmota", nil)
}

// Everything the server refuses is refused before anything runs: a bad request never reaches git or pio.
// A safeboot or factory env is refused here too: its image is not an OTA image, and the build would take
// up to the timeout only to be useless.
func TestPostValidation(t *testing.T) {
	h := newHarness(t, nil)
	// Only the body limit can refuse this one: leading whitespace pads a request that is valid otherwise.
	big := append(bytes.Repeat([]byte(" "), builderapi.MaxBodySize), reqBody(t, "v15.0.1", "tasmota32", nil)...)
	cases := map[string][]byte{
		"not json":         []byte("tasmota32"),
		"body over 2 MiB":  big,
		"path-like name":   reqBody(t, "v15.0.1", "tasmota32", map[string]string{"tasmota/user_config_override.h": "x"}),
		"unknown name":     reqBody(t, "v15.0.1", "tasmota32", map[string]string{"my_user_config.h": "x"}),
		"bad tag":          reqBody(t, "v15.0", "tasmota32", nil),
		"option-like tag":  reqBody(t, "-v15.0.1", "tasmota32", nil),
		"bad env":          reqBody(t, "v15.0.1", "tasmota 32", nil),
		"safeboot env":     reqBody(t, "v15.0.1", "tasmota32-safeboot", nil),
		"factory env":      reqBody(t, "v15.0.1", "tasmota32-Factory", nil),
		"file over 256KiB": reqBody(t, "v15.0.1", "tasmota32", map[string]string{"platformio_tasmota_cenv.ini": strings.Repeat("x", builderapi.MaxFileSize+1)}),
	}
	for name, b := range cases {
		resp := h.call(http.MethodPost, "/v1/builds", b)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: POST = %d, want 400", name, resp.StatusCode)
		}
	}
	if h.run.n() != 0 || h.src.count("v15.0.1") != 0 {
		t.Fatal("a refused request reached git or pio")
	}
}

// The image handed out is flashed over the air, so only <env>.bin.gz or <env>.bin qualifies; a build that
// left only a factory image fails instead of handing that out.
func TestImageSelection(t *testing.T) {
	cases := []struct {
		name    string
		outputs map[string]string
		want    string // image name, "" for a failed build
	}{
		{"factory only", map[string]string{"tasmota32.factory.bin": "factory"}, ""},
		{"nothing", map[string]string{}, ""},
		{"other env", map[string]string{"tasmota.bin": "other"}, ""},
		{"gz preferred", map[string]string{"tasmota32.bin.gz": "gz", "tasmota32.bin": "bin", "tasmota32.factory.bin": "f"}, "tasmota32.bin.gz"},
		{"bin", map[string]string{"tasmota32.bin": "bin", "tasmota32.factory.bin": "f"}, "tasmota32.bin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.run.fn = func(_ context.Context, dir string, _ []string, _ io.Writer) error {
				if err := os.MkdirAll(filepath.Join(dir, "build_output", "firmware"), 0o700); err != nil {
					return err
				}
				for n, c := range tc.outputs {
					if err := writeOutput(dir, n, c); err != nil {
						return err
					}
				}
				return nil
			}
			id := h.start("v15.0.1", "tasmota32", nil)
			st := h.wait(id)
			if tc.want == "" {
				if st.State != builderapi.StateFailed || st.Image != nil || !strings.Contains(st.Error, "no OTA image") {
					t.Fatalf("state = %+v, want failed without image", st)
				}
				if resp := h.call(http.MethodGet, "/v1/builds/"+id+"/image", nil); resp.StatusCode != http.StatusConflict {
					t.Fatalf("image of a failed build = %d, want 409", resp.StatusCode)
				}
				return
			}
			if st.State != builderapi.StateSucceeded || st.Image == nil || st.Image.Name != tc.want {
				t.Fatalf("state = %+v, want image %s", st, tc.want)
			}
			content := tc.outputs[tc.want]
			sum := sha256.Sum256([]byte(content))
			if st.Image.Size != int64(len(content)) || st.Image.SHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("image facts = %+v", st.Image)
			}
			resp := h.call(http.MethodGet, "/v1/builds/"+id+"/image", nil)
			if got := resp.text(); resp.StatusCode != http.StatusOK || got != content {
				t.Fatalf("image download = %d %q, want %q", resp.StatusCode, got, content)
			}
		})
	}
}

// The profile files must land where Tasmota reads them at that tag (next to the sample twin), or the build
// silently compiles stock firmware without the person's Wi-Fi and MQTT settings.
func TestFilesLandNextToTheirSamples(t *testing.T) {
	h := newHarness(t, nil)
	files := map[string]string{
		builderapi.FileUserConfigOverride: "#define A 1",
		builderapi.FileCenv:               "[env:mine]",
		builderapi.FileLocalCAData:        "data",
		builderapi.FileLocalCADescriptor:  "descriptor",
	}
	want := map[string]string{
		"tasmota/user_config_override.h":         files[builderapi.FileUserConfigOverride],
		"platformio_tasmota_cenv.ini":            files[builderapi.FileCenv],
		"tasmota/include/local_ca_data.h":        files[builderapi.FileLocalCAData],
		"tasmota/include/local_ca_descriptor.h":  files[builderapi.FileLocalCADescriptor],
		"tasmota/user_config_override_sample.h":  "// sample",
		"tasmota/include/local_ca_data_sample.h": "// sample",
	}
	var seen map[string]string
	h.run.fn = func(_ context.Context, dir string, argv []string, _ io.Writer) error {
		seen = map[string]string{}
		for p := range want {
			b, err := os.ReadFile(filepath.Join(dir, p))
			if err == nil {
				seen[p] = string(b)
			}
		}
		return writeOutput(dir, argv[6]+".bin", "x")
	}
	if st := h.wait(h.start("v16.0.0", "tasmota32", files)); st.State != builderapi.StateSucceeded {
		t.Fatalf("build = %+v", st)
	}
	for p, c := range want {
		if seen[p] != c {
			t.Errorf("%s = %q, want %q", p, seen[p], c)
		}
	}
}

// An older tag without the local CA samples can still build a profile that sends no CA headers; a profile
// that does send them fails loudly instead of compiling without its CA.
func TestMissingSampleFailsOnlyForASentFile(t *testing.T) {
	h := newHarness(t, nil)
	h.src.noCA = true
	st := h.wait(h.start("v12.0.0", "tasmota", map[string]string{builderapi.FileUserConfigOverride: "x"}))
	if st.State != builderapi.StateSucceeded {
		t.Fatalf("build without CA files = %+v", st)
	}
	st = h.wait(h.start("v12.0.0", "tasmota", map[string]string{builderapi.FileLocalCAData: "x"}))
	if st.State != builderapi.StateFailed || !strings.Contains(st.Error, "unsupported Tasmota layout") || !strings.Contains(st.Error, "local_ca_data_sample.h") {
		t.Fatalf("build with a CA file and no sample = %+v", st)
	}
	if h.run.n() != 1 {
		t.Fatalf("pio ran %d times, want only for the first build", h.run.n())
	}
}

// Each tag is cloned once (a clone is slow and hits GitHub), and only the two most recently used trees stay,
// so the cache does not grow with every Tasmota release. A failed clone leaves nothing behind.
func TestSourceCacheClonesOnceAndKeepsTwo(t *testing.T) {
	h := newHarness(t, nil)
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	h.s.now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	for _, tag := range []string{"v1.0.0", "v1.0.0", "v2.0.0", "v1.0.0", "v3.0.0"} {
		if st := h.wait(h.start(tag, "tasmota", nil)); st.State != builderapi.StateSucceeded {
			t.Fatalf("%s: %+v", tag, st)
		}
	}
	if h.src.count("v1.0.0") != 1 || h.src.count("v2.0.0") != 1 || h.src.count("v3.0.0") != 1 {
		t.Fatalf("fetches = %v, want one per tag", h.src.fetches)
	}
	entries, err := os.ReadDir(filepath.Join(h.cache, "src"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"v1.0.0", "v3.0.0"}) { // v1 was used after v2
		t.Fatalf("cache = %v, want the two most recently used", names)
	}
	h.src.err = errors.New("network down")
	if st := h.wait(h.start("v4.0.0", "tasmota", nil)); st.State != builderapi.StateFailed || st.Error != "fetching Tasmota v4.0.0 failed" {
		t.Fatalf("failed clone = %+v", st)
	}
	entries, _ = os.ReadDir(filepath.Join(h.cache, "src"))
	if len(entries) != 2 {
		t.Fatalf("a failed clone left %d entries, want the 2 trees", len(entries))
	}
}

// The work tree holds the profile's passwords: it is gone as soon as the build ends, while image and log
// stay for TasmoFleet to fetch. DELETE removes those too.
func TestWorkTreeGoesAtBuildEndAndDeleteRemovesTheRest(t *testing.T) {
	h := newHarness(t, nil)
	id := h.start("v15.0.1", "tasmota32", map[string]string{builderapi.FileUserConfigOverride: "secret"})
	if st := h.wait(id); st.State != builderapi.StateSucceeded {
		t.Fatalf("build = %+v", st)
	}
	dir := filepath.Join(h.work, id)
	if _, err := os.Stat(filepath.Join(dir, "src")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("work tree after the build: %v, want gone", err)
	}
	for _, f := range []string{"tasmota32.bin.gz", logName} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s after the build: %v", f, err)
		}
	}
	if resp := h.call(http.MethodDelete, "/v1/builds/"+id, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE = %d", resp.StatusCode)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build directory after DELETE: %v, want gone", err)
	}
	if st := h.status(id); st.State != builderapi.StateSucceeded || st.Image != nil {
		t.Fatalf("record after DELETE = %+v, want kept without image", st)
	}
	if resp := h.call(http.MethodGet, "/v1/builds/"+id+"/image", nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("image after DELETE = %d, want 409", resp.StatusCode)
	}
	// The next POST replaces the record; the old id is unknown from then on.
	h.wait(h.start("v15.0.1", "tasmota32", nil))
	if resp := h.call(http.MethodGet, "/v1/builds/"+id, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("replaced build = %d, want 404", resp.StatusCode)
	}
}

// DELETE of a running build stops it (the runner's context ends, which kills the process group) and leaves
// no files; the build ends as cancelled, not failed.
func TestDeleteCancelsTheRunningBuild(t *testing.T) {
	h := newHarness(t, nil)
	started := make(chan struct{})
	cancelled := make(chan error, 1)
	h.run.fn = func(ctx context.Context, _ string, _ []string, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return ctx.Err()
	}
	id := h.start("v15.0.1", "tasmota32", nil)
	<-started
	if resp := h.call(http.MethodDelete, "/v1/builds/"+id, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE = %d", resp.StatusCode)
	}
	if err := <-cancelled; !errors.Is(err, context.Canceled) {
		t.Fatalf("runner context = %v, want cancelled", err)
	}
	if st := h.status(id); st.State != builderapi.StateCancelled || st.Finished == nil {
		t.Fatalf("state = %+v, want cancelled", st)
	}
	if _, err := os.Stat(filepath.Join(h.work, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build directory after DELETE: %v", err)
	}
}

// A hung build must not hold the builder forever: the timeout ends it as failed.
func TestTimeoutFailsTheBuild(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Timeout = 50 * time.Millisecond })
	h.run.fn = func(ctx context.Context, _ string, _ []string, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}
	st := h.wait(h.start("v15.0.1", "tasmota32", nil))
	if st.State != builderapi.StateFailed || st.Error != "the build timed out after 50ms" {
		t.Fatalf("state = %+v", st)
	}
}

// On SIGTERM main calls Close: the running build is stopped and its work tree (with the passwords) removed
// before the process exits; no new build starts afterwards.
func TestCloseStopsTheRunningBuild(t *testing.T) {
	h := newHarness(t, nil)
	started := make(chan string, 1)
	h.run.fn = func(ctx context.Context, dir string, _ []string, _ io.Writer) error {
		started <- dir
		<-ctx.Done()
		return ctx.Err()
	}
	id := h.start("v15.0.1", "tasmota32", map[string]string{builderapi.FileUserConfigOverride: "x"})
	src := <-started
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("work tree after Close: %v", err)
	}
	if st := h.status(id); st.State != builderapi.StateCancelled {
		t.Fatalf("state = %+v", st)
	}
	if resp := h.call(http.MethodPost, "/v1/builds", reqBody(t, "v15.0.1", "tasmota32", nil)); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST after Close = %d, want 503", resp.StatusCode)
	}
}

// A restart forgets every build, so whatever the last run left (work trees with passwords, half clones) is
// removed at startup; finished clones stay cached.
func TestStartupEmptiesWork(t *testing.T) {
	work, cache := t.TempDir(), t.TempDir()
	for _, p := range []string{
		filepath.Join(work, "OLDID", "src", "tasmota", "user_config_override.h"),
		filepath.Join(cache, "src", partialPrefix+"123", "tree", "x"),
		filepath.Join(cache, "src", "v15.0.1", "platformio.ini"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := New(Config{Token: testToken, WorkDir: work, CacheDir: cache, Jobs: 1, Timeout: time.Minute, Source: &fakeSource{}, Runner: &fakeRunner{}}); err != nil {
		t.Fatal(err)
	}
	if e, _ := os.ReadDir(work); len(e) != 0 {
		t.Fatalf("work after startup = %v, want empty", e)
	}
	e, _ := os.ReadDir(filepath.Join(cache, "src"))
	if len(e) != 1 || e[0].Name() != "v15.0.1" {
		t.Fatalf("cache/src after startup = %v, want only the finished clone", e)
	}
	if _, err := os.Stat(filepath.Join(cache, "platformio")); err != nil {
		t.Fatalf("platformio dir: %v", err)
	}
}

// TasmoFleet follows a running build by asking for the log from the size it already has; X-Log-Size is the
// next offset. The log is bounded on the builder so one chatty build cannot fill the disk.
func TestLogFromOffset(t *testing.T) {
	h := newHarness(t, nil)
	h.run.fn = func(_ context.Context, dir string, argv []string, out io.Writer) error {
		_, _ = io.WriteString(out, "compiling\nlinking\n") // into the capped log
		return writeOutput(dir, argv[6]+".bin", "x")
	}
	id := h.start("v15.0.1", "tasmota32", nil)
	h.wait(id)
	resp := h.call(http.MethodGet, "/v1/builds/"+id+"/log", nil)
	full := resp.text()
	if !strings.HasSuffix(full, "compiling\nlinking\n") || resp.Header.Get("X-Log-Size") != strconv.Itoa(len(full)) {
		t.Fatalf("log = %q, X-Log-Size %s", full, resp.Header.Get("X-Log-Size"))
	}
	resp = h.call(http.MethodGet, "/v1/builds/"+id+"/log?from="+strconv.Itoa(len(full)-8), nil)
	if got := resp.text(); got != "linking\n" || resp.Header.Get("X-Log-Size") != strconv.Itoa(len(full)) {
		t.Fatalf("log from offset = %q", got)
	}
	resp = h.call(http.MethodGet, "/v1/builds/"+id+"/log?from=99999", nil)
	if got := resp.text(); got != "" || resp.StatusCode != http.StatusOK {
		t.Fatalf("log past the end = %d %q", resp.StatusCode, got)
	}
	if resp := h.call(http.MethodGet, "/v1/builds/"+id+"/log?from=-1", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative from = %d, want 400", resp.StatusCode)
	}
	if resp := h.call(http.MethodGet, "/v1/builds/nope/log", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown build log = %d, want 404", resp.StatusCode)
	}
}

func TestLogIsCapped(t *testing.T) {
	h := newHarness(t, nil)
	h.s.logCap = 64
	h.run.fn = func(_ context.Context, dir string, argv []string, out io.Writer) error {
		for range 100 {
			if _, err := io.WriteString(out, "0123456789\n"); err != nil {
				return err // a write error would break pio's output; the cap must not cause one
			}
		}
		return writeOutput(dir, argv[6]+".bin", "x")
	}
	id := h.start("v15.0.1", "tasmota32", nil)
	if st := h.wait(id); st.State != builderapi.StateSucceeded {
		t.Fatalf("build = %+v", st)
	}
	got := h.call(http.MethodGet, "/v1/builds/"+id+"/log", nil).text()
	if len(got) > 200 || strings.Count(got, "log truncated at 64 bytes") != 1 {
		t.Fatalf("capped log (%d bytes) = %q", len(got), got)
	}
}

// The child runs profile code: it gets the exact command (nice, the env, the configured jobs), the shared
// PlatformIO directory, and no TASMOFLEET_BUILDER_ variable, so a build script does not find the token in its
// environment.
func TestChildGetsExactArgvAndNoToken(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Env = []string{"HOME=/home/builder", "TASMOFLEET_BUILDER_TOKEN=" + testToken, "TASMOFLEET_BUILDER_LISTEN=:8095", "PLATFORMIO_CORE_DIR=/elsewhere"}
	})
	h.wait(h.start("v15.0.1", "tasmota32", nil))
	if h.run.n() != 1 {
		t.Fatalf("runner calls = %d", h.run.n())
	}
	c := h.run.calls[0]
	if want := []string{"nice", "-n", "10", "pio", "run", "-e", "tasmota32", "-j", "3"}; !slices.Equal(c.argv, want) {
		t.Fatalf("argv = %v, want %v", c.argv, want)
	}
	if want := []string{"HOME=/home/builder", "PLATFORMIO_CORE_DIR=" + filepath.Join(h.cache, "platformio")}; !slices.Equal(c.env, want) {
		t.Fatalf("env = %v, want %v", c.env, want)
	}
	if !strings.HasPrefix(c.dir, h.work) || filepath.Base(c.dir) != "src" {
		t.Fatalf("dir = %s, want the build's work tree", c.dir)
	}
}

// Why (#896): the env becomes pio's -e value and the image's file name, the tag a directory of the cache and git's
// --branch value. POST validates both, but the build itself must not depend on that: a value that reaches execute
// or the source cache another way must not hand pio or git an option ("-h", "--project-dir=..") or name a path
// outside the build ("..", "."). Such a build fails before any command runs and before anything is written: a build
// directory with a log holding the raw tag would be a leftover no one removes.
func TestBuildRechecksTagAndEnvWhereTheyAreUsed(t *testing.T) {
	h := newHarness(t, nil)
	for _, env := range []string{"-h", "--project-dir=..", ".", "..", "../x", ""} {
		b := &build{id: "recheck", tag: "v15.0.1", env: env}
		if img, msg := h.s.execute(context.Background(), b); img != nil || msg == "" {
			t.Errorf("env %q: image %v, error %q; want a refusal", env, img, msg)
		}
	}
	for _, tag := range []string{"..", "../escape", "-h", "--upload-pack=touch", "v1.2.3/../.."} {
		b := &build{id: "recheck", tag: tag, env: "tasmota"}
		if img, msg := h.s.execute(context.Background(), b); img != nil || msg == "" {
			t.Errorf("tag %q through execute: image %v, error %q; want a refusal", tag, img, msg)
		}
		if tree, err := h.s.cache.get(context.Background(), tag, io.Discard); err == nil || tree != "" {
			t.Errorf("tag %q: tree %q, err %v; want a refusal", tag, tree, err)
		}
	}
	if h.run.n() != 0 || len(h.src.fetches) != 0 {
		t.Fatalf("runner calls %d, fetches %v: nothing may run for a refused tag or env", h.run.n(), h.src.fetches)
	}
	if entries, err := os.ReadDir(h.work); err != nil || len(entries) != 0 {
		t.Fatalf("work dir holds %d entries (err %v): a refused build must not create its directory", len(entries), err)
	}
}

// The default source shallow-clones exactly the tag, with "--" before URL and directory, through the same
// runner (process group, no token in the environment).
func TestGitSourceClonesTheTag(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string, []string, io.Writer) error { return nil }}
	g := gitSource{url: TasmotaRepo, runner: r, env: []string{"HOME=/h"}}
	if err := g.Fetch(context.Background(), "v15.0.1", "/cache/src/x/tree", io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{"git", "-c", "advice.detachedHead=false", "clone", "--quiet", "--depth", "1", "--branch", "v15.0.1", "--", TasmotaRepo, "/cache/src/x/tree"}
	if !slices.Equal(r.calls[0].argv, want) || !slices.Equal(r.calls[0].env, []string{"HOME=/h"}) {
		t.Fatalf("call = %+v", r.calls[0])
	}
}

// Build output can echo -D values from platformio_tasmota_cenv.ini (passwords). It goes into the build log
// file only: never into the error field TasmoFleet stores and shows, and never into the builder's own log
// (container stdout). The profile files themselves stay out of both as well (CLAUDE.md safety rule 4).
func TestBuildOutputStaysOutOfErrorsAndBuilderLog(t *testing.T) {
	const secret = "s3cret-wifi-pass"
	h := newHarness(t, nil)
	h.src.fetchLog = "fetch " + secret + "\n"
	h.run.fn = func(_ context.Context, _ string, _ []string, out io.Writer) error {
		_, _ = io.WriteString(out, "-DSTA_PASS1="+secret+"\nerror: "+secret+"\n") // into the build log
		return errors.New("exit status 1: " + secret)
	}
	id := h.start("v15.0.1", "tasmota32", map[string]string{builderapi.FileUserConfigOverride: "#define STA_PASS1 \"" + secret + "\""})
	st := h.wait(id)
	if st.State != builderapi.StateFailed || strings.Contains(st.Error, secret) {
		t.Fatalf("state = %+v", st)
	}
	if strings.Contains(h.logBuf.String(), secret) {
		t.Fatalf("the builder's own log carries build output or file content:\n%s", h.logBuf.String())
	}
	if got := h.call(http.MethodGet, "/v1/builds/"+id+"/log", nil).text(); !strings.Contains(got, "-DSTA_PASS1="+secret) {
		t.Fatalf("build log = %q, want the build output", got)
	}
}

// A build writes into its tree (pio's .pio directory, generated headers, the profile files). Those writes
// must stay in the build's copy: otherwise one profile's files or outputs would turn up in the next build of
// another profile from the same cached tag.
func TestBuildWritesStayOutOfTheCache(t *testing.T) {
	h := newHarness(t, nil)
	h.run.fn = func(_ context.Context, dir string, argv []string, _ io.Writer) error {
		if err := os.WriteFile(filepath.Join(dir, "platformio.ini"), []byte("changed by the build"), 0o600); err != nil {
			return err
		}
		return writeOutput(dir, argv[6]+".bin", "x")
	}
	h.wait(h.start("v15.0.1", "tasmota32", map[string]string{builderapi.FileUserConfigOverride: "profile A"}))
	tree := filepath.Join(h.cache, "src", "v15.0.1")
	if b, err := os.ReadFile(filepath.Join(tree, "platformio.ini")); err != nil || string(b) != "[platformio]" {
		t.Fatalf("cached platformio.ini = %q %v, want untouched", b, err)
	}
	if _, err := os.Stat(filepath.Join(tree, "tasmota", builderapi.FileUserConfigOverride)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the profile file reached the cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tree, "build_output")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build output reached the cache: %v", err)
	}
}

// Why (#898): the development channel builds the head of Tasmota's development branch. That head moves, so a
// development build never comes from or lands in the tag cache (a cached tree would be stale, and the cache is
// named by release tags): each one clones afresh into its own work tree, which goes with the build because the
// profile files are placed in it. TasmoFleet must learn what it got: the commit and the version the firmware
// will report (16.0.0.1, as tasmota.ino prints it), read before profile files or build code touch the tree.
func TestDevelopmentBuildClonesTheBranchHeadOutsideTheCache(t *testing.T) {
	h := newHarness(t, nil)
	for i := range 2 {
		id := h.start(builderapi.Development, "tasmota", map[string]string{builderapi.FileUserConfigOverride: "profile"})
		st := h.wait(id)
		if st.State != builderapi.StateSucceeded || st.Commit != fakeCommit || st.Version != "16.0.0.1" {
			t.Fatalf("development build %d = %+v, want succeeded with commit %s and version 16.0.0.1", i, st, fakeCommit)
		}
		src := filepath.Join(h.work, id, "src")
		if got := h.src.lastFetchDir(); got != src {
			t.Fatalf("development clone went to %s, want the build's own work tree %s", got, src)
		}
		if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("work tree after the build: %v, want gone", err)
		}
	}
	if n := h.src.count(builderapi.Development); n != 2 {
		t.Fatalf("development fetches = %d, want a fresh clone per build", n)
	}
	if entries, err := os.ReadDir(filepath.Join(h.cache, "src")); err != nil || len(entries) != 0 {
		t.Fatalf("tag cache holds %d entries (err %v), want none from a development build", len(entries), err)
	}
	if h.src.commitSawProfile {
		t.Fatal("the commit was read after the profile files were placed")
	}
	if tree, err := h.s.cache.get(context.Background(), builderapi.Development, io.Discard); err == nil || tree != "" {
		t.Fatalf("cache.get(development) = %q, %v; development must never name a cache directory", tree, err)
	}
}

// Why (#898, decided for 0.55.0): a release build's version is its validated tag. It does not read the header,
// so a tag whose header differs (older tags keep it elsewhere or in another form) cannot fail a release build
// that worked before. The commit is reported for every build.
func TestReleaseBuildReportsTheTagVersionWithoutReadingTheHeader(t *testing.T) {
	h := newHarness(t, nil)
	h.src.header = "// no version in this tree"
	st := h.wait(h.start("v15.0.1", "tasmota32", nil))
	if st.State != builderapi.StateSucceeded || st.Version != "15.0.1" || st.Commit != fakeCommit {
		t.Fatalf("release build = %+v, want succeeded with version 15.0.1 and commit %s", st, fakeCommit)
	}
}

// Why (#898): TasmoFleet files a development image under the version the device will report. A development tree
// whose version cannot be read must fail the build with a fixed text (never the header content, which build code
// may have written), not succeed with an empty or guessed version.
func TestDevelopmentBuildWithoutAReadableVersionFails(t *testing.T) {
	const marker = "header-content-marker"
	h := newHarness(t, nil)
	h.src.header = "const uint32_t TASMOTA_VERSION = 0x1000001; // " + marker + "\n"
	st := h.wait(h.start(builderapi.Development, "tasmota", nil))
	if st.State != builderapi.StateFailed || st.Error != errTextVersion || st.Commit != "" || st.Version != "" {
		t.Fatalf("build = %+v, want failed with %q and no commit or version", st, errTextVersion)
	}
	if h.run.n() != 0 {
		t.Fatal("pio ran although the version could not be read")
	}
	if strings.Contains(h.logBuf.String(), marker) {
		t.Fatalf("the builder's own log carries header content:\n%s", h.logBuf.String())
	}
}

// Why (#898): the commit tells TasmoFleet which source an image was built from. A tree whose commit cannot be read
// fails the build with a fixed text before pio runs, and a failed build reports neither commit nor version, so
// TasmoFleet never files an image under a source it did not get.
func TestBuildWithoutACommitFailsAndFailedBuildsReportNoSource(t *testing.T) {
	h := newHarness(t, nil)
	h.src.commitErr = errors.New("git said: secret-ish output")
	st := h.wait(h.start("v15.0.1", "tasmota32", nil))
	if st.State != builderapi.StateFailed || st.Error != errTextCommit || st.Commit != "" || st.Version != "" {
		t.Fatalf("build = %+v, want failed with %q and no commit or version", st, errTextCommit)
	}
	if h.run.n() != 0 {
		t.Fatal("pio ran although the commit could not be read")
	}
	h.src.commitErr = nil
	h.run.fn = func(context.Context, string, []string, io.Writer) error { return errors.New("exit status 1") }
	st = h.wait(h.start(builderapi.Development, "tasmota", nil))
	if st.State != builderapi.StateFailed || st.Commit != "" || st.Version != "" {
		t.Fatalf("failed build = %+v, want no commit or version", st)
	}
}

// The default source reads the commit with git's own rev-parse in the build's tree, through the same runner and
// child environment as the clone (process group, no token). Only exactly 40 hex digits count; anything else is a
// fixed error that does not carry git's output (it comes from the tree's side of the build).
func TestGitSourceReadsTheCommit(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name   string
		output string
		err    error
		ok     bool
	}{
		{"hash", hash + "\n", nil, true},
		{"short hash", hash[:39] + "\n", nil, false},
		{"upper case", strings.ToUpper(hash) + "\n", nil, false},
		{"extra line", hash + "\nwarning: leak-marker\n", nil, false},
		{"empty", "", nil, false},
		{"git failed", "fatal: leak-marker\n", errors.New("exit status 128"), false},
		{"huge output", strings.Repeat("a", 8<<10), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{fn: func(_ context.Context, _ string, _ []string, out io.Writer) error {
				_, _ = io.WriteString(out, tc.output) // a test buffer
				return tc.err
			}}
			g := gitSource{url: TasmotaRepo, runner: r, env: []string{"HOME=/h"}}
			got, err := g.Commit(context.Background(), "/work/id/src")
			if r.n() != 1 {
				t.Fatalf("runner calls = %d, want one git rev-parse", r.n())
			}
			if want := []string{"git", "rev-parse", "--verify", "HEAD"}; !slices.Equal(r.calls[0].argv, want) ||
				r.calls[0].dir != "/work/id/src" || !slices.Equal(r.calls[0].env, []string{"HOME=/h"}) {
				t.Fatalf("call = %+v", r.calls[0])
			}
			if tc.ok {
				if err != nil || got != hash {
					t.Fatalf("Commit = %q, %v; want %s", got, err, hash)
				}
				return
			}
			if err == nil || got != "" {
				t.Fatalf("Commit = %q, %v; want an error", got, err)
			}
			if strings.Contains(err.Error(), "leak-marker") || strings.Contains(err.Error(), hash[:39]) {
				t.Fatalf("error carries git output: %v", err)
			}
		})
	}
}
