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
	status := regexp.MustCompile(`<div id="txn-live" class="sr-only" role="status" aria-atomic="true">([^<]*)</div>`)

	j.jobs = policyJobs(model.JobApplying)
	_, body := e.do(t, "GET", "/transactions/7", "admin", nil)
	acts := sliceBetween(body, `<div class="pghead-acts">`, `</div>`)
	if strings.Contains(acts, "btn-primary") {
		t.Errorf("a running job has no primary button: %s", acts)
	}
	if !strings.Contains(acts, `class="btn btn-danger-link"`) || !strings.Contains(acts, ">Cancel remaining…<") {
		t.Errorf("Cancel remaining is a danger link while the job runs: %s", acts)
	}
	if !strings.Contains(acts, ">Back to policy<") {
		t.Errorf("the way back stays: %s", acts)
	}
	if m := status.FindStringSubmatch(body); m == nil || m[1] != "Changing 2 devices · 1 done" {
		t.Errorf("the running status line, got %v", m)
	}
	if txn := between(body, `<div id="txn"`, "</main>"); strings.Contains(txn, `role="status"`) || !strings.Contains(txn, `<div class="upd-counts">`) || !strings.Contains(txn, `<p class="pghead-sub">Changing 2 devices · 1 done</p>`) {
		t.Errorf("the live region stands outside what a refresh swaps (#1076): the status line and the counts in the body are plain text")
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

	// an update batch keeps its look: a plain Cancel remaining, no policy status line; its live region says the counts
	j.jobs = []model.Job{{ID: 3, BatchID: 8, DeviceID: 1, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: now}}
	_, body = e.do(t, "GET", "/transactions/8", "admin", nil)
	if m := status.FindStringSubmatch(body); m == nil || m[1] != "0 of 1 done" || strings.Contains(body, `<p class="pghead-sub">Changing`) {
		t.Errorf("an update batch's live region, got %v", m)
	}
	if strings.Contains(body, "btn-danger-link") || !strings.Contains(body, `<div class="upd-counts">`) || !strings.Contains(sliceBetween(body, `<div class="pghead-acts">`, `</div>`), `class="btn"`) {
		t.Errorf("an update batch is unchanged: %s", sliceBetween(body, `<div class="pghead-acts">`, `</div>`))
	}
}

// Why (#1147): the history is one row per transaction that has ended, newest first, with what it did and how it
// ended; a running one is its card on top and nothing else. Shown in both, "History" held a job that was not history
// and the same transaction looked two ways (a card with progress, a row with a badge).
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
	card, hist := strings.Index(body, `class="txn-card"`), strings.Index(body, `id="hist-h"`)
	if card < 0 || hist < 0 || card > hist {
		t.Fatalf("want the running card above the history: %s", body)
	}
	if n := strings.Count(body, ">TX-0005<"); n != 1 || strings.Contains(body[hist:], ">TX-0005<") {
		t.Errorf("the running transaction is listed %d times, and not in the history: %s", n, body[hist:])
	}
	if !strings.Contains(body[hist:], ">TX-0004<") || !strings.Contains(body, "1 of 2 done") || !strings.Contains(body, ">Update to Tasmota 16.1.0<") {
		t.Errorf("the card or the history row lacks its facts: %s", body)
	}
}

// Why (#1147): a page with running jobs only has no history, and must not read "No jobs yet" while the cards above
// stand; and with nothing at all the page head's New update is the only one (the empty card repeated it).
func TestTransactionsListWithOnlyRunningJobsAndTheEmptyState(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	j.jobs = []model.Job{{ID: 3, BatchID: 5, DeviceID: 2, State: model.JobQueued, TargetRelease: "16.1.0", CreatedAt: time.Now()}}
	_, page := e.do(t, "GET", "/transactions", "operator", nil)
	body := between(page, `<main id="main" tabindex="-1">`, "</main>")
	if strings.Contains(body, "No jobs yet") || strings.Contains(body, `id="hist-h"`) || !strings.Contains(body, `class="txn-card"`) {
		t.Errorf("a page with a running job and no history: %s", body)
	}
	j.jobs = nil
	_, page = e.do(t, "GET", "/transactions", "operator", nil)
	body = between(page, `<main id="main" tabindex="-1">`, "</main>")
	if !strings.Contains(body, "No jobs yet") || strings.Count(body, ">New update<") != 1 {
		t.Errorf("the empty page has %d New update buttons, want the page head's only: %s", strings.Count(body, ">New update<"), body)
	}
}

// Why (#1199): the running card says when the transaction started. The history no longer holds a running transaction
// (#1147), so the card is the one place for that instant.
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
	if n := strings.Count(between(page, `<main id="main" tabindex="-1">`, "</main>"), `datetime="`+at.UTC().Format(time.RFC3339)+`"`); n != 1 {
		t.Errorf("the instant is shown %d times, want once on the card", n)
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
	for _, want := range []string{"Gosund SP111, reference kitchen (chosen) · 3 devices, one at a time", "<h1>Apply GPIO template</h1>", "started from GPIO templates by adam on ", "<b>1</b> applied", "<b>1</b> stopped", "Check again…", ">Applied<", ">Not started<",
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
	for _, want := range []string{`method="post" action="/tf/devices/templates/preview"`, `name="csrf" value="tok"`, `name="family" value="esp8266"`, `name="name" value="Gosund SP111"`,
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

// failedTxn is a transaction of three devices of which the second failed with a reason the engine stored twice: on the
// job and on the ending event (ota/engine.go apply: a terminal row always carries the reason).
func failedTxn(j *fakeJobs, reason string) {
	now := time.Now()
	j.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, State: model.JobFailed, TargetRelease: "16.1.0", LastError: reason, CreatedAt: now, UpdatedAt: now},
		{ID: 3, BatchID: 7, DeviceID: 3, State: model.JobFailed, TargetRelease: "16.1.0", LastError: "another reason", CreatedAt: now, UpdatedAt: now},
	}
	j.events = map[model.JobID][]model.JobEvent{
		2: {
			{JobID: 2, At: now, From: model.JobQueued, To: model.JobPreflight, Event: "start"},
			{JobID: 2, At: now.Add(time.Minute), From: model.JobAwaitReboot, To: model.JobFailed, Event: "timeout", Detail: reason},
		},
	}
}

// logTexts are the texts of the log lines of the page, in order.
func logTexts(body string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<span class="upd-log-t">(.*?)</span></span>`).FindAllStringSubmatch(between(body, `id="log-lines"`, "</section>"), -1) {
		out = append(out, m[1])
	}
	return out
}

// Why (#1147): why a device failed was only in a log the person had to open, and the log said it twice (the ending
// event stores the reason, and the page appended the job's error again: "Timeout device did not come back", then
// "Error: device did not come back"). The row of a failed device shows the reason, and the log opens with it, once.
func TestFailedDeviceRowShowsItsErrorAndTheLogOpensWithItOnce(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	_, body := e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	row := between(body, `id="job-2"`, "</div>")
	if !strings.Contains(row, `<span class="upd-row-err">device did not come back</span>`) {
		t.Errorf("the failed row does not say why: %s", row)
	}
	if strings.Contains(between(body, `id="job-1"`, "</div>"), "upd-row-err") {
		t.Errorf("a device that succeeded shows an error line")
	}
	lines := logTexts(body)
	if len(lines) != 2 || lines[0] != "Error: device did not come back" || !strings.HasPrefix(lines[1], "Start:") {
		t.Errorf("the log opens with the error, once, then what happened: %q", lines)
	}
	if n := strings.Count(between(body, `id="log-lines"`, "</section>"), "device did not come back"); n != 1 {
		t.Errorf("the reason stands %d times in the log, want once", n)
	}
	// the line is dropped for what the event stored, not for how it reads: an ending event with another detail stays
	failedTxn(j, "device did not come back")
	j.events[2][1].Detail = "the device said something else"
	_, body = e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	if lines := logTexts(body); len(lines) != 3 || lines[0] != "Error: device did not come back" {
		t.Errorf("an event that says something else is not a duplicate: %q", lines)
	}
	// most failure paths store the error as withErr(reason, err) = "reason: err" and the ending event's detail as err
	failedTxn(j, "preflight failed: HTTP 401")
	j.events[2][1].Event, j.events[2][1].Detail = "command_failed", "HTTP 401"
	_, body = e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	if lines := logTexts(body); len(lines) != 2 || lines[0] != "Error: preflight failed: HTTP 401" || !strings.HasPrefix(lines[1], "Start:") {
		t.Errorf("the reason stands twice when the ending event holds only the tail of the error: %q", lines)
	}
}

// Why (#1147): the error is the reason a device FAILED. A device cancelled during a retry still carries the error of the
// try before in LastError; the row must not show it in red as if it were why the person's stop ended it, and its log
// opens with what happened, the old error stays at the end where it happened.
func TestCancelledDeviceDoesNotShowItsOldErrorAsTheReason(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	j.jobs[1].State = model.JobCancelled
	j.events[2][1] = model.JobEvent{JobID: 2, At: time.Now(), From: model.JobPreflight, To: model.JobCancelled, Event: "cancel", Detail: "Cancelled by admin"}
	_, body := e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	if strings.Contains(between(body, `id="job-2"`, "</div>"), "upd-row-err") {
		t.Errorf("a cancelled device shows an old error as its reason")
	}
	if lines := logTexts(body); len(lines) == 0 || strings.HasPrefix(lines[0], "Error:") {
		t.Errorf("the log of a cancelled device opens with an old error: %q", lines)
	}
}

// Why (#1147): a job that is still running keeps its error where it happened (at the end of its log): only a job that
// has ended repeats its reason on the ending event, and the log of a running job must not start with an old error.
func TestRunningDevicesErrorStaysAtTheEndOfItsLog(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "x")
	j.jobs[1].State, j.jobs[1].LastError = model.JobAwaitReboot, "device busy again"
	j.events[2] = j.events[2][:1] // it has not ended: no ending event
	_, body := e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	lines := logTexts(body)
	if len(lines) != 2 || lines[1] != "Error: device busy again" || strings.Contains(between(body, `id="job-2"`, "</div>"), "upd-row-err") {
		t.Errorf("a running device's error: %q", lines)
	}
}

// Why (#1147): a refusal of a scheduled start is worded once, for the row and the log alike, so the two never differ.
func TestScheduledRefusalIsWordedTheSameOnTheRowAndInTheLog(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "the device was not free for the whole window")
	_, body := e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	want := "Device was busy for the whole window"
	if !strings.Contains(between(body, `id="job-2"`, "</div>"), `<span class="upd-row-err">`+want+`</span>`) || logTexts(body)[0] != "Error: "+want {
		t.Errorf("the row and the log word the refusal differently: %q", logTexts(body))
	}
}

// Why (#1147): "1 failed" is the way to the failed device: it links to the first failed row (the page opens on it).
func TestFailedCountLinksTheFirstFailedRow(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	_, body := e.do(t, "GET", "/transactions/7?job=1", "operator", nil)
	sum := between(body, `id="batch-summary"`, "</section>")
	if !strings.Contains(sum, `<a class="upd-failed" href="/tf/transactions/7?job=2"><b class="upd-bad">2</b> failed</a>`) {
		t.Errorf("the failed count does not link the first failed row: %s", sum)
	}
	j.jobs = j.jobs[:1]
	_, body = e.do(t, "GET", "/transactions/7", "operator", nil)
	if strings.Contains(between(body, `id="batch-summary"`, "</section>"), "upd-failed") {
		t.Errorf("nothing failed, nothing to link")
	}
}

// Why (#1243): a row is a container with two links and no link inside a link (invalid HTML, and two things to press):
// the stretched selection link opens the log, the device's name opens the device. A device that is gone has no page,
// so its name is no link.
func TestRowHasASelectionLinkAndTheDeviceLinkWithoutNesting(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	j.jobs = append(j.jobs, model.Job{ID: 4, BatchID: 7, DeviceID: 99, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: time.Now()})
	_, body := e.do(t, "GET", "/transactions/7?job=2", "operator", nil)
	rows := regexp.MustCompile(`(?s)<div class="upd-row"[^>]*>(.*?)</div>`).FindAllStringSubmatch(body, -1)
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4: %s", len(rows), body)
	}
	for _, r := range rows {
		if n := strings.Count(r[1], "<a "); n < 1 || n > 2 || regexp.MustCompile(`(?s)<a [^>]*>[^<]*<a `).MatchString(r[1]) {
			t.Errorf("a row has %d links, or a link inside a link: %s", n, r[1])
		}
	}
	if !strings.Contains(rows[0][1], `<a class="upd-row-pick" href="/tf/transactions/7?job=1" aria-label="Log of kitchen"></a>`) || !strings.Contains(rows[0][1], `<a class="upd-row-dev" href="/tf/devices/1">kitchen</a>`) {
		t.Errorf("the row lacks its selection link or the link to the device: %s", rows[0][1])
	}
	if !strings.Contains(rows[1][0], `aria-current="true"`) || !strings.Contains(rows[1][1], `upd-row-pick" href="/tf/transactions/7?job=2" aria-label="Log of`) || !strings.Contains(between(rows[1][1], "upd-row-pick", ">"), `aria-current="true"`) {
		t.Errorf("the selected row does not say it is current on the focusable link, where a screen reader reads it: %s", rows[1][0])
	}
	if strings.Contains(rows[0][1], "aria-current") {
		t.Errorf("a row that is not selected says it is current")
	}
	if strings.Contains(rows[3][1], "upd-row-dev") || !strings.Contains(rows[3][1], "upd-row-pick") {
		t.Errorf("a device that is gone is a link to a page that is not there: %s", rows[3][1])
	}
}

// Why (#1147): on a phone the log of the selected device opens directly under its row, and the document says so (the
// order a screen reader and the Tab key follow): the rows down to the selected one, its log, the rest.
func TestLogStandsUnderTheSelectedRow(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	for _, c := range []struct{ job, before, after string }{
		{"1", `id="job-1"`, `id="job-2"`},
		{"2", `id="job-2"`, `id="job-3"`},
		{"3", `id="job-3"`, `id="txn-rows-b"`},
	} {
		_, body := e.do(t, "GET", "/transactions/7?job="+c.job, "operator", nil)
		row, log, rest := strings.Index(body, c.before), strings.Index(body, `id="log-lines"`), strings.Index(body, c.after)
		if row < 0 || log < row || rest < log {
			t.Errorf("job %s: row %d, log %d, next %d: the log is not directly under its row", c.job, row, log, rest)
		}
	}
}

// Why (#1076): the live region says the counts in words and is one element outside everything a refresh swaps, so a
// screen reader hears a change of the counts and nothing else; the answer of the refresh carries the same sentence.
func TestLiveRegionIsOneStatusLineOutsideTheSwappedBody(t *testing.T) {
	e, _, j, _ := setupOTA(t)
	failedTxn(j, "device did not come back")
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	live := `<div id="txn-live" class="sr-only" role="status" aria-atomic="true">1 of 3 done, 2 failed</div>`
	if !strings.Contains(body, live) || strings.Index(body, live) > strings.Index(body, `<div id="txn"`) {
		t.Errorf("the live region is not the counts sentence before #txn: %s", between(body, `id="txn-live"`, "</div>"))
	}
	if txn := between(body, `<div id="txn"`, "</main>"); strings.Contains(txn, `role="status"`) || strings.Contains(txn, "aria-live") {
		t.Errorf("a live region inside the swapped body is rebuilt on every refresh and read again")
	}
	_, live2 := e.do(t, "GET", "/transactions/7/live?job=3", "operator", nil)
	if !strings.Contains(live2, live) || !strings.Contains(live2, `id="txn-top"`) || !strings.Contains(live2, `id="log-lines"`) {
		t.Errorf("the refresh does not answer with the live region and the parts: %s", live2)
	}
}

// Why (#1076): the sentence follows the counts and says nothing about what is not a count (a progress bar, a step);
// the same counts give the same sentence, so a refresh that changes none changes nothing for a screen reader.
func TestTxnLiveText(t *testing.T) {
	for _, c := range []struct {
		p    txnPage
		want string
	}{
		{txnPage{Total: 18, Done: 4, Failed: 1}, "4 of 18 done, 1 failed"},
		{txnPage{Total: 3, Done: 3}, "3 of 3 done"},
		{txnPage{Total: 3, Done: 1, Canceled: 2}, "1 of 3 done, 2 cancelled"},
		{txnPage{Total: 3, Done: 2, Failed: 1, Template: true}, "2 of 3 applied, 1 failed"},
		{txnPage{Total: 3, Done: 3, Template: true}, "3 of 3 applied"},
		{txnPage{Total: 3, Done: 1, Canceled: 2, Template: true}, "1 of 3 applied, 2 cancelled"},
		{txnPage{Total: 5, Done: 2, Failed: 1, Canceled: 2, Template: true}, "2 of 5 applied, 1 failed, 2 cancelled"},
		{txnPage{Total: 2, NeverRan: true}, "2 devices cancelled"},
		{txnPage{Total: 1, NeverRan: true}, "1 device cancelled"},
		{txnPage{Total: 1, Sched: &txnSched{Kind: "notstarted"}}, "1 device not started"},
		{txnPage{Total: 4, Sched: &txnSched{Kind: "notstarted"}}, "4 devices not started"},
		{txnPage{Total: 5, Done: 2, Failed: 1, Canceled: 2}, "2 of 5 done, 1 failed, 2 cancelled"},
		{txnPage{Total: 2, Waiting: true}, "Waiting for the planned start"},
		{txnPage{Policy: true, Status: "Changing 2 devices · 1 done"}, "Changing 2 devices · 1 done"},
	} {
		if got := txnLiveText(c.p); got != c.want {
			t.Errorf("txnLiveText(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
}

// Why (#1147): the dialog asks what is cancelled, the devices that have not finished, not the transaction (the ones that
// are done or failed stay as they are); the trigger has its dots, the verb in the dialog does not. The page without
// JavaScript has one heading with the question.
func TestCancelRemainingSaysWhatIsCancelled(t *testing.T) {
	e, _, _, _ := setupOTA(t)
	_, body := e.do(t, "GET", "/transactions/7", "operator", nil)
	opener := tagOf(t, body, `data-dlg-title="Cancel the remaining devices?"`)
	if !strings.Contains(opener, `data-dlg-verb="Cancel remaining"`) || !strings.Contains(body, ">Cancel remaining…</a>") {
		t.Errorf("the opener's words: %s", opener)
	}
	_, page := e.do(t, "GET", "/transactions/7/cancel", "operator", nil)
	main := between(page, `<main id="main" tabindex="-1">`, "</main>")
	if strings.Count(main, ">Cancel the remaining devices?<") != 1 || strings.Contains(main, "<h2") || strings.Contains(main, "Cancel TX-0007?") {
		t.Errorf("the confirmation page repeats its heading or keeps the old title: %s", main)
	}
}
