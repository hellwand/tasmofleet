package web

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// storedRun is a scheduled run as the store keeps it: kitchen (#1) failed, attic (#2) backed up, balcony skipped
// while offline, a device deleted since (no id) backed up, and cellar failed.
func storedRun(id int64, at time.Time, completed bool) model.BackupRun {
	return model.BackupRun{ID: id, Trigger: model.BackupRunScheduled, StartedAt: at, FinishedAt: at.Add(95 * time.Second), Completed: completed,
		Tried: 4, OK: 2, Failed: 2, Skipped: 1, Items: []model.BackupRunItem{
			{DeviceID: 1, DeviceName: "kitchen", Outcome: model.BackupOutcomeFailed, Reason: "no answer within 30 s", At: at},
			{DeviceID: 2, DeviceName: "attic", Outcome: model.BackupOutcomeOK, At: at},
			{DeviceID: 9, DeviceName: "balcony", Outcome: model.BackupOutcomeSkipped, Reason: "offline", Since: at.Add(-50 * time.Hour), At: at},
			{DeviceID: 0, DeviceName: "garage", Outcome: model.BackupOutcomeOK, At: at},
			{DeviceID: 8, DeviceName: "cellar", Outcome: model.BackupOutcomeFailed, Reason: "the device refused the password", At: at},
		}}
}

// activityEnv is the Activity list with Updates on and the Backups page wired, holding two finished update jobs: TX-0006
// an hour ago and TX-0005 three hours ago.
func activityEnv(t *testing.T, fleet *fakeFleet) *env {
	t.Helper()
	now := time.Now()
	jobs := &fakeJobs{jobs: []model.Job{
		{ID: 1, BatchID: 5, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-3 * time.Hour)},
		{ID: 2, BatchID: 6, DeviceID: 2, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
	}}
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) {
		d.BackupFleet = fleet
		d.OTA, d.Jobs, d.Firmware, d.Batches = &fakeOTA{}, jobs, &fakeFW{}, fakeBatches{}
		d.BuildMemory = d.Inventory.(*fakeInv)
	})
	return e
}

// histRow is the Activity history row that links href, or "" when there is none.
func histRow(body, href string) string {
	for _, row := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(body, -1) {
		if strings.Contains(row, `href="`+href+`"`) {
			return row
		}
	}
	return ""
}

// Why (#1242): a scheduled backup run is stored apart from the jobs, so the Activity list never showed it and a
// person could not tell that the scheduler ran or how it went. Each stored run is a row of the history, dated by its
// start between the jobs around it, started by "Scheduler", with its counts and result, and it links its own page.
func TestActivityListsScheduledRunsByTheirStart(t *testing.T) {
	run := storedRun(12, time.Now().Add(-2*time.Hour), true)
	e := activityEnv(t, &fakeFleet{runs: []model.BackupRun{run}})
	_, body := e.do(t, "GET", "/transactions", "operator", nil)
	row := histRow(body, "/tf/devices/backups/runs/12")
	if row == "" {
		t.Fatalf("the scheduled run is not in the Activity history:\n%.3000s", body)
	}
	text := strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(row, " "))), " ")
	for _, want := range []string{"Scheduled backup of 5 devices", "2 backed up · 2 failed · 1 skipped", "2 failed", "Scheduler", "RUN-0012"} {
		if !strings.Contains(text, want) {
			t.Errorf("run row %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "TX-") {
		t.Errorf("a run is no batch and has no TX number: %q", text)
	}
	// Each count keeps its word on one line (U+00A0): a narrow cell wraps between the counts, never "1 / failed".
	if want := "2\u00a0backed\u00a0up · 2\u00a0failed · 1\u00a0skipped"; !strings.Contains(row, want) {
		t.Errorf("run row splits a count from its word, want %q in:\n%s", want, row)
	}
	newer, mid, older := strings.Index(body, ">TX-0006<"), strings.Index(body, `href="/tf/devices/backups/runs/12"`), strings.Index(body, ">TX-0005<")
	if newer < 0 || older < 0 || newer >= mid || mid >= older {
		t.Errorf("order TX-0006 %d, run %d, TX-0005 %d: the run must sit between the jobs by its start", newer, mid, older)
	}
}

// Why (#1242): a device's Activity ("All activity" on its page) says the result is the device's own. A run that held
// the device is listed with how that device fared, not the fleet's count; a run without it is not listed.
func TestDeviceActivityListsTheRunsThatHeldItWithItsOwnResult(t *testing.T) {
	at := time.Now().Add(-2 * time.Hour)
	other := model.BackupRun{ID: 13, Trigger: model.BackupRunScheduled, StartedAt: at.Add(time.Hour), Completed: true, Tried: 1, OK: 1,
		Items: []model.BackupRunItem{{DeviceID: 2, DeviceName: "attic", Outcome: model.BackupOutcomeOK, At: at}}}
	e := activityEnv(t, &fakeFleet{runs: []model.BackupRun{other, storedRun(12, at, true)}})
	_, body := e.do(t, "GET", "/transactions?device=1", "operator", nil)
	row := histRow(body, "/tf/devices/backups/runs/12")
	if row == "" || !strings.Contains(row, ">Failed<") || strings.Contains(row, "2 failed") {
		t.Errorf("kitchen's Activity must list run 12 with kitchen's own result Failed:\n%s", row)
	}
	if histRow(body, "/tf/devices/backups/runs/13") != "" {
		t.Error("a run that did not hold kitchen is in kitchen's Activity")
	}
}

// Why (#1242, #1339): the page of one run answers "which devices need me": the failed ones first, then the skipped,
// then the backed up, each group by name, with the reason in words. A deleted device keeps its name but has no link
// (its page is gone), and a run that a shutdown cut short says so.
func TestBackupRunPageListsFailedFirstWithReasons(t *testing.T) {
	at := time.Now().Add(-26 * time.Hour)
	e := fleetEnv(t, &fakeFleet{runs: []model.BackupRun{storedRun(12, at, true), storedRun(14, at, false)}})
	resp, body := e.do(t, "GET", "/devices/backups/runs/12", "operator", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("run page: %d", resp.StatusCode)
	}
	names := regexp.MustCompile(`class="bk-name[^"]*"[^>]*>([^<]+)<`).FindAllStringSubmatch(body, -1)
	var got []string
	for _, m := range names {
		got = append(got, m[1])
	}
	if want := []string{"cellar", "kitchen", "balcony", "attic", "garage"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("rows = %v, want failed, skipped, backed up, each by name: %v", got, want)
	}
	text := shownText(body)
	for _, want := range []string{"Scheduled backup of 5 devices", "2 failed", "No answer within 30 s", "The device refused the password", "Offline since", "Scheduler"} {
		if !strings.Contains(text, want) {
			t.Errorf("run page lacks %q", want)
		}
	}
	if !strings.Contains(body, `href="/tf/devices/1"`) || strings.Contains(body, `>garage</a>`) || strings.Contains(body, "#0<") {
		t.Error("a current device must link its page; the deleted one has neither a link nor a #0")
	}
	if _, cut := e.do(t, "GET", "/devices/backups/runs/14", "operator", nil); !strings.Contains(shownText(cut), "Cut short") {
		t.Error("a run cut short by a shutdown does not say so")
	}
}

// Why: a link to a run that the retention removed, a marker or a mistyped id is a missing page (404), never a
// server error and never an empty run.
func TestBackupRunPageOfAnUnknownRunIsNotFound(t *testing.T) {
	e := fleetEnv(t, &fakeFleet{runs: []model.BackupRun{storedRun(12, time.Now(), true)}})
	for _, p := range []string{"/devices/backups/runs/99", "/devices/backups/runs/abc", "/devices/backups/runs/0", "/devices/backups/runs/-3"} {
		if resp, _ := e.do(t, "GET", p, "operator", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", p, resp.StatusCode)
		}
	}
}

// Why (#1242): the run page belongs to Device backups, not to Updates. With Updates switched off the server still
// builds (the route conflicts with no other) and the page answers, while /transactions keeps explaining why it is off.
func TestBackupRunPageWorksWithUpdatesOff(t *testing.T) {
	e := fleetEnv(t, &fakeFleet{runs: []model.BackupRun{storedRun(12, time.Now(), true)}})
	if resp, _ := e.do(t, "GET", "/devices/backups/runs/12", "operator", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("run page with Updates off = %d, want 200", resp.StatusCode)
	}
	if resp, body := e.do(t, "GET", "/transactions", "operator", nil); resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "Updates are switched off") {
		t.Errorf("/transactions with Updates off = %d, want the explanation", resp.StatusCode)
	}
}

// Why (#1242): one rule words a run's result for its Activity row and its page head. A shutdown that cut the run short
// is said first (its counts are partial), then failures; skipped devices are no failures (#409) but a run that left
// devices out did not fully succeed either.
func TestRunResult(t *testing.T) {
	for _, c := range []struct {
		run  model.BackupRun
		want string
		tone ui.Tone
	}{
		{model.BackupRun{Completed: true, OK: 40}, "Succeeded", ui.ToneOK},
		{model.BackupRun{Completed: true, OK: 40, Skipped: 8}, "Completed with warnings", ui.ToneWarn},
		{model.BackupRun{Completed: true, OK: 37, Failed: 3, Skipped: 8}, "3 failed", ui.ToneDanger},
		{model.BackupRun{Completed: false, OK: 3, Failed: 1}, "Cut short", ui.ToneWarn},
	} {
		if got, tone := runResult(c.run); got != c.want || tone != c.tone {
			t.Errorf("runResult(%+v) = %q %s, want %q %s", c.run, got, tone, c.want, c.tone)
		}
	}
}

// Why (#1465): the run's title is a whole sentence per count, so a run of one device reads "1 device", never a
// plural glued on, and a later translation gets two whole texts.
func TestRunTitle(t *testing.T) {
	for _, c := range []struct {
		run  model.BackupRun
		want string
	}{
		{model.BackupRun{OK: 1}, "Scheduled backup of 1 device"},
		{model.BackupRun{Skipped: 1}, "Scheduled backup of 1 device"},
		{model.BackupRun{OK: 40, Failed: 2, Skipped: 8}, "Scheduled backup of 50 devices"},
	} {
		if got := runTitle(c.run); got != c.want {
			t.Errorf("runTitle(%+v) = %q, want %q", c.run, got, c.want)
		}
	}
}

// Why (#1242): the last-run card on Device backups leads to that run's page, where every device's result is listed.
func TestLastRunCardLinksItsRun(t *testing.T) {
	e := fleetEnv(t, fleetFixture(time.Now()))
	_, body := e.do(t, "GET", "/devices/backups", "operator", nil)
	card := body[strings.Index(body, `id="card-lastrun"`):]
	if !strings.Contains(card[:min(len(card), 4000)], `href="/tf/devices/backups/runs/1"`) {
		t.Errorf("the last-run card does not link its run:\n%.2000s", card)
	}
}
