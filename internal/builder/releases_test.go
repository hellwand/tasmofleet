package builder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// fakeIndex is the cached release index: the versions it lists, newest anywhere.
type fakeIndex struct {
	mu       sync.Mutex
	versions []string
}

func (f *fakeIndex) CachedReleases() []firmware.Release {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []firmware.Release
	for _, v := range f.versions {
		out = append(out, firmware.Release{Version: v})
	}
	return out
}

func (f *fakeIndex) set(versions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions = versions
}

// withIndex gives the harness's service an index whose newest release is 16.0.0. It is set before any build runs.
func (h *harness) withIndex() *fakeIndex {
	idx := &fakeIndex{versions: []string{"15.0.1", "16.0.0", "15.2.0"}}
	h.svc.index = idx
	return idx
}

// following stores an ESP8266 profile at tag with the follow switch as given.
func (h *harness) following(name, tag string, follow bool) model.BuildProfile {
	h.t.Helper()
	p, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Name: name, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: tag, FollowReleases: follow,
		Files: map[string][]byte{"user_config_override.h": []byte(overrideH), "platformio_tasmota_cenv.ini": []byte(cenvIni)}})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) builds(id model.BuildProfileID) []model.FirmwareBuild {
	h.t.Helper()
	bs, err := h.svc.Builds(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return bs
}

func (h *harness) tag(id model.BuildProfileID) string {
	h.t.Helper()
	p, err := h.svc.Profile(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return p.TasmotaTag
}

// eventually fails the test when cond does not hold within 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Why (#898, Discussion #311): an admin who switches "Rebuild for each new Tasmota release" on expects one image of
// the profile per new release without doing anything: TasmoFleet starts the build at the newest release on its own,
// as "system" (the audit must not name a person who did nothing), moves the profile to that release only once the
// image exists, and never builds the same release twice. The audit rows name profile, tags and env, never a file's
// content (CLAUDE.md safety rule 4).
func TestFollowRebuildsOnceAtTheNewReleaseAndMovesTheTagOnSuccess(t *testing.T) {
	h := newHarness(t, false)
	h.withIndex()
	p := h.following("plugs", "v15.0.1", true)
	h.svc.FollowReleases(ctx)
	bs := h.builds(p.ID)
	if len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" || bs[0].StartedBy != systemActor {
		t.Fatalf("builds = %+v; want one build at v16.0.0 started by system", bs)
	}
	got := h.wait(bs[0].ID)
	if got.State != model.BuildSucceeded || got.SourceVersion != "16.0.0" {
		t.Fatalf("build = %+v", got)
	}
	eventually(t, "the move of the tag to v16.0.0", func() bool { return h.tag(p.ID) == "v16.0.0" })
	if cur, err := h.svc.CurrentInputs(ctx, p.ID); err != nil || cur != got.InputsSHA256 {
		t.Errorf("inputs now %s, of the build %s, %v; the image built at the new release must not read as outdated", cur, got.InputsSHA256, err)
	}

	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 1 {
		t.Fatalf("a second check built again: %+v", bs)
	}

	var rebuild, moved bool
	h.aud.mu.Lock()
	defer h.aud.mu.Unlock()
	for _, e := range h.aud.events {
		for _, s := range secrets {
			if strings.Contains(e.Detail, s) {
				t.Errorf("audit %s carries %q: %s", e.Action, s, e.Detail)
			}
		}
		switch e.Action {
		case "firmware.builder.build.rebuild":
			rebuild = e.Actor == systemActor && e.Target == buildTarget(got.ID) && e.Result == "ok" && strings.Contains(e.Detail, `"tasmota":"v16.0.0"`)
		case "firmware.builder.profile.update":
			moved = e.Actor == systemActor && strings.Contains(e.Detail, `"tasmota":"v16.0.0"`) && strings.Contains(e.Detail, `"from":"v15.0.1"`)
		}
	}
	if !rebuild || !moved {
		t.Errorf("audit rebuild %v, tag move %v: both must be recorded as system: %+v", rebuild, moved, h.aud.events)
	}
}

// Why (#898): a build starts on its own only where the admin asked for it and only once per release. None of the
// profiles below may get a build: one already at or above the newest release, one whose build at that release already
// failed (one attempt per release: a failure is shown, not retried in a loop), a development profile or a shared part
// (both are checked here, not only on save), and one with follow off. Each is named "a" so it comes first: a check
// that wrongly took it would start it instead of the control profile "due", which must get the one build at v16.0.0.
func TestFollowStartsNothingWhereItMustNot(t *testing.T) {
	for name, setup := range map[string]func(h *harness) model.BuildProfileID{
		"tag at the release":    func(h *harness) model.BuildProfileID { return h.following("a", "v16.0.0", true).ID },
		"tag above the release": func(h *harness) model.BuildProfileID { return h.following("a", "v16.1.0", true).ID },
		"failed at the release": func(h *harness) model.BuildProfileID {
			p := h.following("a", "v15.0.1", true)
			if _, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: "a", TasmotaTag: "v16.0.0", Env: "tasmota", State: model.BuildFailed}); err != nil {
				h.t.Fatal(err)
			}
			return p.ID
		},
		"development": func(h *harness) model.BuildProfileID {
			id, err := h.st.CreateBuildProfile(ctx, model.BuildProfile{Name: "a", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota",
				TasmotaTag: builderapi.Development, FollowReleases: true}, nil)
			if err != nil {
				h.t.Fatal(err)
			}
			return id
		},
		"shared part": func(h *harness) model.BuildProfileID {
			id, err := h.st.CreateBuildProfile(ctx, model.BuildProfile{Name: "a", Kind: model.BuildKindShared, TasmotaTag: "v15.0.1", FollowReleases: true}, nil)
			if err != nil {
				h.t.Fatal(err)
			}
			return id
		},
		"follow off": func(h *harness) model.BuildProfileID { return h.following("a", "v15.0.1", false).ID },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, false)
			h.withIndex()
			id := setup(h)
			before := len(h.builds(id))
			due := h.following("due", "v15.0.1", true)
			h.svc.FollowReleases(ctx)
			if bs := h.builds(id); len(bs) != before {
				t.Fatalf("builds of the excluded profile: %+v; want none started", bs)
			}
			if bs := h.builds(due.ID); len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" {
				t.Fatalf("builds of the control profile: %+v; want the one build at v16.0.0", bs)
			}
		})
	}
}

// Why (#898): with the builder off, or before the first index refresh (no newest release is known), a check must start
// nothing and send nothing; it must not use up the attempt either, so the build starts with the first check after the
// builder is set up or the index has loaded.
func TestFollowWaitsForTheBuilderAndTheIndex(t *testing.T) {
	for name, tc := range map[string]struct {
		off, on func(h *harness, idx *fakeIndex)
	}{
		"builder off":  {func(h *harness, _ *fakeIndex) { h.svc.Configure("", "") }, func(h *harness, _ *fakeIndex) { h.svc.Configure(h.srv.URL, testToken) }},
		"no index yet": {func(_ *harness, idx *fakeIndex) { idx.set() }, func(_ *harness, idx *fakeIndex) { idx.set("15.0.1", "16.0.0") }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, false)
			idx := h.withIndex()
			p := h.following("plugs", "v15.0.1", true)
			tc.off(h, idx)
			h.svc.FollowReleases(ctx)
			if bs := h.builds(p.ID); len(bs) != 0 || h.count.has("POST /v1/builds") {
				t.Fatalf("builds %+v, requests %v; want nothing started", bs, h.count.reqs)
			}
			tc.on(h, idx)
			h.svc.FollowReleases(ctx)
			if bs := h.builds(p.ID); len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" {
				t.Fatalf("builds %+v; want the build at v16.0.0 once the check can run", bs)
			}
		})
	}
}

// Why (#898): after a Tasmota release the builder may be busy with an admin's build. The following profile must wait,
// without using up its one attempt at the release, and start on its own when that build ends; it must not need the
// next index refresh, which can be a day away.
func TestFollowWaitsForABusySlotAndStartsAtTheBuildEnd(t *testing.T) {
	h := newHarness(t, false)
	h.withIndex()
	gate := make(chan struct{})
	h.runner.set(func(f *fakeRunner) { f.gate = gate })
	other := h.following("other", "v15.0.1", false)
	ob, err := h.svc.StartBuild(ctx, "adam", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.waitRunning(ob.ID)
	// The running build has read its runner settings; the next build gets other bytes (an identical image is refused).
	h.runner.set(func(f *fakeRunner) { f.gate, f.stamp = nil, "2" })
	p := h.following("plugs", "v15.0.1", true)
	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 0 {
		t.Fatalf("a build started while the builder was busy: %+v", bs)
	}
	close(gate)
	eventually(t, "the build at v16.0.0 after the admin's build", func() bool {
		bs := h.builds(p.ID)
		return len(bs) == 1 && bs[0].TasmotaTag == "v16.0.0" && bs[0].StartedBy == systemActor
	})
	eventually(t, "the move of the tag to v16.0.0", func() bool { return h.tag(p.ID) == "v16.0.0" })
}

// Why (#898): the builder can be busy with a build TasmoFleet does not follow (another instance, or one a restart
// lost), or not answer at all. Neither may use up the one attempt at the release: no build row, nothing sent, and the
// next check starts the build once the builder is free.
func TestFollowAsksTheBuilderBeforeItStarts(t *testing.T) {
	var answer atomic.Value
	answer.Store(`{"busy":true}`)
	h, sc := edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) {
			a := answer.Load().(string)
			if a == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(a))
		},
	})
	h.withIndex()
	p := h.following("plugs", "v15.0.1", true)
	for _, a := range []string{`{"busy":true}`, ""} {
		answer.Store(a)
		h.svc.FollowReleases(ctx)
		if bs := h.builds(p.ID); len(bs) != 0 || sc.count.has("POST /v1/builds") {
			t.Fatalf("health %q: builds %+v; want none and nothing sent", a, bs)
		}
	}
	answer.Store(`{"busy":false}`)
	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" || !sc.count.has("POST /v1/builds") {
		t.Fatalf("builds %+v; want the build at v16.0.0 once the builder is free", bs)
	}
}

// Why (#898): only a succeeded build moves a profile to the new release; after a failed one the profile stays where
// it is, its devices keep the image that works, and the release is not tried again on its own (the build page shows
// the failure; the way out is to set the tag by hand).
func TestFollowKeepsTheTagAfterAFailedBuild(t *testing.T) {
	h := newHarness(t, false)
	h.withIndex()
	h.runner.set(func(f *fakeRunner) { f.fail = true })
	p := h.following("plugs", "v15.0.1", true)
	h.svc.FollowReleases(ctx)
	bs := h.builds(p.ID)
	if len(bs) != 1 {
		t.Fatalf("builds = %+v", bs)
	}
	if got := h.wait(bs[0].ID); got.State != model.BuildFailed {
		t.Fatalf("build = %+v", got)
	}
	h.svc.FollowReleases(ctx)
	if tag, bs := h.tag(p.ID), h.builds(p.ID); tag != "v15.0.1" || len(bs) != 1 {
		t.Fatalf("tag %s, builds %+v; want v15.0.1 and no second attempt", tag, bs)
	}
}

// Why (#898): the move is derived from the stored builds, not from memory, so it heals itself: a succeeded build at
// the release (TasmoFleet stopped before it moved the tag) moves the tag at the next check without a new build. But an
// admin who switched follow off meanwhile keeps the tag they have.
func TestFollowMovesTheTagFromAStoredSuccessUnlessFollowWasSwitchedOff(t *testing.T) {
	h := newHarness(t, false)
	h.withIndex()
	p := h.following("plugs", "v15.0.1", true)
	off := h.following("kept", "v15.0.1", true)
	for _, id := range []model.BuildProfileID{p.ID, off.ID} {
		if _, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: id, ProfileName: "x", TasmotaTag: "v16.0.0", Env: "tasmota", State: model.BuildSucceeded}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.svc.UpdateProfile(ctx, off.ID, ProfileInput{Name: "kept", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1"}); err != nil {
		t.Fatal(err)
	}
	h.svc.FollowReleases(ctx)
	if tag := h.tag(p.ID); tag != "v16.0.0" {
		t.Errorf("tag %s; a stored success at v16.0.0 must move it", tag)
	}
	if tag := h.tag(off.ID); tag != "v15.0.1" {
		t.Errorf("tag %s; follow is off, the admin's tag must stay", tag)
	}
	if h.count.has("POST /v1/builds") {
		t.Errorf("a build was started: %v", h.count.reqs)
	}
}

// Why (#898, lifecycle): a build at the release that a restart interrupted is ended as failed by Recover and counts as
// the one attempt at that release; it is not started again behind the admin's back after every restart. The next
// release is built as usual (the way out is a new release or the tag set by hand).
func TestFollowDoesNotRetryABuildARestartEnded(t *testing.T) {
	h := newHarness(t, false)
	idx := h.withIndex()
	p := h.following("plugs", "v15.0.1", true)
	if _, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: "plugs", TasmotaTag: "v16.0.0", Env: "tasmota",
		State: model.BuildRunning, StartedBy: systemActor}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 1 || bs[0].State != model.BuildFailed || h.count.has("POST /v1/builds") {
		t.Fatalf("builds %+v; want the one failed build and nothing sent", bs)
	}
	idx.set("15.0.1", "16.0.0", "16.1.0")
	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 2 || bs[0].TasmotaTag != "v16.1.0" {
		t.Fatalf("builds %+v; want a build at the next release v16.1.0", bs)
	}
}

// failingStore is the store with the reads and the move FollowReleases uses failing on demand.
type failingStore struct {
	store.BuildStore
	profiles, builds, move, files atomic.Bool
	filesOf                       atomic.Int64 // a profile id whose files alone cannot be read; 0 is none
}

var errDisk = errors.New("disk I/O error")

func (f *failingStore) ListBuildProfiles(ctx context.Context) ([]model.BuildProfile, error) {
	if f.profiles.Load() {
		return nil, errDisk
	}
	return f.BuildStore.ListBuildProfiles(ctx)
}

func (f *failingStore) ListFirmwareBuilds(ctx context.Context, id model.BuildProfileID) ([]model.FirmwareBuild, error) {
	if f.builds.Load() {
		return nil, errDisk
	}
	return f.BuildStore.ListFirmwareBuilds(ctx, id)
}

func (f *failingStore) SetBuildProfileTag(ctx context.Context, id model.BuildProfileID, from, to string) (bool, error) {
	if f.move.Load() {
		return false, errDisk
	}
	return f.BuildStore.SetBuildProfileTag(ctx, id, from, to)
}

func (f *failingStore) BuildProfileFiles(ctx context.Context, id model.BuildProfileID) (map[string][]byte, error) {
	if f.files.Load() || f.filesOf.Load() == int64(id) {
		return nil, store.ErrUnreadable
	}
	return f.BuildStore.BuildProfileFiles(ctx, id)
}

// Why (#898): the check runs in the background, so a store that fails must not be passed over in silence (the admin
// reads in the log why no rebuild came), must start and move nothing on a guess, and must not use up the attempt: once
// the store answers again, the next check builds as usual. A profile whose files cannot be opened (secret.key
// replaced) gets no build row either.
func TestFollowLogsStoreErrorsAndUsesNothingUp(t *testing.T) {
	for name, tc := range map[string]struct {
		fail func(*failingStore) *atomic.Bool
		log  string
	}{
		"profiles": {func(f *failingStore) *atomic.Bool { return &f.profiles }, "reading the profiles for new releases"},
		"builds":   {func(f *failingStore) *atomic.Bool { return &f.builds }, "reading the builds of a following profile"},
		"files":    {func(f *failingStore) *atomic.Bool { return &f.files }, "the build for the new release did not start"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, false)
			h.withIndex()
			p := h.following("plugs", "v15.0.1", true)
			fs := &failingStore{BuildStore: h.st}
			logged := &syncWriter{}
			h.svc.st, h.svc.log = fs, slog.New(slog.NewTextHandler(logged, nil))
			tc.fail(fs).Store(true)
			h.svc.FollowReleases(ctx)
			tc.fail(fs).Store(false)
			if bs := h.builds(p.ID); len(bs) != 0 || h.count.has("POST /v1/builds") || !strings.Contains(logged.String(), tc.log) {
				t.Fatalf("builds %+v, log %q; want nothing started and %q logged", bs, logged.String(), tc.log)
			}
			h.svc.FollowReleases(ctx)
			if bs := h.builds(p.ID); len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" {
				t.Fatalf("builds %+v after the store answered again; want the build at v16.0.0", bs)
			}
		})
	}
	t.Run("move", func(t *testing.T) {
		h := newHarness(t, false)
		h.withIndex()
		p := h.following("plugs", "v15.0.1", true)
		if _, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: "plugs", TasmotaTag: "v16.0.0", Env: "tasmota", State: model.BuildSucceeded}); err != nil {
			t.Fatal(err)
		}
		fs := &failingStore{BuildStore: h.st}
		logged := &syncWriter{}
		h.svc.st, h.svc.log = fs, slog.New(slog.NewTextHandler(logged, nil))
		fs.move.Store(true)
		h.svc.FollowReleases(ctx)
		if tag := h.tag(p.ID); tag != "v15.0.1" || !strings.Contains(logged.String(), "moving a following profile") || h.moves() != 0 {
			t.Fatalf("tag %s, %d move rows, log %q; want no move, no audit and the error logged", tag, h.moves(), logged.String())
		}
		fs.move.Store(false)
		h.svc.FollowReleases(ctx)
		if tag := h.tag(p.ID); tag != "v16.0.0" || h.moves() != 1 {
			t.Fatalf("tag %s, %d move rows; want the move once the store answers", tag, h.moves())
		}
	})
}

// Why (#898, lifecycle): the due profiles are tried in name order. A profile that cannot start (its files cannot be
// read, so no build row exists and nothing is used up) would otherwise be first again at every check, and every
// following profile after it would never get its build at the new release, with nothing ending the wait. It is logged
// as a warning and passed over: the next due profile gets its one build, the broken one gets no row and keeps its
// attempt for the check after its files are readable again.
func TestFollowPassesOverAProfileThatCannotStart(t *testing.T) {
	h := newHarness(t, false)
	h.withIndex()
	a := h.following("a-plugs", "v15.0.1", true)
	b := h.following("b-plugs", "v15.0.1", true)
	fs := &failingStore{BuildStore: h.st}
	fs.filesOf.Store(int64(a.ID))
	logged := &syncWriter{}
	h.svc.st, h.svc.log = fs, slog.New(slog.NewTextHandler(logged, nil))
	h.svc.FollowReleases(ctx)
	bs := h.builds(b.ID)
	if len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" || bs[0].StartedBy != systemActor {
		t.Fatalf("builds of the second profile %+v; want its one build at v16.0.0 started by system", bs)
	}
	if got := h.wait(bs[0].ID); got.State != model.BuildSucceeded {
		t.Fatalf("build = %+v", got)
	}
	eventually(t, "the move of the second profile to v16.0.0", func() bool { return h.tag(b.ID) == "v16.0.0" })
	if bs := h.builds(a.ID); len(bs) != 0 {
		t.Fatalf("builds of the profile that cannot start %+v; want no row", bs)
	}
	if out := logged.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "the build for the new release did not start") ||
		!strings.Contains(out, fmt.Sprintf("profile=%d", a.ID)) {
		t.Fatalf("log %q; want a warning naming the profile that cannot start", out)
	}
}

// Why (#898, lifecycle): an admin may start a build between the health check and the start of the rebuild. That slot
// is the ordinary wait, not a broken profile: nothing is started, no attempt is used up, no further due profile is
// tried, and no warning sends the admin looking for a fault. The build at the new release comes once the admin's build
// ends.
func TestFollowStopsAtASlotTakenAfterTheHealthCheck(t *testing.T) {
	var svc atomic.Pointer[Service]
	var other model.BuildProfileID
	var once sync.Once
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{
		"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) {
			once.Do(func() { // the admin's build starts while the builder still says it is free
				if _, err := svc.Load().StartBuild(ctx, "adam", other); err != nil {
					t.Error(err)
				}
			})
			_, _ = w.Write([]byte(`{"busy":false,"features":["development"]}`))
		},
	})
	svc.Store(h.svc)
	h.withIndex()
	other = h.following("other", "v15.0.1", false).ID
	a := h.following("a-plugs", "v15.0.1", true)
	b := h.following("b-plugs", "v15.0.1", true)
	logged := &syncWriter{}
	h.svc.log = slog.New(slog.NewTextHandler(logged, nil))
	h.svc.FollowReleases(ctx)
	if na, nb := len(h.builds(a.ID)), len(h.builds(b.ID)); na != 0 || nb != 0 || strings.Contains(logged.String(), "did not start") {
		t.Fatalf("builds %d and %d, log %q; want none and no warning while the admin's build runs", na, nb, logged.String())
	}
	admin := h.builds(other)
	if len(admin) != 1 {
		t.Fatalf("admin builds %+v", admin)
	}
	if err := h.svc.CancelBuild(ctx, admin[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the build at v16.0.0 after the admin's build", func() bool {
		bs := h.builds(a.ID)
		return len(bs) == 1 && bs[0].TasmotaTag == "v16.0.0" && bs[0].StartedBy == systemActor
	})
}

// moves counts the tag moves in the audit log.
func (h *harness) moves() int {
	h.aud.mu.Lock()
	defer h.aud.mu.Unlock()
	n := 0
	for _, e := range h.aud.events {
		if e.Action == "firmware.builder.profile.update" && e.Actor == systemActor {
			n++
		}
	}
	return n
}

// Why (#898): an admin who saves another tag while a check runs keeps it, and the audit must not claim a move that
// did not happen; a profile nobody touched meanwhile is moved and recorded.
func TestFollowMoveLosesToAnEditSavedMeanwhile(t *testing.T) {
	h := newHarness(t, false)
	p := h.following("plugs", "v15.0.1", true)
	untouched := h.following("kitchen", "v15.0.1", true)
	read := p // what the check read
	if _, err := h.svc.UpdateProfile(ctx, p.ID, ProfileInput{Name: "plugs", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.2.0", FollowReleases: true}); err != nil {
		t.Fatal(err)
	}
	h.svc.moveTag(ctx, read, "v16.0.0")
	h.svc.moveTag(ctx, untouched, "v16.0.0")
	if tag := h.tag(p.ID); tag != "v15.2.0" {
		t.Errorf("tag %s; the admin's tag must stay", tag)
	}
	if tag, n := h.tag(untouched.ID), h.moves(); tag != "v16.0.0" || n != 1 {
		t.Errorf("untouched profile at %s, %d move rows; want only its move, recorded once", tag, n)
	}
}

// Why (#898): a TasmoFleet without the firmware cache has no release index; following profiles must then be left alone,
// and neither a check nor the end of a build may fail on the missing index.
func TestFollowWithoutAnIndexDoesNothing(t *testing.T) {
	h := newHarness(t, false)
	p := h.following("plugs", "v15.0.1", true)
	h.svc.FollowReleases(ctx)
	b, err := h.svc.StartBuild(ctx, "adam", h.following("other", "v15.0.1", false).ID)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(b.ID)
	if bs := h.builds(p.ID); len(bs) != 0 {
		t.Fatalf("builds %+v; want none without an index", bs)
	}
	h.withIndex() // nothing runs now: the index is all the check was missing
	h.svc.FollowReleases(ctx)
	if bs := h.builds(p.ID); len(bs) != 1 || bs[0].TasmotaTag != "v16.0.0" {
		t.Fatalf("builds %+v; want the build at v16.0.0 once an index exists", bs)
	}
}

// Why (#898): a builder that refuses the build at the new release at once (for example it is busy with a build of
// another TasmoFleet) ends that build as failed: it is the one attempt, and the audit row of the rebuild must say it
// failed rather than claim a build that never ran.
func TestFollowRecordsARefusedRebuildAsFailed(t *testing.T) {
	h, _ := edgeHarness(t, map[string]http.HandlerFunc{"POST /v1/builds": jsonAnswer(409, builderapi.ErrorBody{Error: "a build is running"})})
	h.withIndex()
	p := h.following("plugs", "v15.0.1", true)
	h.svc.FollowReleases(ctx)
	bs := h.builds(p.ID)
	if len(bs) != 1 || bs[0].State != model.BuildFailed || bs[0].TasmotaTag != "v16.0.0" {
		t.Fatalf("builds %+v; want one failed build at v16.0.0", bs)
	}
	h.aud.mu.Lock()
	defer h.aud.mu.Unlock()
	for _, e := range h.aud.events {
		if e.Action == "firmware.builder.build.rebuild" && e.Result != "failed" {
			t.Errorf("rebuild recorded as %q; the builder refused it", e.Result)
		}
	}
}
