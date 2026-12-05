package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/metrics"
	"github.com/hellwand/tasmofleet/internal/model"
)

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time                       { return c.now }
func (c fixedClock) After(time.Duration) <-chan time.Time { return make(chan time.Time) }

type fakeIndex struct {
	firmware.Cache // never used; only Refresher/StatusReporter matter
	st             firmware.IndexStatus
	refreshes      atomic.Int32
}

func (f *fakeIndex) Refresh(context.Context) error     { f.refreshes.Add(1); return nil }
func (f *fakeIndex) IndexStatus() firmware.IndexStatus { return f.st }

func scrape(reg *metrics.Registry) string {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.RemoteAddr = "127.0.0.1:1"
	reg.Handler().ServeHTTP(rec, req)
	return rec.Body.String()
}

// Why: an alert on "index older than X" must also fire when the index never
// loaded, so the age counts from process start in that case.
func TestFirmwareIndexAge(t *testing.T) {
	start := time.Date(2026, 10, 19, 8, 0, 0, 0, time.UTC)
	now := start.Add(2 * time.Hour)
	if got := firmwareIndexAge(firmware.IndexStatus{}, start, now); got != 7200 {
		t.Errorf("never loaded: %v, want 7200 (since start)", got)
	}
	st := firmware.IndexStatus{Loaded: true, LastSuccess: now.Add(-90 * time.Second)}
	if got := firmwareIndexAge(st, start, now); got != 90 {
		t.Errorf("loaded: %v, want 90", got)
	}
}

// The wiring: the refresh happens without a click and the gauge is exported.
func TestSuperviseFirmwareIndexRefreshesAndExportsAge(t *testing.T) {
	reg := metrics.NewRegistry()
	now := time.Date(2026, 10, 19, 8, 0, 0, 0, time.UTC)
	f := &fakeIndex{st: firmware.IndexStatus{Loaded: true, LastSuccess: now.Add(-time.Minute)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		superviseFirmwareIndex(ctx, f, metrics.NewStandard(reg, "test", false).FirmwareIndexAge, firmwareIndexOptions{Clock: fixedClock{now}, Interval: 0, GaugeEvery: 5 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	// The gauge is set right away while the refresher runs in its own goroutine,
	// so wait for both instead of assuming the refresh happened first.
	for !strings.Contains(scrape(reg), "tasmofleet_firmware_index_age_seconds 60") || f.refreshes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("gauge missing or no refresh (refreshes = %d):\n%s", f.refreshes.Load(), scrape(reg))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if f.refreshes.Load() != 1 {
		t.Fatalf("refreshes = %d, want 1 without any click", f.refreshes.Load())
	}
	cancel()
	<-done
}

// releasedCache is the firmware cache as the builder sees it: a cached index whose newest release is 16.0.0, and a
// prune that is counted.
type releasedCache struct{ pruneFake }

func (*releasedCache) CachedReleases() []firmware.Release {
	return []firmware.Release{{Version: "15.0.1"}, {Version: "16.0.0"}}
}

// Why (#898): a new Tasmota release becomes known with an index refresh, and a profile that follows releases must be
// rebuilt (or, once its build at that release succeeded, moved to it) from there, without an admin opening a page.
// The hook after a refresh must still prune the cache and must also run the builder's check against the index of the
// cache the builder was set up with. A following profile at v15.0.1 with a succeeded build at v16.0.0 must be at
// v16.0.0 after one refresh hook, with the builder itself off.
func TestIndexRefreshPrunesAndFollowsReleases(t *testing.T) {
	st := newTestStore(t)
	pid, err := st.CreateBuildProfile(context.Background(), model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266,
		Env: "tasmota", TasmotaTag: "v15.0.1", FollowReleases: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFirmwareBuild(context.Background(), model.FirmwareBuild{ProfileID: pid, ProfileName: "plugs", TasmotaTag: "v16.0.0", Env: "tasmota",
		State: model.BuildSucceeded}); err != nil {
		t.Fatal(err)
	}
	c := &releasedCache{}
	a := &runtime{svc: &Services{Store: st, Sys: auditKeepSys(t, time.Hour), Audit: audit.New(st, quiet, nil)}, cache: c, log: quiet}
	a.setupBuilder(context.Background())
	t.Cleanup(a.builder.Close)
	a.afterIndexRefresh(context.Background())
	if len(c.calls) != 1 {
		t.Errorf("prune ran %d times, want once per refresh", len(c.calls))
	}
	if p, err := st.BuildProfile(context.Background(), pid); err != nil || p.TasmotaTag != "v16.0.0" {
		t.Errorf("profile = %+v, %v; the refresh must move a following profile to the release its build succeeded at", p, err)
	}
}

// buildingCache is a releasedCache that can also keep a built image, which is what the builder needs to start a build.
type buildingCache struct{ releasedCache }

func (*buildingCache) AddCustom(context.Context, firmware.CustomInput) (firmware.CustomImage, error) {
	return firmware.CustomImage{}, nil
}

// Why (#1585): the admin presses "Check for new releases now" to get the rebuild of a profile that follows Tasmota
// releases; only the background refresh ran that check, so the click did nothing for up to FIRMWARE_REFRESH_INTERVAL.
// The click's hook must start exactly one system build at the newest release (the builder here refuses it at once, so
// the build is stored as failed, which is still the one attempt of the release), must return before the builder was
// asked (the request must not wait for the network), and a second click or a background refresh at the same release
// must not start another one.
func TestManualCheckStartsTheFollowRebuildOnce(t *testing.T) {
	var starts atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/health":
			<-gate // the health check is the network call the click must not wait for
			_, _ = w.Write([]byte(`{"version":"1","platformio":"6","busy":false}`))
		case "POST /v1/builds":
			starts.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"a build is running"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // runs before srv.Close: a failing test must not leave the handler waiting
	st := newTestStore(t)
	files := map[string][]byte{"user_config_override.h": []byte("#define USE_KEYBOARD\n"), "platformio_tasmota_cenv.ini": []byte("[env:tasmota-own]\nbuild_flags = ${env.build_flags}\n")}
	pid, err := st.CreateBuildProfile(context.Background(), model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266,
		Env: "tasmota", TasmotaTag: "v15.0.1", FollowReleases: true}, files)
	if err != nil {
		t.Fatal(err)
	}
	a := &runtime{svc: &Services{Store: st, Sys: auditKeepSys(t, time.Hour), Audit: audit.New(st, quiet, nil)}, cache: &buildingCache{}, log: quiet, bgContext: context.Background()}
	a.setupBuilder(context.Background())
	t.Cleanup(a.builder.Close)
	a.builder.Configure(srv.URL, "0123456789abcdef0123456789abcdef-token")

	returned := make(chan struct{})
	go func() { a.followAfterManualCheck(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook waited for the builder: the click's answer would wait for the network")
	}
	release()
	a.followAfterManualCheck() // a second click while the first check may still run
	a.bgWG.Wait()
	builds, err := st.ListFirmwareBuilds(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 || builds[0].TasmotaTag != "v16.0.0" || builds[0].StartedBy != "system" || starts.Load() != 1 {
		t.Fatalf("builds = %+v, builder starts = %d; want one system build at v16.0.0", builds, starts.Load())
	}
}

// Without the builder (never set up) the click only refreshes: the hook is a no-op and must not panic.
func TestManualCheckWithoutABuilderDoesNothing(t *testing.T) {
	a := &runtime{log: quiet, bgContext: context.Background()}
	a.followAfterManualCheck()
	a.bgWG.Wait()
}

// Why (#1585): the check is worth nothing if the web layer is never given it; the dependency web.Deps gets must be the
// hook that runs the builder's check (here without a builder, so it is the no-op, but it must be set).
func TestWebDepsCarryTheManualCheckHook(t *testing.T) {
	a := &runtime{svc: &Services{}, log: quiet}
	if a.webDeps(nil, nil).FirmwareChecked == nil {
		t.Fatal("web.Deps.FirmwareChecked is not wired: \"Check for new releases now\" would not start a rebuild")
	}
}
