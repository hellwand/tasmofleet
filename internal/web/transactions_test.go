package web

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// Why: a fresh "New update" starts with every device that has an update ticked (the prototype's
// default), so the common case is one click; a device that cannot be updated (offline) is never
// ticked, and a page opened with a selection (the device list's bulk bar) keeps exactly that one.
func TestNewUpdatePreselectsTheOutdatedDevicesThatCanBeUpdated(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	j.jobs = nil
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOffline}
	_, body := e.do(t, "GET", "/updates/new", "operator", nil)
	if !strings.Contains(body, `value="1" aria-label="Select kitchen" checked`) {
		t.Errorf("the outdated online device is not preselected: %s", body)
	}
	if strings.Contains(body, `aria-label="Select attic" checked`) || !strings.Contains(body, `aria-label="Select attic" disabled`) {
		t.Errorf("an offline device must be neither selectable nor preselected")
	}
	if !strings.Contains(body, `<dd data-plan-devices>2</dd>`) {
		t.Errorf("the plan counts the preselected devices without JavaScript: %s", body)
	}
	_, body = e.do(t, "POST", "/updates/new", "operator", url.Values{"id": {"3"}})
	if strings.Contains(body, `aria-label="Select kitchen" checked`) || !strings.Contains(body, `aria-label="Select stuck" checked`) {
		t.Errorf("a posted selection replaces the default")
	}
}

// Why: the engine refuses a device that is in a running transaction; the picker says so before
// the preview instead of offering a device that cannot be updated now.
func TestDeviceInARunningTransactionIsNotSelectable(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobAwaitReboot, CreatedAt: time.Now()},
		{ID: 2, BatchID: 6, DeviceID: 3, State: model.JobSucceeded, CreatedAt: time.Now()},
	}
	_, body := e.do(t, "GET", "/updates/new", "operator", nil)
	if !strings.Contains(body, `aria-label="Select kitchen" disabled`) || !strings.Contains(body, "In a running job") {
		t.Errorf("the device that is being updated is offered: %s", body)
	}
	if !strings.Contains(body, `aria-label="Select stuck" checked`) {
		t.Errorf("a finished job must not block its device")
	}
}

// Why: the picker's checkbox says "Back up each device before flashing"; leaving it unticked is
// the explicit choice to skip the backup, and it must reach the engine. A form without the
// checkbox (the preview's hidden fields) keeps meaning "back up" unless it says skip_backup=1.
func TestBackupCheckboxDecidesTheBackup(t *testing.T) {
	e, o, _, _ := setupOTA(t)
	base := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"only-newer"}}
	for _, c := range []struct {
		name string
		add  url.Values
		skip bool
	}{
		{"ticked", url.Values{"backup_shown": {"1"}, "backup": {"1"}}, false},
		{"unticked", url.Values{"backup_shown": {"1"}}, true},
		{"hidden fields, default", url.Values{}, false},
		{"hidden fields, skip", url.Values{"skip_backup": {"1"}}, true},
	} {
		form := url.Values{}
		for k, v := range base {
			form[k] = v
		}
		for k, v := range c.add {
			form[k] = v
		}
		_, body := e.do(t, "POST", "/updates/preview", "operator", form)
		if o.previewReqs[0].SkipBackup != c.skip {
			t.Errorf("%s: SkipBackup = %v, want %v", c.name, o.previewReqs[0].SkipBackup, c.skip)
		}
		if strings.Contains(body, `name="skip_backup" value="1"`) != c.skip {
			t.Errorf("%s: the choice does not survive the preview", c.name)
		}
	}
}

// Why: the preview's "Change" goes back to the picker with the same devices and options, so a
// second look does not mean picking everything again.
func TestPreviewChangeKeepsTheChoice(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	form := url.Values{"id": {"2"}, "release": {"16.0.0"}, "policy": {"reinstall"}, "skip_backup": {"1"}}
	_, body := e.do(t, "POST", "/updates/new", "operator", form)
	for _, want := range []string{`aria-label="Select attic" checked`, `value="16.0.0" checked`, `value="reinstall" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("the picker lost %q", want)
		}
	}
	if strings.Contains(body, `name="backup" value="1" checked`) {
		t.Errorf("the skipped backup came back ticked")
	}
}

// Why: the open log is the one that needs attention: a failed device first, else one that is
// running; ?job= keeps the reader's choice across the page's refreshes.
func TestTransactionOpensTheLogThatNeedsAttention(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, State: model.JobUpgradeIssued, TargetRelease: "16.1.0", CreatedAt: now},
		{ID: 3, BatchID: 7, DeviceID: 3, State: model.JobFailed, TargetRelease: "16.1.0", LastError: "device did not come back", CreatedAt: now},
	}
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	if !strings.Contains(body, "Log · stuck") || !strings.Contains(body, `id="job-3" aria-current="true"`) {
		t.Errorf("the failed device's log is not the open one: %s", body)
	}
	if !strings.Contains(body, "Error: device did not come back") {
		t.Errorf("the failure is not in the log")
	}
	_, body = e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	if !strings.Contains(body, "Log · attic") || !strings.Contains(body, `/tf/transactions/7/live?job=2`) {
		t.Errorf("the chosen log is not kept for the refresh: %s", body)
	}
}

// Why: "Retry failed" while devices still run would only be refused (the engine retries a
// finished transaction); the button says so instead of leading to the refusal.
func TestRetryWaitsForTheTransactionToFinish(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobFailed, TargetRelease: "16.1.0", CreatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: now},
	}
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	if bt := buttonTag(body, "Retry failed (1)"); !blockedButton(bt) || describedBy(bt) != "txn-retry-why" || strings.Contains(body, `/transactions/7/retry"`) {
		t.Errorf("a running transaction offers a working retry, or the blocked one is not described: %s", bt)
	}
	if line := elementText(body, "txn-retry-why", "</p>"); line != "Retry becomes available when every device has finished." {
		t.Errorf("the reason under Retry failed: %q", line)
	}
	// the reason is one line under the whole header, not a column of the button: Retry failed stays next to Cancel
	// remaining instead of floating away from the action it belongs with
	acts := sliceBetween(body, `<div class="pghead-acts">`, `</div>`)
	if !strings.Contains(acts, "Retry failed (1)") || !strings.Contains(acts, "Cancel remaining") || strings.Contains(acts, `id="txn-retry-why"`) {
		t.Errorf("the header's buttons are not side by side with the reason outside them: %s", acts)
	}
	if !strings.Contains(body, `<p class="pghead-why" id="txn-retry-why">`) {
		t.Errorf("the reason is not the header's own line: %s", body)
	}
	if !strings.Contains(body, "The 1 waiting device is skipped.") || !strings.Contains(body, `data-dlg-verb="Cancel remaining"`) {
		t.Errorf("Cancel remaining does not say what it skips: %s", body)
	}
}

// Why: a "Make compliant" transaction is about settings, not firmware: it shows each device with
// the commands it got and whether they were applied, and leads back to the policy.
func TestMakeCompliantTransactionShowsTheChanges(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindPolicy, Commands: "TelePeriod 300", State: model.JobSucceeded, CreatedBy: "adam", CreatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, Kind: model.KindPolicy, Commands: "TelePeriod 300\nPowerOnState 0", State: model.JobFailed, LastError: "the device is unreachable", CreatedAt: now},
	}
	_, body := e.do(t, "GET", "/transactions/7", "admin", nil)
	for _, want := range []string{"<h1>Make compliant</h1>", "started from Policy by adam · 2 devices · 3 changes", "PowerOnState 0", ">Verified<", ">Failed<", "The device is unreachable", ">Back to policy<", "<b>1</b> applied"} {
		if !strings.Contains(body, want) {
			t.Errorf("the compliant page lacks %q", want)
		}
	}
	if strings.Contains(body, "Log · ") {
		t.Errorf("a policy transaction has no firmware log panel")
	}
}

// Why (#1139): while a Make compliant job runs, the page's only way out that matters is the one that
// stops it, and that is a destructive one; "Back to policy" as the primary button invited leaving the
// work and "Cancel remaining" sat beside it at the same weight. Running: no primary button, Cancel
// remaining is a quiet danger link, a status line says what is going on in words. Finished: Back to
// policy is the next step and becomes primary. An update batch keeps its plain Cancel remaining.
func TestRunningPolicyJobHasNoPrimaryAction(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	policyJobs := func(second model.JobState) []model.Job {
		return []model.Job{
			{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindPolicy, Commands: "TelePeriod 300", State: model.JobSucceeded, CreatedBy: "adam", CreatedAt: now},
			{ID: 2, BatchID: 7, DeviceID: 2, Kind: model.KindPolicy, Commands: "TelePeriod 300", State: second, CreatedBy: "adam", CreatedAt: now},
		}
	}
	status := regexp.MustCompile(`<p class="pghead-sub" role="status">([^<]*)</p>`)

	j.jobs = policyJobs(model.JobApplying)
	_, body := e.do(t, "GET", "/transactions/7", "admin", nil)
	acts := sliceBetween(body, `<div class="pghead-acts">`, `</div>`)
	if strings.Contains(acts, "btn-primary") {
		t.Errorf("a running job has no primary button: %s", acts)
	}
	if !strings.Contains(acts, `class="btn btn-danger-link"`) || !strings.Contains(acts, ">Cancel remaining<") {
		t.Errorf("Cancel remaining is a danger link while the job runs: %s", acts)
	}
	if !strings.Contains(acts, ">Back to policy<") {
		t.Errorf("the way back stays: %s", acts)
	}
	if m := status.FindStringSubmatch(body); m == nil || m[1] != "Changing 2 devices · 1 done" {
		t.Errorf("the running status line, got %v", m)
	}
	if txn := between(body, `<div id="txn"`, "</main>"); strings.Count(txn, `role="status"`) != 1 || !strings.Contains(txn, `<div class="upd-counts">`) {
		t.Errorf("one live region in the job, not two that announce the same progress: the counts below it are plain text")
	}

	j.jobs = policyJobs(model.JobSucceeded)
	_, body = e.do(t, "GET", "/transactions/7", "admin", nil)
	acts = sliceBetween(body, `<div class="pghead-acts">`, `</div>`)
	if !regexp.MustCompile(`class="btn btn-primary"[^>]*href="/tf/policy"[^>]*>Back to policy<|href="/tf/policy"[^>]*class="btn btn-primary"[^>]*>Back to policy<`).MatchString(acts) || strings.Contains(acts, "Cancel remaining") {
		t.Errorf("a finished job leads back to the policy with the primary button: %s", acts)
	}
	if m := status.FindStringSubmatch(body); m == nil || m[1] != "Finished · 2 of 2 devices changed" {
		t.Errorf("the finished status line, got %v", m)
	}

	// an update batch keeps its look: a plain Cancel remaining, no policy status line
	j.jobs = []model.Job{{ID: 3, BatchID: 8, DeviceID: 1, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: now}}
	_, body = e.do(t, "GET", "/transactions/8", "admin", nil)
	if strings.Contains(body, "btn-danger-link") || status.MatchString(body) || !strings.Contains(body, `<div class="upd-counts" role="status">`) || !strings.Contains(sliceBetween(body, `<div class="pghead-acts">`, `</div>`), `class="btn"`) {
		t.Errorf("an update batch is unchanged: %s", sliceBetween(body, `<div class="pghead-acts">`, `</div>`))
	}
}

// Why: the history is one row per transaction, newest first, with what it did and how it ended;
// a running one is also on top as a card with its progress.
func TestTransactionsListRunningCardAndHistory(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 4, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.0.0", CreatedAt: now.Add(-time.Hour)},
		{ID: 2, BatchID: 5, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now},
		{ID: 3, BatchID: 5, DeviceID: 2, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: now},
	}
	_, page := e.do(t, "GET", "/transactions", "operator", nil)
	body := between(page, `<main id="main" tabindex="-1">`, "</main>") // the status bar below it names the running transaction too
	card := strings.Index(body, `class="txn-card"`)
	tx5, tx4 := strings.LastIndex(body, ">TX-0005<"), strings.Index(body, ">TX-0004<")
	if card < 0 || tx5 < 0 || tx4 < 0 || tx5 > tx4 || card > tx5 {
		t.Fatalf("want the running card, then TX-0005 before TX-0004: %s", body)
	}
	if !strings.Contains(body, "1 of 2 done") || !strings.Contains(body, ">Update to Tasmota 16.1.0<") || !strings.Contains(body, ">2 devices<") {
		t.Errorf("the running transaction's card or row lacks its facts: %s", body)
	}
}

// Why (#1199): the running card says when the transaction started, and says it with the same instant as its
// history row, so the planned-start rule (#825) lives in one place and the two never differ.
func TestTransactionsRunningCardShowsStart(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	at := time.Now().Add(-25 * time.Minute)
	j.jobs = []model.Job{{ID: 3, BatchID: 5, DeviceID: 2, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: at}}
	_, page := e.do(t, "GET", "/transactions", "operator", nil)
	card := between(page, `class="txn-card"`, "</a>")
	stamp := `<time data-ts="relative" datetime="` + at.UTC().Format(time.RFC3339) + `">`
	if !strings.Contains(card, "started "+stamp) {
		t.Errorf("the running card does not say when it started: %s", card)
	}
	if n := strings.Count(between(page, `<main id="main" tabindex="-1">`, "</main>"), `datetime="`+at.UTC().Format(time.RFC3339)+`"`); n != 2 {
		t.Errorf("the card and the history row show %d times the instant, want both", n)
	}
}

func TestTxnWording(t *testing.T) {
	for _, c := range []struct {
		done, run, q, fail, canc int
		want                     string
		tone                     ui.Tone
	}{
		{5, 3, 3, 1, 0, "Running", ui.ToneAccent},
		{6, 0, 0, 0, 0, "Succeeded", ui.ToneOK},
		{30, 0, 0, 1, 0, "30 succeeded · 1 failed", ui.ToneDanger}, // a failure is never green
		{0, 0, 0, 0, 4, "Cancelled", ui.ToneNeutral},
		{0, 0, 0, 2, 0, "Failed", ui.ToneDanger},
		{2, 0, 0, 0, 1, "2 succeeded · 1 cancelled", ui.ToneNeutral},
	} {
		got, tone := txResult(c.done, c.run, c.q, c.fail, c.canc)
		if got != c.want || tone != c.tone {
			t.Errorf("txResult%v = %q %s, want %q %s", c, got, tone, c.want, c.tone)
		}
	}
	for f, want := range map[model.ChipFamily]string{model.ChipESP8266: "ESP8266", model.ChipESP32: "ESP32", model.ChipESP32C3: "ESP32-C3"} {
		if got := chipName(f); got != want {
			t.Errorf("chipName(%s) = %q", f, got)
		}
	}
	// 19 devices, 3 at a time: 7 rounds of a minute
	if got := updateEstimate(19, 3); got != "7 min" {
		t.Errorf("updateEstimate = %q", got)
	}
	if got := policySettings("TelePeriod 300\nPowerOnState 0\nTelePeriod 60"); got != "TelePeriod, PowerOnState" {
		t.Errorf("policySettings = %q", got)
	}
	if l, _ := jobBadge(model.Job{State: model.JobUpgradeIssued, CancelRequested: true}); l != "Cancelling" {
		t.Errorf("a pending cancel reads %q", l)
	}
}

// Why: an "Apply GPIO template" transaction (#327) stops at the first failure and is never re-run, so
// its page must show for each device how far it got (a device whose Verify failed has been sent the
// command; a stopped one has been sent nothing), word the counts as applied/failed/stopped, offer
// "Check again…" instead of "Retry failed", and refuse the retry route.
func TestTemplateTransactionShowsStepsStopAndCheckAgain(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	cmd := `Template {"NAME":"Gosund SP111","GPIO":[1],"FLAG":0,"BASE":45}` + "\nhave a|0|1\nwant b|0|1"
	j.jobs = []model.Job{
		{ID: 1, BatchID: 9, DeviceID: 1, Kind: model.KindTemplate, Commands: cmd, State: model.JobSucceeded, CreatedBy: "adam", CreatedAt: now},
		{ID: 2, BatchID: 9, DeviceID: 2, Kind: model.KindTemplate, Commands: cmd, State: model.JobFailed, LastError: "the device did not answer in time", CreatedAt: now},
		{ID: 3, BatchID: 9, DeviceID: 3, Kind: model.KindTemplate, Commands: cmd, State: model.JobCancelled, LastError: "Nothing was sent: the transaction stopped after job 2 failed", CreatedAt: now},
	}
	e.bk.list = []model.Backup{{ID: 5, DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: now.Add(time.Second)}}
	e.aud.Record(t.Context(), model.AuditEvent{Action: "policy.template.start", Target: "transaction:9", Detail: `{"group":"esp8266 Gosund SP111","reference":1,"how":"chosen"}`})
	_, body := e.do(t, "GET", "/transactions/9", "admin", nil)
	for _, want := range []string{"Gosund SP111, reference kitchen (chosen) · 3 devices, one at a time", "<h1>Apply GPIO template</h1>", "started from Policy by adam on ", "<b>1</b> applied", "<b>1</b> stopped", "Check again…", ">Applied<", ">Not started<",
		"Nothing was sent to this device", "Its backup from this run can be restored", `Template {&#34;NAME&#34;:&#34;Gosund SP111&#34;,…}`, "1 applied · 1 failed · 1 stopped"} {
		if !strings.Contains(body, want) {
			t.Errorf("the template page lacks %q", want)
		}
	}
	if strings.Contains(body, "Retry failed") {
		t.Error("a template transaction is checked again, not retried")
	}
	// "Check again…" is a POST form (the preview reads devices live, so never a link) to the preview of the
	// same group and reference for the devices of the transaction
	for _, want := range []string{`method="post" action="/tf/policy/templates/preview"`, `name="csrf" value="tok"`, `name="family" value="esp8266"`, `name="name" value="Gosund SP111"`,
		`name="ref" value="1"`, `name="how" value="chosen"`, `name="pick" value="1"`, `name="pick" value="2"`, `name="pick" value="3"`, ">Check again…</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("Check again lacks %q", want)
		}
	}
	// the device that was changed links the backup taken before the change: the restore path
	if !strings.Contains(body, `<a href="/tf/devices/1/backups">backup <time`) {
		t.Error("the backup step does not link the backup taken before the change")
	}
	r, _ := e.do(t, "GET", "/transactions/9/retry", "admin", nil)
	if r.StatusCode != 409 {
		t.Errorf("retry of a template transaction: %d, want 409", r.StatusCode)
	}
}

// Why: operators are read-only for GPIO templates (#327), and a transaction of a kind this build does
// not know must not be open to them either (default-deny). Every route that cancels or re-runs it
// decides on the role first, whatever the kind-specific branches do afterwards; an update (the
// original operator case) stays open.
func TestCancelAndRetryOfTemplateAndUnknownKindsAreAdminOnly(t *testing.T) {
	for _, kind := range []model.JobKind{model.KindTemplate, "mystery"} {
		t.Run(string(kind), func(t *testing.T) {
			e, o, j, _ := setupOTA(t)
			j.jobs = []model.Job{{ID: 31, BatchID: 9, DeviceID: 1, Kind: kind, Commands: "Template {}", State: model.JobApplying, CreatedBy: "adam", CreatedAt: time.Now()}}
			routes := []struct{ method, path string }{
				{"GET", "/transactions/9/cancel"}, {"POST", "/transactions/9/cancel"},
				{"GET", "/jobs/31/cancel"}, {"POST", "/jobs/31/cancel"},
				{"GET", "/transactions/9/retry"}, {"POST", "/transactions/9/retry"},
			}
			for _, rt := range routes {
				var form url.Values
				if rt.method == "POST" {
					form = url.Values{"csrf": {"tok"}}
				}
				if r, _ := e.do(t, rt.method, rt.path, "operator", form); r.StatusCode != 403 {
					t.Errorf("operator %s %s: %d, want 403", rt.method, rt.path, r.StatusCode)
				}
			}
			if len(o.cancelled) != 0 || len(o.cancelledBatches) != 0 {
				t.Fatalf("an operator cancelled something: %v %v", o.cancelled, o.cancelledBatches)
			}
			for _, rt := range routes {
				var form url.Values
				if rt.method == "POST" {
					form = url.Values{"csrf": {"tok"}}
				}
				if r, _ := e.do(t, rt.method, rt.path, "admin", form); r.StatusCode == 403 {
					t.Errorf("admin %s %s: refused", rt.method, rt.path)
				}
			}
			if kind == model.KindTemplate {
				if r, _ := e.do(t, "GET", "/transactions/9/retry", "admin", nil); r.StatusCode != 409 {
					t.Errorf("admin retry of a template transaction: %d, want 409 (checked again, never re-run)", r.StatusCode)
				}
			}
		})
	}
	e, _, j, _ := setupOTA(t)
	j.jobs = []model.Job{{ID: 32, BatchID: 10, DeviceID: 1, State: model.JobAwaitReboot, TargetRelease: "16.1.0", CreatedAt: time.Now()}}
	if r, _ := e.do(t, "POST", "/transactions/10/cancel", "operator", url.Values{"csrf": {"tok"}}); r.StatusCode == 403 {
		t.Error("an operator may still cancel a firmware update")
	}
}

// Why: if the engine refuses a retry because the transaction is a GPIO template one (which is never
// replayed), the person gets the pointer to "Check again…", not a 500 page.
func TestRetryRefusedByTheEngineAsNotRetryableSaysCheckAgain(t *testing.T) {
	e, o, j, _ := setupOTA(t)
	j.jobs = []model.Job{{ID: 40, BatchID: 11, DeviceID: 1, State: model.JobFailed, CreatedAt: time.Now()}}
	o.retryErr = ota.ErrNotRetryable
	r, body := e.do(t, "POST", "/transactions/11/retry", "admin", url.Values{"csrf": {"tok"}})
	if r.StatusCode != 409 || !strings.Contains(body, "Check again") {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
}

// Why (#947): after Make compliant each value is read back. The card says per value whether the device reports it
// ("Verified") or keeps another one, with the device's answer, and calls that drift; a job that only left a line
// out on purpose never claims that line as verified.
func TestTheMakeCompliantCardMarksEachValue(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindPolicy, Commands: "TelePeriod 300\nPowerOnState 0\nSysLog 2", State: model.JobSucceeded, CreatedBy: "adam", CreatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, Kind: model.KindPolicy, Commands: "TelePeriod 300\nMqttHost new.example", State: model.JobSucceeded, CreatedAt: now},
	}
	j.events = map[model.JobID][]model.JobEvent{
		1: {{JobID: 1, At: now, From: model.JobVerify, To: model.JobSucceeded, Event: "done",
			Detail: `{"read_back":[{"key":"TelePeriod","state":"verified"},{"key":"PowerOnState","state":"differs","have":"3"},{"key":"SysLog","state":"differs","hidden":true}]}`}},
		2: {{JobID: 2, At: now, From: model.JobApplying, To: model.JobVerify, Event: "verify", Detail: `{"note":"applied 1; skipped MqttHost","skipped":["MqttHost new.example"]}`},
			{JobID: 2, At: now, From: model.JobVerify, To: model.JobSucceeded, Event: "done", Detail: "applied 1; skipped MqttHost"}},
	}
	_, page := e.do(t, "GET", "/transactions/7", "admin", nil)
	body := between(page, `<main id="main" tabindex="-1">`, "</main>")
	card1 := between(body, `aria-label="kitchen"`, "</section>")
	card2 := between(body, `aria-label="attic"`, "</section>")
	if card1 == "" || card2 == "" {
		t.Fatalf("cards not found: %s", body)
	}
	for _, want := range []string{"TelePeriod 300</span><span class=\"bdg t-ok\">Verified<", "PowerOnState 0</span><span class=\"bdg t-warn\">Differs<",
		"device has <code>3</code>", "SysLog ***", "2 values differ from the plan", "upd-dot t-warn"} {
		if !strings.Contains(card1, want) {
			t.Errorf("the card with drift lacks %q: %s", want, card1)
		}
	}
	if strings.Contains(card1, "SysLog 2") || strings.Contains(card1, "read_back") {
		t.Errorf("a hidden value or the raw detail reached the card: %s", card1)
	}
	if !strings.Contains(card2, ">Not sent<") || strings.Count(card2, ">Verified<") != 1 || strings.Contains(card2, "differ") {
		t.Errorf("the line left out must say so, the other is verified: %s", card2)
	}
}

// Why (#947, #809): a secret is never read back, so a Make compliant job without drift keeps only its plain note,
// with no check for its MqttUser line. The card must say the secret was set, never "Verified": nothing confirmed it.
func TestAMakeCompliantSecretLineSaysSetNotVerified(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	now := time.Now()
	j.jobs = []model.Job{{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindPolicy, Commands: "MqttUser bob\nTelePeriod 300", State: model.JobSucceeded, CreatedBy: "adam", CreatedAt: now}}
	j.events = map[model.JobID][]model.JobEvent{1: {{JobID: 1, At: now, From: model.JobVerify, To: model.JobSucceeded, Event: "done", Detail: "applied 2"}}}
	_, page := e.do(t, "GET", "/transactions/7", "admin", nil)
	card := between(between(page, `<main id="main" tabindex="-1">`, "</main>"), `aria-label="kitchen"`, "</section>")
	if card == "" {
		t.Fatalf("card not found: %s", page)
	}
	if !strings.Contains(card, `<span class="bdg t-neutral">Set<`) || !strings.Contains(card, "secret, not read back") || strings.Count(card, ">Verified<") != 1 {
		t.Errorf("the secret line must say Set, the other Verified: %s", card)
	}
	if strings.Contains(card, "bob") {
		t.Errorf("the secret reached the card: %s", card)
	}
}

// Why (#947): the done event of a job with drift holds JSON for the card; the job's log must say what it means and
// never show the JSON. A plain note (every job before #947, and jobs without drift) still reads as before.
func TestAPlainTextDoneDetailStillShowsItsNote(t *testing.T) {
	j := model.Job{Kind: model.KindPolicy}
	plain := model.JobEvent{Event: "done", To: model.JobSucceeded, Detail: "applied 1; skipped MqttHost: reached over MQTT only (use the console)"}
	if got := eventText(plain, j, nil, false); got != "Done applied 1; skipped MqttHost: reached over MQTT only (use the console)" {
		t.Errorf("plain done detail reads %q", got)
	}
	drift := model.JobEvent{Event: "done", To: model.JobSucceeded, Detail: `{"note":"applied 1","read_back":[{"key":"PowerOnState","state":"differs","have":"3"}]}`}
	got := eventText(drift, j, nil, false)
	if got != "Done: 1 value differs from the plan (policy drift). applied 1" || strings.Contains(got, "{") {
		t.Errorf("drift done detail reads %q", got)
	}
}

// Why (#992): the list holds every bulk transaction (backups, commands, Make compliant, updates), so
// its heading must not say "Update transactions". The page filtered to one device keeps its own title.
func TestActivityPageIsTitledActivityNotUpdateTransactions(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/transactions", "operator", nil)
	if !strings.Contains(body, "<h1>Activity</h1>") || strings.Contains(body, "Update transactions") {
		t.Errorf("the list heading is not exactly Activity: %s", between(body, "<h1>", "</h1>"))
	}
	_, body = e.do(t, "GET", "/transactions?device=1", "operator", nil)
	if !strings.Contains(body, "<h1>Activity of ") {
		t.Errorf("the device-filtered list lost its title: %s", between(body, "<h1>", "</h1>"))
	}
}

// txHistoryRow is the row of one transaction in the History table of /transactions: the <tr> whose
// first cell links to it. The Scheduled section above also links ids, so a page-wide search would
// find the wrong row.
func txHistoryRow(t *testing.T, body, id string) string {
	t.Helper()
	table := between(body, `<table class="upd-htab"`, `</table>`)
	for _, tr := range strings.Split(table, "<tr>") {
		if strings.Contains(tr, `>`+id+`</a>`) {
			return tr
		}
	}
	t.Fatalf("no row of %s in the history table: %s", id, table)
	return ""
}

// Why (#1094, A4-022): the History was a list of whole-row links, each its own grid, so on a phone the result
// badge started where that row's own text ended and sat at another x on every row. A table gives the result a
// column of its own; a screen reader reads it as a table with a name, column heads and the transaction as the
// head of its row, and the id is the one link of the row (no link around a table row).
func TestTransactionsHistoryIsATableWithTheResultInItsOwnColumn(t *testing.T) {
	e, _, jobs, _ := setupOTAAt(t, fixedClock{fri})
	ran := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)
	j6 := schedJob(32, 6, 3, model.JobSucceeded, ran)
	j6.UpdatedAt = ran.Add(10 * time.Second)
	j5 := schedJob(33, 5, 3, model.JobFailed, ran.Add(-24*time.Hour))
	j5.UpdatedAt = ran.Add(-24*time.Hour + time.Minute)
	jobs.jobs = []model.Job{j6, j5}
	_, body := e.do(t, "GET", "/transactions", "operator", nil)
	table := between(body, `<table class="upd-htab"`, `</table>`)
	if table == "" {
		t.Fatalf("the History is no table: %s", plain(body))
	}
	if !strings.Contains(table, `<caption class="sr-only">Job history</caption>`) {
		t.Errorf("the table has no name for a screen reader (the heading above it is not its caption): %s", table)
	}
	for _, h := range []string{"ID", "What", "Devices", "Result", "Started by"} {
		if !strings.Contains(table, `<th scope="col">`+h+`</th>`) {
			t.Errorf("column head %q is no th scope=col: %s", h, table)
		}
	}
	if strings.Contains(body, `class="upd-hrow"`) {
		t.Errorf("a History row is still a whole-row link (a.upd-hrow)")
	}
	for _, id := range []string{"TX-0006", "TX-0005"} {
		row := txHistoryRow(t, body, id)
		if !strings.Contains(row, `<th scope="row"><a class="upd-hid" href="/tf/transactions/`) {
			t.Errorf("%s: the id is not the row head with the link: %s", id, row)
		}
		if n := strings.Count(row, "<a "); n != 1 {
			t.Errorf("%s: %d links in the row, want the id only: %s", id, n, row)
		}
		if !strings.Contains(between(row, `data-label="Result">`, `</td>`), `class="bdg t-`) {
			t.Errorf("%s: the result badge is not in the cell labelled Result: %s", id, row)
		}
	}
}
