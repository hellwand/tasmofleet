package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/transport"
)

type fakeOTA struct {
	retryCalls []retryCall
	retryRes   ota.RetryResult
	retryErr   error

	previewReqs []ota.Request
	submitReqs  []ota.Request
	submitErr   error
	afterSubmit func() // test hook: runs when Submit has started the transaction, before the handler's post-commit work
	items       map[model.DeviceID]ota.PreviewItem
	cancelled   []model.JobID

	cancelledBatches []model.BatchID

	// leave is called once the first job of a cancel is done: the person closes the tab part-way (#1516).
	// batchJobs is how many jobs the batch has; batchDone counts the ones CancelBatch reached, and each is
	// checked against the context first, like the engine's per-job store work. cancelErr is what the
	// context said at the end of Cancel, where the engine writes its audit row.
	leave     func()
	batchJobs int
	batchDone int
	cancelErr error
}

func (f *fakeOTA) Preview(_ context.Context, reqs []ota.Request) ([]ota.PreviewItem, error) {
	f.previewReqs = reqs
	var out []ota.PreviewItem
	for _, r := range reqs {
		it, ok := f.items[r.DeviceID]
		if !ok {
			it = ota.PreviewItem{DeviceID: r.DeviceID, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz"}
		}
		out = append(out, it)
	}
	return out, nil
}
func (f *fakeOTA) Submit(_ context.Context, _ string, reqs []ota.Request) (model.BatchID, error) {
	f.submitReqs = reqs
	if f.afterSubmit != nil {
		f.afterSubmit()
	}
	return 7, f.submitErr
}
func (f *fakeOTA) Cancel(ctx context.Context, _ string, id model.JobID) error {
	f.cancelled = append(f.cancelled, id)
	if f.leave != nil {
		f.leave()
		f.cancelErr = ctx.Err()
	}
	return nil
}
func (f *fakeOTA) CancelBatch(ctx context.Context, _ string, id model.BatchID) error {
	f.cancelledBatches = append(f.cancelledBatches, id)
	for i := 0; i < f.batchJobs; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		f.batchDone++
		if i == 0 && f.leave != nil {
			f.leave()
		}
	}
	return nil
}

type fakeJobs struct {
	jobs []model.Job
	// listErr and getErr, when set, make ListJobs / GetJob fail for the calls they answer with an error
	// (a busy or broken database).
	listErr func(store.JobFilter) error
	getErr  error
	// filters records every filter ListJobs was asked with.
	filters []store.JobFilter
	// events are the persisted events per job; a job without an entry has one "upgrade_issued" event.
	events map[model.JobID][]model.JobEvent
}

func (f *fakeJobs) ListJobs(_ context.Context, fl store.JobFilter) ([]model.Job, error) {
	f.filters = append(f.filters, fl)
	if f.listErr != nil {
		if err := f.listErr(fl); err != nil {
			return nil, err
		}
	}
	var out []model.Job
	for _, j := range f.jobs {
		if fl.BatchID != 0 && j.BatchID != fl.BatchID {
			continue
		}
		if fl.DeviceID != 0 && j.DeviceID != fl.DeviceID {
			continue
		}
		if fl.CreatedBy != "" && j.CreatedBy != fl.CreatedBy {
			continue
		}
		if fl.Scheduled && j.StartAt.IsZero() {
			continue
		}
		if len(fl.States) > 0 && !slices.Contains(fl.States, j.State) {
			continue
		}
		out = append(out, j)
	}
	if fl.Limit > 0 && len(out) > fl.Limit {
		out = out[:fl.Limit]
	}
	return out, nil
}
func (f *fakeJobs) JobEvents(_ context.Context, id model.JobID) ([]model.JobEvent, error) {
	if evs, ok := f.events[id]; ok {
		return evs, nil
	}
	return []model.JobEvent{{Event: "upgrade_issued", Detail: "ok"}}, nil
}
func (f *fakeJobs) GetJob(_ context.Context, id model.JobID) (model.Job, error) {
	if f.getErr != nil {
		return model.Job{}, f.getErr
	}
	for _, j := range f.jobs {
		if j.ID == id {
			return j, nil
		}
	}
	return model.Job{}, store.ErrNotFound
}

// fakeBatches knows two batches: 8 retries 7, and 7 was retried in 8 and 9.
type fakeBatches struct{}

func (fakeBatches) GetBatch(_ context.Context, id model.BatchID) (model.Batch, error) {
	if id == 8 {
		return model.Batch{ID: 8, RetryOf: 7}, nil
	}
	return model.Batch{ID: id}, nil
}
func (fakeBatches) CreateRetryBatch(context.Context, string, model.BatchID, []model.Job) (model.BatchID, []model.JobID, error) {
	return 0, nil, errors.New("not used")
}
func (fakeBatches) BatchRetries(_ context.Context, id model.BatchID) ([]model.Batch, error) {
	if id == 7 {
		return []model.Batch{{ID: 8, RetryOf: 7}, {ID: 9, RetryOf: 7}}, nil
	}
	return nil, nil
}

type fakeFW struct{ refreshed bool }

func (f *fakeFW) Releases(context.Context) ([]firmware.Release, error) {
	return []firmware.Release{{Version: "16.1.0", Files: []string{"tasmota.bin.gz"}}, {Version: "16.0.0"}}, nil
}
func (f *fakeFW) Ensure(_ context.Context, rel, file string) (model.Artifact, error) {
	return model.Artifact{Release: rel, Filename: file}, nil
}
func (f *fakeFW) URLFor(model.Artifact) string { return "" }
func (f *fakeFW) Prune(context.Context, int) (firmware.DeleteResult, error) {
	return firmware.DeleteResult{}, nil
}
func (f *fakeFW) Refresh(context.Context) error { f.refreshed = true; return nil }

func setupOTA(t *testing.T) (*env, *fakeOTA, *fakeJobs, *fakeFW) { return setupOTAAt(t, nil) }

// setupOTAAt is setupOTA with the handler's clock set (nil: the wall clock).
func setupOTAAt(t *testing.T, clk clock.Clock) (*env, *fakeOTA, *fakeJobs, *fakeFW) {
	t.Helper()
	e := setup(t)
	// devices: 1 kitchen (esp8266 tasmota), 2 attic (esp32), 3 stuck on minimal
	e.inv.devs[3] = model.Device{ID: 3, Name: "stuck", Address: "10.0.0.3", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "16.0.0", Variant: "minimal"}}
	o := &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	j := &fakeJobs{jobs: []model.Job{{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobAwaitReboot, TargetRelease: "16.1.0", CreatedAt: time.Now()}}}
	fw := &fakeFW{}
	h, err := Handler(Deps{Guard: fakeGuard{}, Inventory: e.inv, Health: e.health, Backups: e.bk, Prober: e.pr, Audit: e.aud, Recorder: e.aud,
		Hub: e.hub, OTA: o, Jobs: j, Firmware: fw, Batches: fakeBatches{}, BuildMemory: e.inv, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Close()
	e.srv = httptest.NewServer(http.NewServeMux())
	mux := http.NewServeMux()
	mux.Handle("/tf/", httpx.Proxy{BasePath: "/tf"}.Middleware(h))
	e.srv.Config.Handler = mux
	t.Cleanup(e.srv.Close)
	return e, o, j, fw
}

// Why: the engine's Submit is all-or-nothing, so the preview page must only
// carry devices that would really be updated into the submit form; one
// refused device would otherwise block the whole batch.
func TestPreviewSubmitsOnlyActionableDevices(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[2] = ota.PreviewItem{DeviceID: 2, Decision: "refuse", Reason: "unknown hardware"}
	form := url.Values{"id": {"1", "2"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode != 200 || !strings.Contains(body, "unknown hardware") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(start, `name="id" value="1"`) || strings.Contains(start, `name="id" value="2"`) {
		t.Fatalf("submit form must carry device 1 only: %s", start)
	}
}

// Why: the admin typed the variant on purpose; a second confirmation checkbox
// only added a click (over-restriction audit #21), the preview still shows it.
func TestVariantOverrideNeedsNoConfirmation(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "variant": {"sensors"}}
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "confirm") {
		t.Fatalf("got %d: %s", resp.StatusCode, body)
	}
	if len(o.previewReqs) != 1 || !o.previewReqs[0].AllowVariantChange || o.previewReqs[0].Variant != "sensors" {
		t.Fatalf("request: %+v", o.previewReqs)
	}
}

// Why: a device stuck on minimal has no variant of its own, so the UI must
// prefill the default build (and allow that change) instead of failing in the guard.
func TestMinimalDeviceGetsDefaultVariant(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	_, body := e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"3", "1"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	byID := map[model.DeviceID]ota.Request{}
	for _, r := range o.previewReqs {
		byID[r.DeviceID] = r
	}
	if r := byID[3]; r.Variant != "tasmota" || !r.AllowVariantChange {
		t.Fatalf("minimal device: %+v", r)
	}
	if r := byID[1]; r.Variant != "" || r.AllowVariantChange {
		t.Fatalf("normal device must keep its variant: %+v", r)
	}
	if !strings.Contains(body, "installs the default tasmota build") {
		t.Fatal("preview must say that the build changes")
	}
}

func TestSubmitRedirectsToBatchAndShowsRefusals(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"reinstall"}, "skip_backup": {"1"}}
	resp, _ := e.do(t, "POST", "/updates", "operator", form)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tf/transactions/7" {
		t.Fatalf("%d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if len(o.submitReqs) != 1 || !o.submitReqs[0].SkipBackup || o.submitReqs[0].Policy != model.PolicyReinstall {
		t.Fatalf("%+v", o.submitReqs)
	}
	o.submitErr = &ota.RefusedError{Refused: []ota.Refusal{{DeviceID: 1, Reason: "already has active job 4"}}}
	resp, body := e.do(t, "POST", "/updates", "operator", form)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "already has active job 4") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	o.submitErr = errors.New("boom")
	if resp, _ = e.do(t, "POST", "/updates", "operator", form); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("%d", resp.StatusCode)
	}
}

func TestBatchPageAndCancel(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	resp, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Rebooting") || !strings.Contains(body, "Flashing ok") || !strings.Contains(body, "sse:job") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp, _ = e.do(t, "GET", "/transactions/99", "operator", nil); resp.StatusCode != 404 {
		t.Fatalf("unknown batch: %d", resp.StatusCode)
	}
	e.do(t, "POST", "/transactions/7/cancel", "operator", url.Values{})
	e.do(t, "POST", "/jobs/1/cancel", "operator", url.Values{})
	// Batch cancel goes through Engine.CancelBatch (one call cancels every
	// active job of the batch); job cancel through Engine.Cancel.
	if len(o.cancelledBatches) != 1 || o.cancelledBatches[0] != 7 || len(o.cancelled) != 1 || o.cancelled[0] != 1 {
		t.Fatalf("batches %v jobs %v", o.cancelledBatches, o.cancelled)
	}
}

// Why (#1516): Cancel is a promise to stop every job of the batch, and the engine writes the audit row of a cancel
// with the context it is given. A request that ended (the tab closed after the click) must neither leave the later
// jobs of the batch running nor lose the transaction.cancel row; both are the engine's work, not the browser's.
func TestCancelFinishesWhenTheBrowserLeaves(t *testing.T) {
	t.Run("batch", func(t *testing.T) {
		e, o, _, _ := setupOTA(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o.batchJobs, o.leave = 3, cancel
		e.postWithContext(t, ctx, "/transactions/7/cancel", url.Values{"csrf": {"tok"}})
		if o.batchDone != 3 {
			t.Errorf("CancelBatch reached %d of 3 jobs after the browser left", o.batchDone)
		}
	})
	t.Run("job", func(t *testing.T) {
		e, o, _, _ := setupOTA(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o.leave = cancel
		e.postWithContext(t, ctx, "/jobs/1/cancel", url.Values{"csrf": {"tok"}})
		if len(o.cancelled) != 1 || o.cancelErr != nil {
			t.Errorf("cancelled %v, context error %v: the engine's audit row needs a live context", o.cancelled, o.cancelErr)
		}
	})
}

func TestFirmwarePageAndAdminActions(t *testing.T) {
	e, _, _, fw := setupOTA(t)
	if resp, body := e.do(t, "GET", "/firmware", "operator", nil); resp.StatusCode != 200 || !strings.Contains(body, "16.1.0") {
		t.Fatalf("%d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/firmware/refresh", "operator", url.Values{}); resp.StatusCode != 403 {
		t.Fatalf("operators must not refresh: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/firmware/refresh", "admin", url.Values{}); resp.StatusCode != 200 || !fw.refreshed {
		t.Fatalf("admin refresh: %d", resp.StatusCode)
	}
	resp, body := e.do(t, "POST", "/firmware/fetch", "admin", url.Values{"release": {"16.1.0"}, "filename": {"tasmota.bin.gz"}})
	if resp.StatusCode != 200 || !strings.Contains(body, "tasmota.bin.gz 16.1.0 cached") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestUpdateRoutesAbsentWithoutEngine(t *testing.T) {
	e := setup(t)
	if resp, _ := e.do(t, "GET", "/updates/new", "operator", nil); resp.StatusCode != 404 {
		t.Fatalf("without FIRMWARE_BASE_URL the update pages must not exist: %d", resp.StatusCode)
	}
}

// The transactions page must be reachable at exactly /transactions: a trailing-slash redirect would
// drop the base path behind a prefix or HA ingress.
func TestTransactionsPageUnderBasePathWithoutRedirect(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	resp, body := e.do(t, "GET", "/transactions", "operator", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `href="/tf/transactions"`) {
		t.Fatalf("%d", resp.StatusCode)
	}
}

// Why (#551): TasmoFleet no longer switches relays back on after an update, so the update dialog
// must not offer a "Power after update" choice and the preview must not announce a restore. A form
// field of that name left over from a page loaded before the upgrade must not break the request.
func TestUpdateDialogHasNoPowerChoice(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanStaged, Filename: "tasmota.bin.gz"}
	_, picker := e.do(t, "GET", "/updates/new?id=1", "operator", nil)
	if !strings.Contains(picker, "Which devices") || strings.Contains(strings.ToLower(picker), "power after update") || strings.Contains(picker, "power_after") {
		t.Fatalf("the picker offers a power choice or lost its options: %s", picker)
	}
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "power_after": {"leave"}}
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode != 200 {
		t.Fatalf("an old power_after field broke the preview: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(strings.ToLower(body), "relay") || strings.Contains(body, "power_after") {
		t.Fatalf("the preview talks about relays or carries the old field: %s", body)
	}
}

type retryCall struct {
	actor   string
	batch   model.BatchID
	devices []model.DeviceID
}

func (f *fakeOTA) SubmitRetry(_ context.Context, actor string, batch model.BatchID, devices []model.DeviceID) (ota.RetryResult, error) {
	f.retryCalls = append(f.retryCalls, retryCall{actor, batch, devices})
	return f.retryRes, f.retryErr
}

// Why: a finished transaction with failed devices offers "Retry failed" and a
// per-device retry; both lead to a confirmation page first (a GET creates
// nothing), the POST asks the engine for a NEW transaction linked to the old
// one, and the links show the relation in both directions.
func TestTransactionRetryFlow(t *testing.T) {
	e, o, j, _ := setupOTA(t)
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: time.Now()},
		{ID: 2, BatchID: 7, DeviceID: 2, State: model.JobFailed, TargetRelease: "16.1.0", LastError: "select: fwselect: unknown hardware, refusing to guess", CreatedAt: time.Now()},
		{ID: 3, BatchID: 8, DeviceID: 2, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: time.Now()},
	}
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	for _, want := range []string{"Retry failed", `/transactions/7/retry?id=2`, "Retried in", `href="/tf/transactions/8"`, `href="/tf/transactions/9"`, "1 succeeded · 1 failed"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page lacks %q", want)
		}
	}
	_, body = e.do(t, "GET", "/transactions/8", "operator", nil)
	if !strings.Contains(body, "Retry of") || !strings.Contains(body, `href="/tf/transactions/7"`) || strings.Contains(body, "Retry failed") {
		t.Errorf("a finished clean retry links back and offers no retry: %s", body)
	}
	resp, body := e.do(t, "GET", "/transactions/7/retry", "operator", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Start retry of 1 device") || len(o.retryCalls) != 0 {
		t.Fatalf("the confirmation page must not retry: %d %v", resp.StatusCode, o.retryCalls)
	}
	o.retryRes = ota.RetryResult{Batch: 10, Devices: []model.DeviceID{2}}
	resp, _ = e.do(t, "POST", "/transactions/7/retry", "operator", url.Values{"csrf": {"tok"}, "id": {"2"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tf/transactions/10" || len(o.retryCalls) != 1 || o.retryCalls[0].batch != 7 || len(o.retryCalls[0].devices) != 1 {
		t.Fatalf("%d %q %+v", resp.StatusCode, resp.Header.Get("Location"), o.retryCalls)
	}
	o.retryErr = ota.ErrBatchRunning
	if resp, _ = e.do(t, "POST", "/transactions/7/retry", "operator", url.Values{"csrf": {"tok"}}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("running batch: %d", resp.StatusCode)
	}
	o.retryErr = &ota.RefusedError{Refused: []ota.Refusal{{DeviceID: 2, Reason: "already has active job 4"}}}
	if _, body = e.do(t, "POST", "/transactions/7/retry", "operator", url.Values{"csrf": {"tok"}}); !strings.Contains(strings.ToLower(body), "already has active job 4") {
		t.Fatalf("refusal reason: %s", body)
	}
}

// Why: starting an update changes devices; the audit trail must say who started
// which transaction with how many devices (the audit page's "Start update" row).
func TestUpdateSubmitIsAudited(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	e.do(t, "POST", "/updates", "operator", url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	for _, ev := range e.aud.events {
		if ev.Action == "transaction.start" && strings.HasPrefix(ev.Target, "transaction:") && strings.Contains(ev.Detail, `"devices":1`) {
			return
		}
	}
	t.Fatalf("no transaction.start in %+v", e.aud.events)
}

// Why : the dashboard's transactions listed one row per device, so #4 showed five times
// while it ran. A transaction is one row: number, target, how its devices stand, who started it. The
// target is the release alone: the build variant differs per device and made the same release read
// "16.1.0" in one row and "16.1.0 tasmota" in the next. Both are finished, so both are rows (#1199): the
// result words, not the card's counts.
func TestDashboardListsOneRowPerTransaction(t *testing.T) {
	job := func(id model.JobID, batch model.BatchID, st model.JobState, variant string) model.Job {
		return model.Job{ID: id, BatchID: batch, DeviceID: 1, State: st, TargetRelease: "16.1.0", TargetVariant: variant, CreatedBy: "adam"}
	}
	e := setupWith(t, func(d *Deps) {
		d.Jobs = &fakeJobs{jobs: []model.Job{ // newest first
			job(9, 5, model.JobSucceeded, "tasmota"), job(8, 5, model.JobFailed, ""), job(7, 5, model.JobSucceeded, "tasmota"),
			job(3, 4, model.JobSucceeded, ""),
		}}
	})
	_, body := e.do(t, "GET", "/", "operator", nil)
	if n := strings.Count(body, `href="/tf/transactions/5"`); n != 1 {
		t.Errorf("transaction 5 appears %d times, want one row", n)
	}
	if n := strings.Count(body, `href="/tf/transactions/4"`); n != 1 {
		t.Errorf("transaction 4 appears %d times, want one row", n)
	}
	for _, want := range []string{">2 succeeded · 1 failed<", "Update to Tasmota 16.1.0", ">Succeeded<"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "16.1.0 tasmota") {
		t.Error("the variant leaked into the target")
	}
}

// Why: the dashboard shows only the latest few transactions, not every one that ever ran.
func TestGroupTransactionsKeepsOrderAndCounts(t *testing.T) {
	now := time.Now()
	jobs := []model.Job{
		{ID: 5, BatchID: 2, State: model.JobQueued, CreatedAt: now},
		{ID: 4, BatchID: 2, State: model.JobSucceeded, CreatedAt: now},
		{ID: 3, BatchID: 1, State: model.JobCancelled, CreatedAt: now},
	}
	got := groupTransactions(jobs)
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 1 {
		t.Fatalf("order: %+v", got)
	}
	if got[0].Summary() != "1 of 2 succeeded, 1 waiting" || got[0].Outcome != "Running" {
		t.Errorf("batch 2: %q %q", got[0].Summary(), got[0].Outcome)
	}
	if got[1].Summary() != "0 of 1 succeeded, 1 cancelled" || got[1].Outcome != "Cancelled" {
		t.Errorf("batch 1: %q %q", got[1].Summary(), got[1].Outcome)
	}
}

// Why: the delivery is a per-transaction choice. It must reach the engine,
// survive the preview round trip (the hidden field), default to the download,
// and a made-up value must be refused instead of silently falling back.
func TestDeliveryChoiceReachesTheEngineAndSurvivesPreview(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32.bin", Delivery: model.DeliveryPush}
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Delivery != model.DeliveryPull || !strings.Contains(body, `name="delivery" value=""`) {
		t.Fatalf("default delivery must be the download: %+v", o.previewReqs[0])
	}
	form.Set("delivery", "push")
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Delivery != model.DeliveryPush || !strings.Contains(body, `name="delivery" value="push"`) || !strings.Contains(body, "uploads each file to its device") {
		t.Fatalf("push lost: %+v\n%s", o.previewReqs[0], body)
	}
	form.Set("delivery", "ftp")
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode == 200 || !strings.Contains(body, "unknown delivery") {
		t.Fatalf("an unknown delivery was accepted: %d %s", resp.StatusCode, body)
	}
}

// Why: the form offers the choice; the page must carry the select with the
// download as the default so an untouched form behaves as before.
func TestUpdateFormOffersTheDeliveryChoice(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/updates/new", "operator", nil)
	if !strings.Contains(body, `name="delivery"`) || !strings.Contains(body, `<option value="" selected>Download from TasmoFleet`) ||
		!strings.Contains(body, `<option value="push">Push when possible`) {
		t.Fatalf("no delivery select: %s", body)
	}
}

// Why: "push where possible" decides per device. The preview must say which
// devices get the upload and why the others download, before anything starts.
func TestPreviewShowsTheDeliveryPerDevice(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz",
		Delivery: model.DeliveryPull, DeliveryNote: "push upload is not available for ESP8266 yet"}
	o.items[2] = ota.PreviewItem{DeviceID: 2, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32.bin", Delivery: model.DeliveryPush}
	form := url.Values{"id": {"1", "2"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "delivery": {"push"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	for _, want := range []string{"Push upload.", "Downloads instead: push upload is not available for ESP8266 yet.", "uploads the file to 1 device; the others fetch"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q:\n%s", want, body)
		}
	}
	// The download delivery needs no per-device line.
	form.Set("delivery", "")
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if strings.Contains(body, "Push upload.") || strings.Contains(body, "Downloads instead") {
		t.Fatalf("download preview shows delivery notes:\n%s", body)
	}
}

// Why: the transaction page shows which devices were updated by upload, so a
// mixed "push where possible" batch can be read afterwards.
func TestTransactionMarksUploadedDevices(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	j.jobs[0].Delivery = model.DeliveryPush
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	if !strings.Contains(body, "· upload") {
		t.Fatalf("push job not marked:\n%s", body)
	}
	j.jobs[0].Delivery = model.DeliveryPull
	if _, body = e.do(t, "GET", "/transactions/7", "operator", nil); strings.Contains(body, "· upload") {
		t.Fatal("a download job is marked as upload")
	}
}

// Why: an ESP32-S2 has two builds nothing can tell apart (#88). The preview must offer them with
// a line of explanation per device, never pick one, and a chosen build must reach the engine and
// the start form (the job is created from that form), but only for devices that go ahead.
func TestPreviewOffersTheS2BuildsAndCarriesTheChoice(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"1", "4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for _, want := range []string{"Choose the build", `name="build_4" value="s2"`, `name="build_4" value="s2cdc"`, "native USB", `id="recheck"`, "Recheck"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `name="build_4" value="s2" checked`) || strings.Contains(body, `name="build_4" value="s2cdc" checked`) {
		t.Fatal("no build may be preselected: nothing is guessed")
	}
	if o.previewReqs[1].Build != "" {
		t.Fatalf("a build was sent without a choice: %+v", o.previewReqs)
	}
	// The S2 waits for a choice: it is neither "Refused" nor "Skipped", and the box says what to do.
	if strings.Contains(body, "<dt>Refused</dt>") || strings.Contains(body, "<dt>Skipped</dt>") {
		t.Fatalf("a device waiting for its build counts as refused or skipped: %s", body)
	}
	if !strings.Contains(body, "<dt>Needs a choice</dt>") {
		t.Fatalf("the summary does not count the device that needs a choice: %s", body)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if strings.Contains(start, `name="id" value="4"`) || strings.Contains(start, "build_4") {
		t.Fatalf("a refused device must not be in the start form: %s", start)
	}

	// Recheck with the choice: the engine accepts, the row goes ahead and the start form carries the build.
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32s2cdc.bin"}
	form.Set("build_4", "s2cdc")
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[1].Build != "s2cdc" || o.previewReqs[0].Build != "" {
		t.Fatalf("requests: %+v", o.previewReqs)
	}
	start, _, _ = strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(start, `name="build_4" value="s2cdc"`) || !strings.Contains(body, "tasmota32s2cdc.bin") || strings.Contains(body, "Choose the build") {
		t.Fatalf("recheck: %s", body)
	}
	// Submit hands the build to the engine.
	form.Set("skip_backup", "1")
	e.do(t, "POST", "/updates", "operator", form)
	if len(o.submitReqs) != 2 || o.submitReqs[1].Build != "s2cdc" {
		t.Fatalf("submit: %+v", o.submitReqs)
	}
}

// Why: the two ESP32-S2 builds look alike everywhere else, so the transaction must say which one
// the job installs (#88).
func TestTransactionRowShowsTheChosenBuild(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	if strings.Contains(body, "· build") {
		t.Fatalf("a job without a build shows one: %s", body)
	}
	j.jobs[0].TargetBuild = "s2cdc"
	_, body = e.do(t, "GET", "/transactions/7", "operator", nil)
	if !strings.Contains(body, "build s2cdc") {
		t.Fatalf("the chosen build is not shown: %s", body)
	}
}

// Why: only-S2 batch: nothing can start until the build is chosen, so the box must say that, not
// "No device can be updated" (a dead end); and a refused S2 whose build was chosen but whose custom
// firmware is not replaced keeps the radios (the choice stays checked) and explains the variant.
func TestPreviewOnlyS2NeedsAChoiceNotADeadEnd(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown", Image: "tasmota32"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: variant change", BuildChoice: true, VariantChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if !strings.Contains(body, "Choose a build above, then recheck.") || strings.Contains(body, "No device can be updated") {
		t.Fatalf("hint: %s", body)
	}
	form.Set("build_4", "s2")
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if !strings.Contains(body, `value="s2" form="recheck" checked`) || !strings.Contains(body, "custom or unrecognised firmware") {
		t.Fatalf("refused with a build: %s", body)
	}
}

// Why (#889): a vendor build on an ESP8266 (tasmota-NOUS_A1T_DE) is refused until the person names a
// variant (safety rule 1), and the person who hit it (#872) did not know what to do. Every refused
// unknown variant must name the build override, as the ESP32-S2 row does, but an ESP8266 has no build
// to choose: no radios, no "choose the build". A refusal that is not a variant choice keeps its reason.
func TestPreviewNamesTheVariantChoiceForAnEsp8266(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "nous-plug", Address: "10.0.0.4", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Hardware: "ESP8285", Version: "15.0.0", Variant: "unknown", Image: "NOUS_A1T_DE"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: device runs \"unknown\": fwselect: choose a variant", VariantChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	for _, want := range []string{"custom or unrecognised firmware", "go Back, open Advanced and enter", "build override", "tasmota"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "then choose the build") || strings.Contains(body, "Choose the build") {
		t.Fatalf("an ESP8266 has no build to choose: %s", body)
	}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: device runs a firmware nobody expected"}
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if strings.Contains(body, "build override") || !strings.Contains(body, "Device runs a firmware nobody expected") {
		t.Fatalf("a refusal that is no variant choice must show its own reason: %s", body)
	}
}

// Why (D10): a device whose language build cannot be read must wait for the person, never get a guessed
// one; the choice reaches the engine and the start form, and the row says the update goes over MQTT.
func TestPreviewAsksForTheLanguageAndShowsTheMQTTPath(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "mq-plug", Address: "10.0.0.4", Identity: model.Identity{Family: model.ChipESP8266, Hardware: "ESP8285", Version: "15.0.0", Variant: "tasmota"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: language build never read from the device, choose a language", LanguageChoice: true}
	form := url.Values{"id": {"1", "4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	for _, want := range []string{"Language build of this device", `name="language_4"`, `<option value="DE"`, "Needs a choice", "Recheck"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "<dt>Refused</dt>") || strings.Contains(body, " selected") {
		t.Fatalf("waiting for a language counts as refused, or a language is preselected: %s", body)
	}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota-DE.bin.gz",
		Path: transport.DownloadMQTT, PathText: "commands over MQTT, the image over HTTP from TasmoFleet's firmware server; the device is reached over MQTT", LanguageDeclared: true, Language: "DE"}
	form.Set("language_4", "DE")
	_, body = e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[1].Language != "DE" || o.previewReqs[0].Language != "" {
		t.Fatalf("requests: %+v", o.previewReqs)
	}
	if !strings.Contains(body, "Commands over MQTT, the image over HTTP from TasmoFleet&#39;s firmware server; the device is reached over MQTT") {
		t.Fatalf("the row does not show the path: %s", body)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(start, `name="language_4" value="DE"`) {
		t.Fatalf("the choice is not carried to Start: %s", start)
	}
}

// Why (#509): the person is asked for the language build when the page cannot tell it (an MQTT-only
// device, or "pt", which tasmota-BR and tasmota-PT both write). What the list offers must be what
// upstream builds: Lithuanian was missing although tasmota-LT exists, and the two Portuguese builds
// must be told apart in the list. The choice is the one list the detection uses (fwselect.Languages).
func TestLanguageChoiceOffersEveryUpstreamBuild(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "pt-plug", Address: "10.0.0.4", Identity: model.Identity{Family: model.ChipESP8266, Hardware: "ESP8285", Version: "15.0.0", Variant: "tasmota"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: language build never read from the device, choose a language", LanguageChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	sel := body[strings.Index(body, `name="language_4"`):]
	sel, _, _ = strings.Cut(sel, "</select>")
	want := []string{`<option value="EN"`}
	for _, l := range fwselect.Languages() {
		want = append(want, `<option value="`+l.Suffix+`"`)
	}
	pos := 0
	for _, w := range want {
		i := strings.Index(sel[pos:], w)
		if i < 0 {
			t.Fatalf("the language choice lacks %s (or has it out of order): %s", w, sel)
		}
		pos += i + len(w)
	}
	if n := strings.Count(sel, "<option"); n != len(want)+1 { // and the "Choose the language" placeholder
		t.Fatalf("%d options, want %d: %s", n, len(want)+1, sel)
	}
	for _, name := range []string{"Lithuanian", "Portuguese (Brazil)", "Portuguese (Portugal)"} {
		if !strings.Contains(sel, name) {
			t.Fatalf("the language choice lacks %q: %s", name, sel)
		}
	}
	form.Set("language_4", "LT")
	if resp, _ := e.do(t, "POST", "/updates/preview", "operator", form); resp.StatusCode != 200 || o.previewReqs[len(o.previewReqs)-1].Language != "LT" {
		t.Fatalf("Lithuanian is offered but not accepted: %d %+v", resp.StatusCode, o.previewReqs)
	}
}

// Why (L4): the language is a form value; only the languages the page offers reach the engine.
func TestPreviewRefusesALanguageThePageDoesNotOffer(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "language_1": {"XX"}}
	resp, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode != 422 || !strings.Contains(body, "unknown language") || len(o.previewReqs) != 0 {
		t.Fatalf("%d, reached the engine: %v", resp.StatusCode, o.previewReqs)
	}
	form.Set("language_1", "de")
	if resp, _ = e.do(t, "POST", "/updates/preview", "operator", form); resp.StatusCode != 200 || o.previewReqs[0].Language != "de" {
		t.Fatalf("%d %+v", resp.StatusCode, o.previewReqs)
	}
}

// Why (#186): the S2 build is asked again on every update although the person said it once. The
// preview preselects the build remembered from the last update and says so, once, inline with Change
// and Forget. It shows NO radios: radios belong to the recheck form while Start takes the build from
// its own hidden field, so a live radio could show s2 while Start flashes s2cdc. What the screen says
// is what Start takes. The memory is written only when an update is STARTED.
func TestRememberedBuildIsShownOnceAndStartTakesExactlyThat(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4", BuildMemory: "s2cdc",
		Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32s2cdc.bin"}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "skip_backup": {"1"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Build != "s2cdc" {
		t.Fatalf("the remembered build did not reach the engine as an explicit build: %+v", o.previewReqs)
	}
	if strings.Count(body, "remembered from your last update") != 1 || !strings.Contains(body, "Build s2cdc · remembered") {
		t.Fatalf("the memory must be said once, with the build: %s", body)
	}
	for _, want := range []string{`name="change_build"`, `name="forget_build"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `type="radio" name="build_4"`) || strings.Contains(body, "Choose the build") || strings.Contains(body, "chosen by you") {
		t.Fatalf("a remembered row must not offer radios or claim the person chose: %s", body)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(start, `name="build_4" value="s2cdc"`) {
		t.Fatalf("Start must carry the build the screen shows: %s", start)
	}
	if got := e.inv.devs[4].BuildMemory; got != "s2cdc" {
		t.Fatalf("a preview changed the memory to %q", got)
	}
	// Starting with a different explicit build replaces the memory.
	form.Set("build_4", "s2")
	e.do(t, "POST", "/updates", "operator", form)
	if got := e.inv.devs[4].BuildMemory; got != "s2" {
		t.Fatalf("Start update did not store the chosen build: %q", got)
	}
}

// Why (#186): "Change" asks again for this device without losing the memory: the row falls back to the
// normal choice radios (nothing preselected, nothing in the start form) until a build is chosen and rechecked.
func TestChangeBuildAsksAgainAndKeepsTheMemory(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4", BuildMemory: "s2",
		Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "change_build": {"4"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Build != "" || e.inv.devs[4].BuildMemory != "s2" {
		t.Fatalf("request %+v, memory %q", o.previewReqs, e.inv.devs[4].BuildMemory)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(body, "Choose the build") || preselected(body) || strings.Contains(start, "build_4") || strings.Contains(body, "remembered from your last update") {
		t.Fatalf("Change must fall back to the plain choice: %s", body)
	}
}

// Why (#186): "Forget" must really clear the memory, audit it, and put the device back to "nothing is
// guessed"; it may only act on a device that is part of this update.
func TestForgetClearsTheRememberedBuild(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4", BuildMemory: "s2",
		Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "build_4": {"s2"}, "forget_build": {"4"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if e.inv.devs[4].BuildMemory != "" || o.previewReqs[0].Build != "" {
		t.Fatalf("memory %q, request %+v", e.inv.devs[4].BuildMemory, o.previewReqs)
	}
	if strings.Contains(body, "remembered from your last update") || preselected(body) {
		t.Fatalf("a forgotten build is still shown or preselected: %s", body)
	}
	if !slices.ContainsFunc(e.aud.events, func(ev model.AuditEvent) bool {
		return ev.Action == "device.build_forgotten" && ev.Target == "device:4"
	}) {
		t.Fatalf("Forget was not audited as device.build_forgotten: %+v", e.aud.events)
	}
	// A device that is not part of this update is none of its business.
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", BuildMemory: "s2", Identity: e.inv.devs[4].Identity}
	form = url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "forget_build": {"4"}}
	resp, _ := e.do(t, "POST", "/updates/preview", "operator", form)
	if resp.StatusCode < 400 || e.inv.devs[4].BuildMemory != "s2" {
		t.Fatalf("status %d, memory %q", resp.StatusCode, e.inv.devs[4].BuildMemory)
	}
}

// Why (#186): a memory must never fill a build the chip does not have; the stored value is a hint.
func TestRememberedBuildIsIgnoredForAnotherChip(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	d := e.inv.devs[1]
	d.BuildMemory = "s2" // stale: the entry's hardware was swapped for an ESP8266
	e.inv.devs[1] = d
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Build != "" {
		t.Fatalf("a memory was applied to a chip without builds: %+v", o.previewReqs)
	}
}

// Why (#186): without a memory the refusal stays: nothing is preselected and no build reaches the
// engine, and starting an update without a build stores nothing.
func TestPreviewKeepsAskingWithoutAMemory(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-board", Address: "10.0.0.4",
		Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	if o.previewReqs[0].Build != "" || !strings.Contains(body, "Choose the build") || preselected(body) || strings.Contains(body, "remembered") {
		t.Fatalf("without a memory the choice must be asked: %+v %s", o.previewReqs, body)
	}
	e.do(t, "POST", "/updates", "operator", form)
	if got := e.inv.devs[4].BuildMemory; got != "" {
		t.Fatalf("an update without a chosen build stored %q", got)
	}
}

// Why (#186): only the ESP32-S2 builds are remembered; a p4 build is decided by the chip revision and
// there is nothing to remember (and the store would refuse it with a warning on every start).
func TestOnlyS2BuildsAreRemembered(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "skip_backup": {"1"}, "build_1": {"p4"}}
	e.do(t, "POST", "/updates", "operator", form)
	if len(o.submitReqs) != 1 || o.submitReqs[0].Build != "p4" {
		t.Fatalf("the update did not start with the p4 build, so nothing is proven: %+v", o.submitReqs)
	}
	if got := e.inv.devs[1].BuildMemory; got != "" {
		t.Fatalf("a p4 build was remembered: %q", got)
	}
}

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)"`)

// replayRecheck posts what the browser would send from the preview's recheck form: its hidden fields
// plus the picks the person made (radios, which live outside that form's own markup).
func replayRecheck(t *testing.T, e *env, body string, picks url.Values) string {
	t.Helper()
	i := strings.Index(body, `<form id="recheck"`)
	if i < 0 {
		t.Fatalf("no recheck form: %s", body)
	}
	form, _, _ := strings.Cut(body[i:], "</form>")
	post := url.Values{}
	for _, m := range hiddenField.FindAllStringSubmatch(form, -1) {
		post.Add(m[1], m[2])
	}
	for k, v := range picks {
		post[k] = v
	}
	_, out := e.do(t, "POST", "/updates/preview", "operator", post)
	return out
}

// Why (#186): the real recheck form carries the hidden fields of the page. A remembered build in them
// would come back as a posted pick, and the row would turn into "chosen by you" just because the person
// answered ANOTHER device. A remembered row must stay remembered across a recheck.
func TestRecheckForAnotherDeviceKeepsTheRememberedBuildRemembered(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	s2 := model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-a", Address: "10.0.0.4", BuildMemory: "s2cdc", Identity: s2}
	e.inv.devs[5] = model.Device{ID: 5, Name: "s2-b", Address: "10.0.0.5", Identity: s2}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32s2cdc.bin"}
	o.items[5] = ota.PreviewItem{DeviceID: 5, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"4", "5"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	body = replayRecheck(t, e, body, url.Values{"build_5": {"s2"}})
	if strings.Contains(body, "chosen by you") && !strings.Contains(body, "s2-b") {
		t.Fatal("unexpected page")
	}
	if !strings.Contains(body, "upd-prev-list") {
		t.Fatalf("recheck failed: %.600s", body[strings.Index(body, "<main"):])
	}
	prev := body[strings.Index(body, `class="upd-prev-list"`):]
	row4 := prev[strings.Index(prev, "s2-a"):strings.Index(prev, "s2-b")]
	if !strings.Contains(row4, "remembered from your last update") || strings.Contains(row4, "chosen by you") {
		t.Fatalf("device A lost its remembered state on a recheck for B: %s", row4)
	}
	start, _, _ := strings.Cut(body[strings.Index(body, `<form id="start"`):], "</form>")
	if !strings.Contains(start, `name="build_4" value="s2cdc"`) {
		t.Fatalf("Start must still carry A's remembered build: %s", start)
	}
}

// Why (#186): Forget on a device with nothing remembered changes nothing, so it leaves no audit entry.
func TestForgetWithoutAMemoryIsNotAudited(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	e.inv.devs[4] = model.Device{ID: 4, Name: "s2-a", Address: "10.0.0.4",
		Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2", Version: "16.0.0", Variant: "unknown"}}
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", Reason: "select: ESP32-S2 has two builds", BuildChoice: true}
	form := url.Values{"id": {"4"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "forget_build": {"4"}}
	e.do(t, "POST", "/updates/preview", "operator", form)
	if slices.ContainsFunc(e.aud.events, func(ev model.AuditEvent) bool { return ev.Action == "device.build_forgotten" }) {
		t.Fatalf("an empty Forget was audited: %+v", e.aud.events)
	}
}

// preselected reports whether the page checks an input other than "Start now" of the "When" card, which is
// checked by design; the tests that call it look for a build the page preselected.
func preselected(body string) bool {
	if i := strings.Index(body, `<section class="ucard upd-when"`); i >= 0 {
		j := strings.Index(body[i:], "</section>")
		body = body[:i] + body[i+j:]
	}
	return regexp.MustCompile(`<input[^>]* checked[ >/]`).MatchString(body)
}

// formFields are the hidden fields of the form with the given id on a page, as the browser would post them.
func formFields(t *testing.T, body, id string) url.Values {
	t.Helper()
	i := strings.Index(body, `<form id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no form %q: %s", id, body)
	}
	form, _, _ := strings.Cut(body[i:], "</form>")
	post := url.Values{}
	for _, m := range hiddenField.FindAllStringSubmatch(form, -1) {
		post.Add(m[1], m[2])
	}
	return post
}

// Why (#892): a device older than 10.0.0.3 must not get a release after 16.0.0 (its settings are no longer
// migrated), so the preview says why and offers one way forward: a preview of 16.0.0 for exactly those devices,
// with every other choice of the person kept (policy, delivery, backup, the time of a plan). It is an ordinary
// one-release preview, so Decide and Guard check 16.0.0 like any release the person picks, and the main batch
// never mixes two releases: its Start carries none of the step devices.
func TestPreviewOffersTheSettingsMigrationStepAsItsOwnPreview(t *testing.T) {
	e, o, _, _ := setupOTAAt(t, fixedClock{friday})
	old := model.Identity{LanguageKnown: true, Hardware: "ESP8266EX", Family: model.ChipESP8266, Version: "9.5.0", Variant: "tasmota", Image: "release-tasmota"}
	e.inv.devs[4] = model.Device{ID: 4, Name: "old-plug", Address: "10.0.0.4", Identity: old}
	old.Version = "8.5.1"
	e.inv.devs[5] = model.Device{ID: 5, Name: "old-lamp", Address: "10.0.0.5", Identity: old}
	for _, id := range []model.DeviceID{4, 5} {
		o.items[id] = ota.PreviewItem{DeviceID: id, Decision: "refuse", StepRelease: fwselect.StepRelease,
			Reason: "policy: runs 9.5.0, target 16.1.0: " + fwselect.ErrSettingsMigration.Error()}
	}
	planned := time.Date(2026, 11, 8, 3, 30, 0, 0, zoneCET)
	form := url.Values{"id": {"4", "1", "5"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "delivery": {"push"},
		"skip_backup": {"1"}, "when": {"at"}, "start_at": {planned.Format(time.RFC3339)}}
	_, body := e.do(t, "POST", "/updates/preview", "operator", form)
	for _, want := range []string{"This firmware is older than 10.0.0.3", "Needs a choice</dt><dd class=\"upd-warn\">2 devices",
		`form="step">Preview Tasmota 16.0.0 for these 2 devices</button>`, "<b>Tasmota 16.1.0</b>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preview lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "<dt>Refused</dt>") {
		t.Fatalf("a device that is offered the step counts as refused: %s", body)
	}

	// The main batch keeps one release: its Start carries device 1 only.
	if start := formFields(t, body, "start"); !slices.Equal(start["id"], []string{"1"}) || start.Get("release") != "16.1.0" {
		t.Fatalf("the main batch's Start carries %v with %q", start["id"], start.Get("release"))
	}
	// The action carries the step devices, the step release and the person's other choices, nothing else.
	step := formFields(t, body, "step")
	want := url.Values{"id": {"4", "5"}, "release": {fwselect.StepRelease}, "policy": {"only-newer"}, "delivery": {"push"},
		"skip_backup": {"1"}, "when": {"at"}, "start_at": {planned.Format(time.RFC3339)}}
	for k, v := range want {
		if !slices.Equal(step[k], v) {
			t.Fatalf("step form %s = %v, want %v (form %v)", k, step[k], v, step)
		}
	}
	if !strings.Contains(body, `<form id="step" method="post" action="/tf/updates/preview">`) {
		t.Fatalf("the step action does not open a preview: %s", body)
	}

	// Posted, it is an ordinary preview of 16.0.0 for those devices, still planned for the chosen time.
	delete(o.items, 4)
	delete(o.items, 5)
	_, body = e.do(t, "POST", "/updates/preview", "operator", step)
	if len(o.previewReqs) != 2 {
		t.Fatalf("previewed %+v", o.previewReqs)
	}
	for _, q := range o.previewReqs {
		if q.Release != fwselect.StepRelease || q.DeviceID == 1 || q.Delivery != model.DeliveryPush || !q.SkipBackup || q.Policy != model.PolicyOnlyNewer {
			t.Fatalf("the step preview asked for %+v", q)
		}
	}
	if !strings.Contains(body, "<b>Tasmota 16.0.0</b>") || goButton(t, body) != "Schedule update" {
		t.Fatalf("the step preview lost its target or its plan: %s", body)
	}

	// One device: the action says so.
	o.items[4] = ota.PreviewItem{DeviceID: 4, Decision: "refuse", StepRelease: fwselect.StepRelease, Reason: fwselect.ErrSettingsMigration.Error()}
	_, body = e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"4", "1"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	if !strings.Contains(body, `form="step">Preview Tasmota 16.0.0 for this device</button>`) {
		t.Fatalf("one step device: %s", body)
	}

	// Only step devices: nothing starts from this page, the aside points at the step, and it does not claim
	// that no device can be updated (the step can update them).
	o.items[5] = ota.PreviewItem{DeviceID: 5, Decision: "refuse", StepRelease: fwselect.StepRelease, Reason: fwselect.ErrSettingsMigration.Error()}
	_, body = e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"4", "5"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	if !strings.Contains(body, "These devices take Tasmota 16.0.0 first: preview it above.") || strings.Contains(body, `id="start-go"`) ||
		strings.Contains(body, "No device can be updated") {
		t.Fatalf("a page with only step devices: %s", body)
	}

	// Below 8.1.0 there is no step (16.0.0 would reset the settings): the device is refused with Tasmota's
	// migration path, and no 16.0.0 preview is offered for it.
	o.items[6] = ota.PreviewItem{DeviceID: 6, Decision: "refuse", Reason: "policy: runs 7.2.0, target 16.1.0: " + fwselect.ErrMigrationPath.Error()}
	old.Version = "7.2.0"
	e.inv.devs[6] = model.Device{ID: 6, Name: "older-plug", Address: "10.0.0.6", Identity: old}
	_, body = e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"6", "1"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	if !strings.Contains(body, "This firmware is older than 8.1.0") || !strings.Contains(body, "<dt>Refused</dt><dd class=\"upd-bad\">1 device") ||
		strings.Contains(body, `form="step"`) || strings.Contains(body, "Needs a choice") {
		t.Fatalf("a device below the migration path: %s", body)
	}
}

// Why (#987): the same path must read the same on the device page and in the update preview. The preview used to put
// "Over MQTT:" before the MQTT path and said nothing for the HTTP paths, so the live test's two devices read two
// different ways. Both rows now show the chooser's sentence for the same facts, naming the commands and the image.
func TestPreviewShowsTheDevicePageSentenceForEveryPath(t *testing.T) {
	now := time.Now()
	overMQTT := mqttFacts(now, model.MQTTPasswordOwn)
	overHTTP := mqttFacts(now, model.MQTTPasswordOwn)
	overHTTP.HTTP = transport.HTTPState{State: transport.HTTPOK}
	overHTTP.MQTT.Ours = false
	e, o, _, _ := setupOTA(t)
	want := map[model.DeviceID]string{}
	for id, f := range map[model.DeviceID]transport.Facts{1: overMQTT, 2: overHTTP} {
		p := transport.Choose(f)
		o.items[id] = ota.PreviewItem{DeviceID: id, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz",
			Path: p.Update, PathText: p.Reason(transport.ActUpdate)}
		c, _ := cardOfFacts(f)
		want[id] = rowByKey(c.Actions, "Update (download)").Sub
	}
	_, body := e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"1", "2"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	// two rows, two paths: the first row's path is the one What happens says (a tie), the other row keeps its own note
	shared := regexp.MustCompile(`<dd data-path-shared>([^<]*)</dd>`).FindStringSubmatch(body)
	notes := regexp.MustCompile(`<span class="upd-prow-note" data-path>([^<]*)</span>`).FindAllStringSubmatch(body, -1)
	if shared == nil || len(notes) != 1 {
		t.Fatalf("want the shared sentence in What happens and one note on the row that differs, got %q and %d notes: %s", shared, len(notes), body)
	}
	if text := html.UnescapeString(shared[1]); text != want[1] {
		t.Errorf("What happens says %q, device page says %q", text, want[1])
	}
	if text := html.UnescapeString(notes[0][1]); text != want[2] {
		t.Errorf("device 2: preview says %q, device page says %q", text, want[2])
	}
	if strings.Contains(body, "Over MQTT:") {
		t.Errorf("the preview still prefixes the path with Over MQTT: %s", body)
	}
}

// mqttPathText is the chooser's sentence for an update over MQTT, as the engine hands it to the preview.
const mqttPathText = "commands over MQTT, the image over HTTP from TasmoFleet's firmware server; the device is reached over MQTT"

// pageSlice is s from the first from to the next to (exclusive), or a fatal error naming what is missing.
func pageSlice(t *testing.T, s, from, to string) string {
	t.Helper()
	i := strings.Index(s, from)
	if i < 0 {
		t.Fatalf("no %q in: %s", from, s)
	}
	out, _, _ := strings.Cut(s[i:], to)
	return out
}

// whatHappens is the "What happens" card of a preview page.
func whatHappens(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="what-h"`)
	if i < 0 {
		t.Fatalf("no What happens card: %s", body)
	}
	card, _, _ := strings.Cut(body[i:], "</aside>")
	return card
}

// Why (#1134, A4-002): a fleet of 18 devices that all go the same way read the same sentence 18 times, so the one row
// that went another way (and why it did) was lost in the noise. The sentence belongs to the page: it is said once in
// What happens, and a row prints a note only where its path differs, so the note is the thing that stands out.
func TestPreviewSaysTheSharedPathOnce(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	var ids []string
	for i := 10; i < 28; i++ { // 18 devices on the shared path
		id := model.DeviceID(i)
		e.inv.devs[id] = model.Device{ID: id, Name: "dev" + strconv.Itoa(i), Address: "10.0.1." + strconv.Itoa(i), Identity: model.Identity{Family: model.ChipESP32, Version: "15.0.0", Variant: "tasmota32"}}
		o.items[id] = ota.PreviewItem{DeviceID: id, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota32.bin", Path: transport.DownloadMQTT, PathText: mqttPathText}
		ids = append(ids, strconv.Itoa(i))
	}
	other := "commands over HTTP, the image over HTTP from TasmoFleet's firmware server"
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz", Path: transport.DownloadHTTP, PathText: other}
	ids = append([]string{"1"}, ids...)
	_, body := e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": ids, "release": {"16.1.0"}, "policy": {"only-newer"}})

	shared := html.EscapeString("Commands over MQTT, the image over HTTP from TasmoFleet's firmware server; the device is reached over MQTT.")
	if n := strings.Count(body, shared); n != 1 {
		t.Fatalf("the shared path sentence appears %d times, want once:\n%s", n, body)
	}
	if !strings.Contains(whatHappens(t, body), shared) {
		t.Errorf("the shared sentence is not in What happens: %s", whatHappens(t, body))
	}
	notes := regexp.MustCompile(`<span class="upd-prow-note" data-path>([^<]*)</span>`).FindAllStringSubmatch(body, -1)
	if len(notes) != 1 || html.UnescapeString(notes[0][1]) != "Commands over HTTP, the image over HTTP from TasmoFleet's firmware server." {
		t.Fatalf("only the device that goes another way keeps a note, got %q", notes)
	}
}

// Why (#1134): the shared sentence is the one most rows going ahead share. Which one is a pure function of the rows,
// so these edge cases pin it: it must not depend on map order, count a refused row's reason, or invent a sentence
// when nothing goes ahead.
func TestSharedPathOfThePreview(t *testing.T) {
	row := func(go_ bool, text string) previewRow {
		return previewRow{Go: go_, Item: ota.PreviewItem{Path: transport.DownloadMQTT, PathText: text}}
	}
	for _, c := range []struct {
		name string
		rows []previewRow
		want string
	}{
		{"no row goes ahead", []previewRow{row(false, "a"), row(false, "a")}, ""},
		{"no rows", nil, ""},
		{"one row", []previewRow{row(true, "a")}, "A."},
		{"the majority wins", []previewRow{row(true, "a"), row(true, "b"), row(true, "b")}, "B."},
		{"a tie goes to the first row", []previewRow{row(true, "b"), row(true, "a"), row(true, "a"), row(true, "b")}, "B."},
		{"a refused row never counts", []previewRow{row(false, "r"), row(false, "r"), row(true, "a")}, "A."},
		{"a row without a path says nothing", []previewRow{row(true, ""), row(true, "a")}, "A."},
	} {
		if got := (previewPage{Rows: c.rows}).SharedPath(); got != c.want {
			t.Errorf("%s: SharedPath = %q, want %q", c.name, got, c.want)
		}
	}
}

// Why (#1134, A4-001): Policy, Delivery and Variant override were words of the engine, and what each choice does was
// only a hover text, so nobody on a phone could read it. The fields say in plain words which devices and how the file
// arrives, the explanation is on the page, and they sit in a closed Advanced fold because most updates never touch them.
func TestNewUpdateOptionsSayWhatTheyDo(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/updates/new", "operator", nil)
	card := pageSlice(t, body, `class="ucard upd-opts"`, "</section>")
	for _, gone := range []string{">Policy<", "Policy\n", "Delivery\n", ">Delivery<", "Variant override", " title="} {
		if strings.Contains(card, gone) {
			t.Errorf("the options card still has %q: %s", gone, card)
		}
	}
	fold := pageSlice(t, card, `<details class="fold upd-adv"`, "</details>")
	if strings.HasPrefix(fold, `<details class="fold upd-adv" open`) {
		t.Errorf("a default form opens the Advanced fold: %s", fold)
	}
	for _, want := range []string{
		"Which devices", "Only devices on an older version", "Devices already on the release or a newer one are left alone.",
		"How devices get the file", "Download from TasmoFleet", "Push when possible",
		"Build override (rarely needed)", `name="policy"`, `name="delivery"`, `name="variant"`,
		`<option value="reinstall"`, `<option value="allow-downgrade"`,
	} {
		if !strings.Contains(fold, want) {
			t.Errorf("the Advanced fold lacks %q: %s", want, fold)
		}
	}
	if !strings.Contains(card, `name="backup"`) || strings.Contains(fold, `name="backup"`) {
		t.Errorf("the backup choice is a plain option outside the fold: %s", card)
	}
}

// Why (#1134): a fold that is closed must never hide a choice the person made. "Change" from the preview comes back
// with the posted options, so any of them off its default opens the fold, and a default form leaves it closed.
func TestAdvancedFoldOpensForAChosenOption(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	open := func(extra url.Values) bool {
		form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}, "delivery": {""}, "variant": {""}}
		for k, v := range extra {
			form[k] = v
		}
		_, body := e.do(t, "POST", "/updates/new", "operator", form)
		return strings.Contains(body, `<details class="fold upd-adv" open`)
	}
	if open(nil) {
		t.Error("default options opened the fold")
	}
	for name, extra := range map[string]url.Values{
		"policy":   {"policy": {"reinstall"}},
		"delivery": {"delivery": {"push"}},
		"variant":  {"variant": {"sensors"}},
	} {
		if !open(extra) {
			t.Errorf("a chosen %s left the fold closed, hiding the choice", name)
		}
	}
}

// Why (#1134, A4-003): What happens answers "what will this do and when" in four lines. File names, the cache and
// the address the devices fetch from are for a person debugging, so they sit in a closed Details fold. The Start row,
// the late-start rule and the Start button are what the start script keeps in step, so they stay visible.
func TestWhatHappensFoldsTheInternals(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz", Path: transport.DownloadMQTT, PathText: mqttPathText}
	_, body := e.do(t, "POST", "/updates/preview", "operator", url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}})
	card := whatHappens(t, body)
	i := strings.Index(card, `<details class="fold upd-details"`)
	if i < 0 {
		t.Fatalf("no Details fold: %s", card)
	}
	fold, _, _ := strings.Cut(card[i:], "</details>")
	outside := card[:i] + card[i+len(fold):]
	for _, want := range []string{"Files", "From cache", "Delivery"} {
		if !strings.Contains(fold, want) || strings.Contains(outside, ">"+want+"<") {
			t.Errorf("%q belongs inside the Details fold only", want)
		}
	}
	if strings.HasPrefix(fold, `<details class="fold upd-details" open`) {
		t.Error("Details is open on load")
	}
	for _, want := range []string{"data-starts", "data-starts-rule", `id="start-go"`, ">Target<", ">Devices<", ">Estimated<"} {
		if !strings.Contains(outside, want) || strings.Contains(fold, want) {
			t.Errorf("%q must stay visible, outside the Details fold", want)
		}
	}
}

// Why (#1134): moving Delivery into the closed Details fold hid "no backup" from the review step. Unticking "Back up
// each device before flashing" is the riskiest choice on the page (a failed flash leaves nothing to restore), so a
// choice the person made is never hidden: it is said outside the fold, and the default says nothing.
func TestWhatHappensShowsNoBackupOutsideTheFold(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	o.items[1] = ota.PreviewItem{DeviceID: 1, Decision: "upgrade", Plan: model.PlanDirect, Filename: "tasmota.bin.gz", Path: transport.DownloadMQTT, PathText: mqttPathText}
	for _, c := range []struct {
		name string
		form url.Values
		want bool
	}{
		{"unticked", url.Values{"backup_shown": {"1"}}, true},
		{"ticked", url.Values{"backup_shown": {"1"}, "backup": {"1"}}, false},
	} {
		form := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
		for k, v := range c.form {
			form[k] = v
		}
		_, body := e.do(t, "POST", "/updates/preview", "operator", form)
		card := whatHappens(t, body)
		i := strings.Index(card, `<details class="fold upd-details"`)
		if i < 0 {
			t.Fatalf("%s: no Details fold: %s", c.name, card)
		}
		fold, _, _ := strings.Cut(card[i:], "</details>")
		outside := card[:i] + card[i+len(fold):]
		if got := strings.Contains(outside, "without a backup first"); got != c.want {
			t.Errorf("%s: no-backup line outside the Details fold = %v, want %v: %s", c.name, got, c.want, outside)
		}
	}
}

// Why (#1134, A4-004): the quick selection was a row of submit buttons of an empty GET form, which a screen reader
// announces as buttons that navigate. It is a menu of links to the page with the choice in the URL (the same GET as
// before, so no CSRF token ends up in an address); static/select.js still picks in the page when it runs.
func TestQuickSelectUsesLinks(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/updates/new", "operator", nil)
	menu := pageSlice(t, body, `class="umenu upd-quick"`, "</details>")
	if !strings.Contains(menu, ">Quick select</summary>") {
		t.Errorf("the menu is not called Quick select: %s", menu)
	}
	links := regexp.MustCompile(`<a [^>]*href="([^"]*)"[^>]*data-pick="([^"]*)"[^>]*>([^<]*)</a>`).FindAllStringSubmatch(menu, -1)
	if len(links) < 3 || links[0][3] != "Devices that can be updated" || links[0][2] != "all" || !strings.HasSuffix(links[0][1], "/updates/new?select=all") {
		t.Fatalf("the first item is not the link to Devices that can be updated: %q in %s", links, menu)
	}
	if strings.Contains(menu, "<button") || strings.Contains(body, `id="pick-form"`) || strings.Contains(body, `form="pick-form"`) {
		t.Errorf("the quick selection still submits buttons of a GET form: %s", menu)
	}
	// the links work without script: the server honours the choice
	_, body = e.do(t, "GET", "/updates/new?select=none", "operator", nil)
	if !strings.Contains(body, `data-select-n>0 selected`) {
		t.Errorf("select=none left a device ticked: %s", body)
	}
}
