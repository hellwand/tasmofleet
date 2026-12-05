package builder

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// scripted is a builder whose answers a test writes route by route; a route left out answers like builderd.
type scripted struct {
	count counter
}

func newScripted(t *testing.T, routes map[string]http.HandlerFunc) (*httptest.Server, *scripted) {
	t.Helper()
	s := &scripted{}
	defaults := map[string]http.HandlerFunc{
		"POST /v1/builds": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"b1"}`)
		},
		"GET /v1/builds/{id}/log":   func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "line\n") },
		"DELETE /v1/builds/{id}":    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		"GET /v1/builds/{id}":       func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"state":"running"}`) },
		"GET /v1/builds/{id}/image": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
		"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"busy":false,"features":["development"]}`)
		},
	}
	mux := http.NewServeMux()
	for pattern, h := range defaults {
		if r, ok := routes[pattern]; ok {
			h = r
		}
		mux.HandleFunc(pattern, h)
	}
	srv := httptest.NewServer(s.count.wrap(mux))
	t.Cleanup(srv.Close)
	return srv, s
}

func jsonAnswer(code int, v any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
}

// edgeHarness is the service against a scripted builder, with a real store and firmware cache.
func edgeHarness(t *testing.T, routes map[string]http.HandlerFunc) (*harness, *scripted) {
	t.Helper()
	st := newStore(t)
	srv, sc := newScripted(t, routes)
	h := &harness{t: t, st: st, fw: newFirmware(t, st), srv: srv, count: &sc.count, aud: &auditLog{}}
	h.svc = newService(t, Options{Store: st, Images: h.fw.(Images), Poll: time.Millisecond, Audit: h.aud})
	t.Cleanup(h.svc.Close)
	h.svc.Configure(srv.URL, testToken)
	return h, sc
}

func (h *harness) build() model.FirmwareBuild {
	h.t.Helper()
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	if b.State.Active() {
		return h.wait(b.ID)
	}
	return b
}

// Why (#896): builderd forgets every build when it restarts and then answers 404. The build is lost and must end
// as failed with that reason instead of being polled forever.
func TestLostBuildFails(t *testing.T) {
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"GET /v1/builds/{id}": jsonAnswer(404, builderapi.ErrorBody{Error: "no such build"})})
	if got := h.build(); got.State != model.BuildFailed || !strings.Contains(got.Error, "no longer knows") {
		t.Fatalf("build = %+v", got)
	}
}

// Why (CLAUDE.md safety rule 4, #896): an error text from the builder address reaches the page. A host that is not
// the builder (a proxy, a typo) can echo the request, which holds the profile files: only the status and the short
// error field are kept, capped, without control characters and redacted. A builder that stops answering fails the
// build after a minute instead of holding the one build slot forever.
func TestBuilderErrorsAreShortAndRedacted(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.Copy(w, r.Body)
	}
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"POST /v1/builds": echo})
	got := h.build()
	if got.State != model.BuildFailed || got.Error != "the builder answered 502" {
		t.Fatalf("an echoed request: %+v", got)
	}

	long := "env failed: wifi-secret-1\x07" + strings.Repeat("x", 500)
	clk := newClock()
	h, _ = edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/builds/{id}": func(w http.ResponseWriter, r *http.Request) {
			clk.add(30 * time.Second)
			jsonAnswer(500, builderapi.ErrorBody{Error: long})(w, r)
		},
		"DELETE /v1/builds/{id}": jsonAnswer(500, builderapi.ErrorBody{Error: "busy"}),
	})
	h.svc.now = clk.now
	got = h.build()
	if got.State != model.BuildFailed || !strings.HasPrefix(got.Error, "the builder did not answer: the builder answered 500: env failed: [hidden] x") ||
		len(got.Error) > 300 || strings.ContainsRune(got.Error, '\x07') {
		t.Fatalf("a builder that stopped answering: %+v", got)
	}
}

// Why (CLAUDE.md safety rule 4, #895): a builder text is cut to 200 characters for the page. Cut before it is
// redacted, a profile password across the cut matches nowhere and its first half is stored; so every builder text
// (an error answer to the request that carried the profile, the error of a failed build, a refused removal in the
// log) is redacted first and cut after.
func TestBuilderTextsAreRedactedBeforeTheyAreCut(t *testing.T) {
	across := strings.Repeat("y", 190) + " wifi-secret-1 " + strings.Repeat("z", 100)
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"POST /v1/builds": jsonAnswer(400, builderapi.ErrorBody{Error: across})})
	if got := h.build(); got.State != model.BuildFailed || strings.Contains(got.Error, "wifi-sec") || !strings.Contains(got.Error, "yyy") {
		t.Fatalf("refused request: %+v", got)
	}

	logged := &syncWriter{}
	h, _ = edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/builds/{id}":    jsonAnswer(200, builderapi.Build{State: builderapi.StateFailed, Error: across}),
		"DELETE /v1/builds/{id}": jsonAnswer(500, builderapi.ErrorBody{Error: "cannot remove, wifi-secret-1 echoed"}),
	})
	h.svc.log = slog.New(slog.NewTextHandler(logged, nil))
	got := h.build()
	if got.State != model.BuildFailed || strings.Contains(got.Error, "wifi-sec") || !strings.HasPrefix(got.Error, "the build failed: yyy") {
		t.Fatalf("failed build: %+v", got)
	}
	if out := logged.String(); strings.Contains(out, "wifi-secret-1") || !strings.Contains(out, "did not remove") {
		t.Fatalf("the log of a refused removal: %s", out)
	}

	// The image request of a finished build: its error answer (up to 4 KiB) is cut like every other builder text.
	h, _ = edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/builds/{id}":       jsonAnswer(200, builderapi.Build{State: builderapi.StateSucceeded, Image: &builderapi.Image{Name: "tasmota.bin", Size: 5, SHA256: "00"}}),
		"GET /v1/builds/{id}/image": jsonAnswer(500, builderapi.ErrorBody{Error: strings.Repeat("a", 140) + " wifi-secret-1 " + strings.Repeat("a", 3000)}),
	})
	got = h.build()
	if got.State != model.BuildFailed || strings.Contains(got.Error, "wifi-sec") || !strings.HasPrefix(got.Error, "fetching the image failed: ") ||
		utf8.RuneCountInString(got.Error) > maxErrText+len("...") {
		t.Fatalf("failed image request: %d runes, %.120q", utf8.RuneCountInString(got.Error), got.Error)
	}
}

// Why (CLAUDE.md safety rule 4, #895): a build script that prints its environment or a request it made shows the
// builder token; the stored log must not, the token lets anyone who reads it start builds.
func TestTheBuilderTokenIsHiddenInTheLog(t *testing.T) {
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/builds/{id}": jsonAnswer(200, builderapi.Build{State: builderapi.StateFailed, Error: "x"}),
		"GET /v1/builds/{id}/log": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "Authorization: Bearer "+testToken+"\n")
		},
	})
	if got := h.build(); strings.Contains(got.Log, testToken) || !strings.Contains(got.Log, "Bearer [hidden]") {
		t.Fatalf("log = %q", got.Log)
	}
}

// syncWriter is a log the service's goroutines write while the test reads it.
type syncWriter struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Why: an answer that is not the builder's (junk, no id, a redirect to another host) must fail the build at once;
// a redirect is never followed, because it would take the token and the profile files to another address.
func TestAnswersThatAreNotTheBuilders(t *testing.T) {
	redirected := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	defer other.Close()
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"junk":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202); _, _ = io.WriteString(w, "<html>") }, "not"},
		"no id": {jsonAnswer(202, builderapi.BuildCreated{}), "did not name"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}, "answered 307"},
	} {
		h, _ := edgeHarness(t, map[string]http.HandlerFunc{"POST /v1/builds": tc.h})
		if got := h.build(); got.State != model.BuildFailed || !strings.Contains(got.Error, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if redirected {
		t.Error("the client followed a redirect")
	}
}

// Why (#896, #1550): success is only success with the image the builder described. A build without an image, an image
// that cannot be fetched or ends early, and one whose bytes differ from the size and SHA-256 the builder reported all fail, and
// none of them leaves an image in custom firmware.
func TestImageProblemsFailTheBuild(t *testing.T) {
	img := make([]byte, 1100)
	hdr, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "firmware-headers", "tasmota.bin.gz.hdr"))
	if err != nil {
		t.Fatal(err)
	}
	copy(img, hdr)
	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(img) }
	cut := func(w http.ResponseWriter, _ *http.Request) { // promises more than it sends: the read ends early
		w.Header().Set("Content-Length", strconv.Itoa(2*len(img)))
		_, _ = w.Write(img)
	}
	done := func(im *builderapi.Image) http.HandlerFunc {
		return jsonAnswer(200, builderapi.Build{State: builderapi.StateSucceeded, Image: im})
	}
	described := &builderapi.Image{Name: "tasmota.bin", Size: 5, SHA256: "00"}
	for name, tc := range map[string]struct {
		routes map[string]http.HandlerFunc
		want   string
	}{
		"no image": {map[string]http.HandlerFunc{"GET /v1/builds/{id}": done(nil)}, "without an image"},
		"fetch":    {map[string]http.HandlerFunc{"GET /v1/builds/{id}": done(described)}, "fetching the image failed: the builder answered 404"},
		"cut":      {map[string]http.HandlerFunc{"GET /v1/builds/{id}": done(described), "GET /v1/builds/{id}/image": cut}, "fetching the image failed: unexpected EOF"},
		"mismatch": {map[string]http.HandlerFunc{"GET /v1/builds/{id}": done(described), "GET /v1/builds/{id}/image": serve}, "not the one the builder described"},
	} {
		h, _ := edgeHarness(t, tc.routes)
		got := h.build()
		if got.State != model.BuildFailed || !strings.Contains(got.Error, tc.want) || got.ArtifactID != 0 {
			t.Errorf("%s: %+v", name, got)
		}
		if arts, _ := h.st.ListArtifacts(ctx); len(arts) != 0 {
			t.Errorf("%s: the refused image stayed: %+v", name, arts)
		}
	}
}

// Why: stopping TasmoFleet while a status request hangs must still end the build (no goroutine left behind, no
// build left running).
func TestStopWhileTheBuilderHangs(t *testing.T) {
	entered := make(chan struct{}, 1)
	hang := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"GET /v1/builds/{id}": hang})
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	h.svc.Close()
	if got, _ := h.svc.Build(ctx, b.ID); got.State != model.BuildFailed || got.Error != "TasmoFleet stopped during the build" {
		t.Fatalf("build = %+v", got)
	}
}

// failStore fails the calls a test names, so the error paths of the service are taken.
type failStore struct {
	store.BuildStore
	fail map[string]bool
}

var errStore = errors.New("disk full")

func (f failStore) ActiveFirmwareBuilds(ctx context.Context) ([]model.FirmwareBuild, error) {
	if f.fail["active"] {
		return nil, errStore
	}
	return f.BuildStore.ActiveFirmwareBuilds(ctx)
}

func (f failStore) BuildProfileFiles(ctx context.Context, id model.BuildProfileID) (map[string][]byte, error) {
	if f.fail["files"] {
		return nil, errStore
	}
	return f.BuildStore.BuildProfileFiles(ctx, id)
}

func (f failStore) CreateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) (model.BuildID, error) {
	if f.fail["create"] {
		return 0, errStore
	}
	return f.BuildStore.CreateFirmwareBuild(ctx, b)
}

func (f failStore) UpdateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) error {
	if f.fail["update"] {
		return errStore
	}
	return f.BuildStore.UpdateFirmwareBuild(ctx, b)
}

// Why: a store that fails must stop a build before anything is sent, and Recover must report it; a failed write
// of the build row is logged and does not stop the build.
func TestStoreErrors(t *testing.T) {
	h, sc := edgeHarness(t, nil)
	p := h.profile("p", model.ChipESP8266, "tasmota")
	for _, k := range []string{"files", "create"} {
		h.svc.st = failStore{h.st, map[string]bool{k: true}}
		if _, err := h.svc.StartBuild(ctx, "adam", p.ID); !errors.Is(err, errStore) {
			t.Errorf("%s: StartBuild = %v", k, err)
		}
		if _, err := h.svc.UpdateProfile(ctx, p.ID, ProfileInput{Name: "p", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1"}); k == "files" && !errors.Is(err, errStore) {
			t.Errorf("UpdateProfile = %v", err)
		}
	}
	if n := sc.count.n(); n != 0 {
		t.Fatalf("%d requests went out", n)
	}
	h.svc.st = failStore{h.st, map[string]bool{"active": true}}
	if err := h.svc.Recover(ctx); !errors.Is(err, errStore) {
		t.Errorf("Recover = %v", err)
	}
	h.svc.st = failStore{h.st, map[string]bool{"update": true}}
	h.svc.Configure("", "")
	h.svc.Configure(h.srv.URL, testToken)
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil || b.RemoteID == "" {
		t.Fatalf("a failing row update stopped the build: %+v, %v", b, err)
	}
}

// Why: Recover must still mark an orphan failed when the builder refuses to remove it (other than 404).
func TestRecoverWhenTheBuilderRefusesTheRemoval(t *testing.T) {
	h, sc := edgeHarness(t, map[string]http.HandlerFunc{"DELETE /v1/builds/{id}": jsonAnswer(503, builderapi.ErrorBody{Error: "still stopping"})})
	id, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileName: "p", State: model.BuildRunning, RemoteID: "r9"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.svc.Build(ctx, id); got.State != model.BuildFailed || !sc.count.has("DELETE /v1/builds/r9") {
		t.Fatalf("orphan = %+v", got)
	}
}

// Why: a malformed address in a client must give an error, never a request somewhere else.
func TestClientWithABrokenBaseFails(t *testing.T) {
	c := &client{base: "http://[::1", token: testToken, hc: http.DefaultClient}
	if _, err := c.status(ctx, "x"); err == nil {
		t.Fatal("a broken base address sent a request")
	}
	if _, err := c.logFrom(ctx, "x", 0); err == nil {
		t.Fatal("logFrom with a broken base")
	}
}

// clock is a test clock that moves only when a test handler moves it.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// Why (#896): the docs promise that a builder which does not answer for a minute fails the build, so the one build
// slot is free again. A builder that accepts the connection and never answers makes every poll wait the 30 s request
// timeout: counted in polls (30 in a row), that took about 15 minutes. An answer in between starts the minute again.
func TestABuilderThatStopsAnsweringFailsTheBuildAfterAMinute(t *testing.T) {
	clk := newClock()
	var mu sync.Mutex
	polls := 0
	status := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		polls++
		n := polls
		mu.Unlock()
		if n == 2 { // the builder answers once, after 30 s without an answer
			_, _ = io.WriteString(w, `{"state":"running"}`)
			return
		}
		clk.add(requestTimeout) // a poll that waited for its timeout
		jsonAnswer(http.StatusGatewayTimeout, builderapi.ErrorBody{Error: "no answer"})(w, r)
	}
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"GET /v1/builds/{id}": status})
	h.svc.now = clk.now
	got := h.build()
	mu.Lock()
	defer mu.Unlock()
	if got.State != model.BuildFailed || !strings.HasPrefix(got.Error, "the builder did not answer") {
		t.Fatalf("build = %+v", got)
	}
	// 30 s unanswered, one answer, then 2 x 30 s unanswered = a minute since the last answer.
	if polls != 4 {
		t.Fatalf("the build failed after %d polls, want 4 (a minute after the last answer)", polls)
	}
}

// Why (#896): the compiler error is at the end of the log, and the build is deleted on the builder right after it
// ends. When more than one chunk (1 MiB) arrived since the last read, for example after polls that failed, the read
// after the final status must go on to the end, or that error is lost for good.
func TestAFinalLogIsReadToItsEnd(t *testing.T) {
	const last = "error: 'x' was not declared in this scope\n"
	line := "Compiling .pio/build/tasmota/lib/file.cpp.o\n"
	full := strings.Repeat(line, (2*maxLogChunk+maxLogChunk/2)/len(line)) + last
	logRoute := func(w http.ResponseWriter, r *http.Request) {
		from, err := strconv.Atoi(r.URL.Query().Get("from"))
		if err != nil || from > len(full) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, full[from:])
	}
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/builds/{id}":     jsonAnswer(http.StatusOK, builderapi.Build{State: builderapi.StateFailed, Error: "exit 1"}),
		"GET /v1/builds/{id}/log": logRoute,
	})
	got := h.build()
	if got.State != model.BuildFailed || !strings.HasSuffix(got.Log, last) {
		t.Fatalf("state %s, log ends with %q", got.State, got.Log[max(0, len(got.Log)-80):])
	}
}

// within fails the test when fn does not return within two seconds.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s waited for the request to the builder", what)
	}
}

type startResult struct {
	b   model.FirmwareBuild
	err error
}

// hangingStart starts a build whose POST the builder holds until the returned func is called (or the request
// ends) and returns once the builder has the request.
func hangingStart(t *testing.T, routes map[string]http.HandlerFunc) (*harness, *scripted, func(), <-chan startResult) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	post := func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"id":"b1"}`)
	}
	if routes == nil {
		routes = map[string]http.HandlerFunc{}
	}
	routes["POST /v1/builds"] = post
	h, sc := edgeHarness(t, routes)
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free) // runs before the server and the service close
	p := h.profile("p", model.ChipESP8266, "tasmota")
	res := make(chan startResult, 1)
	go func() {
		b, err := h.svc.StartBuild(ctx, "adam", p.ID)
		res <- startResult{b, err}
	}()
	<-entered
	return h, sc, free, res
}

func waitStart(t *testing.T, res <-chan startResult) startResult {
	t.Helper()
	select {
	case r := <-res:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("StartBuild did not return")
		return startResult{}
	}
}

// Why (#896): sending a build can wait the 30 s request timeout (a builder host that is off, or one that never
// answers). The page asks Enabled on every render, a settings save calls Configure and shutdown calls Close: none of
// them may wait for that request. A settings change during the request must still reach the build: it was sent to
// the old builder, which is told with the old token to drop it, and the build ends failed.
func TestAHangingStartHoldsNothingUp(t *testing.T) {
	t.Run("settings change", func(t *testing.T) {
		// The old builder refuses the DELETE: the build still ends failed (the refusal is only logged).
		h, sc, release, res := hangingStart(t, map[string]http.HandlerFunc{"DELETE /v1/builds/{id}": jsonAnswer(503, builderapi.ErrorBody{Error: "busy"})})
		var on bool
		within(t, "Enabled", func() { on = h.svc.Enabled() })
		if !on {
			t.Fatal("the builder reads as off while a build starts")
		}
		ps, err := h.svc.Profiles(ctx)
		if err != nil || len(ps) != 1 {
			t.Fatalf("profiles = %v, %v", ps, err)
		}
		if _, err := h.svc.StartBuild(ctx, "adam", ps[0].ID); !errors.Is(err, ErrBusy) {
			t.Fatalf("a second start = %v, want ErrBusy", err)
		}
		if err := h.svc.DeleteProfile(ctx, ps[0].ID); !errors.Is(err, ErrBusy) {
			t.Fatalf("deleting the profile being sent = %v, want ErrBusy", err)
		}
		within(t, "Configure", func() { h.svc.Configure("", "") })
		release()
		r := waitStart(t, res)
		if r.err != nil || r.b.State != model.BuildFailed || r.b.Error != "the builder settings changed" {
			t.Fatalf("StartBuild = %+v, %v", r.b, r.err)
		}
		if !sc.count.has("DELETE /v1/builds/b1 " + testToken) {
			t.Fatal("the old builder was not told to drop the build")
		}
		if got, _ := h.svc.Build(ctx, r.b.ID); got.State != model.BuildFailed {
			t.Fatalf("stored build = %+v", got)
		}
		if ends := h.aud.ends(r.b.ID); len(ends) != 1 || !strings.Contains(ends[0].Detail, "the builder settings changed") { // #1550
			t.Fatalf("build.end rows = %+v; want one with the reason", ends)
		}
	})
	t.Run("close", func(t *testing.T) {
		h, _, _, res := hangingStart(t, nil)
		within(t, "Close", h.svc.Close)
		r := waitStart(t, res)
		if r.err != nil || r.b.State != model.BuildFailed || r.b.Error != "TasmoFleet stopped during the build" {
			t.Fatalf("StartBuild = %+v, %v", r.b, r.err)
		}
		if got, _ := h.svc.Build(ctx, r.b.ID); got.State != model.BuildFailed {
			t.Fatalf("stored build = %+v", got)
		}
		if _, err := h.svc.StartBuild(ctx, "adam", r.b.ProfileID); !errors.Is(err, ErrOff) {
			t.Fatalf("a start after Close = %v, want ErrOff", err)
		}
	})
	t.Run("close after the builder accepted", func(t *testing.T) {
		// Close runs between the builder's answer and the start of the poller: no poller may start under the
		// ended service, and the builder must be told to drop the build it accepted.
		h, sc := edgeHarness(t, nil)
		p := h.profile("p", model.ChipESP8266, "tasmota")
		closed := make(chan struct{})
		h.svc.st = hookStore{BuildStore: h.st, onUpdate: func(b model.FirmwareBuild) {
			if b.RemoteID != "" && b.State == model.BuildQueued {
				go func() { h.svc.Close(); close(closed) }()
				<-h.svc.life.Done()
			}
		}}
		b, err := h.svc.StartBuild(ctx, "adam", p.ID)
		if err != nil || b.State != model.BuildFailed || b.Error != "TasmoFleet stopped during the build" {
			t.Fatalf("StartBuild = %+v, %v", b, err)
		}
		<-closed
		if !sc.count.has("DELETE /v1/builds/b1 "+testToken) || sc.count.has("GET /v1/builds/b1") {
			t.Fatalf("requests = %v", sc.count.reqs)
		}
		if got, _ := h.svc.Build(ctx, b.ID); got.State != model.BuildFailed {
			t.Fatalf("stored build = %+v", got)
		}
		if ends := h.aud.ends(b.ID); len(ends) != 1 || !strings.Contains(ends[0].Detail, "TasmoFleet stopped during the build") { // #1550
			t.Fatalf("build.end rows = %+v; want one with the reason", ends)
		}
	})
}

// hookStore calls onUpdate before every build row update.
type hookStore struct {
	store.BuildStore
	onUpdate func(model.FirmwareBuild)
}

func (h hookStore) UpdateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) error {
	h.onUpdate(b)
	return h.BuildStore.UpdateFirmwareBuild(ctx, b)
}
