package app

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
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
