package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
)

// resultEnv serves the bulk result page: the engine (OTA, jobs) and the bulk services.
// Devices: 1 kitchen (online), 2 attic (offline).
func resultEnv(t *testing.T, jobs ...model.Job) *env {
	t.Helper()
	return resultEnvWith(t, nil, jobs...)
}

// resultEnvWith is resultEnv with the dependencies changed by mutate (nil changes nothing).
func resultEnvWith(t *testing.T, mutate func(*Deps), jobs ...model.Job) *env {
	t.Helper()
	e := setup(t)
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOffline, LastSeen: time.Now()}
	d := Deps{Guard: fakeGuard{}, Inventory: e.inv, Health: e.health, Backups: e.bk, Prober: e.pr, Audit: e.aud, Recorder: e.aud,
		Hub: e.hub, OTA: &fakeOTA{}, Jobs: &fakeJobs{jobs: jobs}, Batches: fakeBatches{},
		DeviceCmd: &fakeCmd{}, CommandBatch: &fakeBatch{}, BackupBatch: &fakeBackupBatch{}}
	if mutate != nil {
		mutate(&d)
	}
	h, err := Handler(d)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Close()
	e.srv = httptest.NewServer(http.NewServeMux())
	mux := http.NewServeMux()
	mux.Handle("/tf/", httpx.Proxy{BasePath: "/tf"}.Middleware(h))
	e.srv.Config.Handler = mux
	t.Cleanup(e.srv.Close)
	return e
}

// Why: the result page is where a bulk action ends: it counts Succeeded / Failed / Skipped,
// lists every device with its own answer (the skipped ones too, which the transaction does not
// hold), names the state beside the title and offers "Retry failed" to admins. The command
// line is shown only in its redacted form: the stored text may hold a secret.
func TestBulkResultCountsAndListsEveryDevice(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindCommand, Commands: "Rule1 ON x DO Publish a hunter2 ENDON", State: model.JobFailed, CreatedAt: now, UpdatedAt: now},
	)
	resp, body := e.do(t, "GET", "/devices/bulk/result/7?id=2&id=2&id=99&id=1", "admin", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for _, want := range []string{
		"Command finished", ">Failed<", "› Rule1 ***", "Retry failed (1)", `href="/tf/transactions/7/retry"`,
		">kitchen<", ">attic<", "Offline. Not attempted.", `<div class="bk-tile-v">1</div>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(body, "hunter2") {
		t.Error("the raw command must never reach the page")
	}
	if n := strings.Count(body, ">attic<"); n != 1 {
		t.Errorf("a skipped device is listed once, an unknown id not at all: %d", n)
	}
	if strings.Index(body, ">kitchen<") > strings.Index(body, ">attic<") {
		t.Error("a finished result lists what failed before what was skipped (#1339); the posted order is only kept while it runs")
	}
	if strings.Contains(between(body, `<main id="main" tabindex="-1">`, "</main>"), "hx-trigger") { // the status bar outside <main> refreshes itself
		t.Error("a finished result does not reload itself")
	}
}

// Why: a bulk transaction runs in the background; its result page follows it (job events, and a
// timer as a fallback) until every device is done, and names the kind of the action.
func TestBulkResultFollowsARunningTransaction(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 8, DeviceID: 1, Kind: model.KindCommand, Commands: restartCommand, State: model.JobApplying, CreatedAt: now, UpdatedAt: now},
	)
	_, body := e.do(t, "GET", "/devices/bulk/result/8", "admin", nil)
	// a running page does not claim it "took" a time: it has been running that long
	if strings.Contains(body, "took") || !strings.Contains(body, "running for") {
		t.Errorf("running page says took: %s", body)
	}
	for _, want := range []string{"Restart running", ">Running<", `hx-get="/tf/devices/bulk/result/8"`, `hx-select="#bk-result"`} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q: %s", want, body)
		}
	}
	e = resultEnv(t, model.Job{ID: 1, BatchID: 9, DeviceID: 1, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now})
	_, body = e.do(t, "GET", "/devices/bulk/result/9", "admin", nil)
	if !strings.Contains(body, "Backups finished") || !strings.Contains(body, "Succeeded") || strings.Contains(body, "Retry failed") {
		t.Errorf("backup result: %s", body)
	}
}

// Why: only bulk transactions have this page (an update has its own transaction page), and it is
// an admin page like the actions that start them.
func TestBulkResultIsForBulkTransactionsAndAdmins(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobSucceeded, TargetRelease: "16.1.0", CreatedAt: now},
		model.Job{ID: 2, BatchID: 8, DeviceID: 1, Kind: model.KindCommand, Commands: "Status 2", State: model.JobSucceeded, CreatedAt: now},
	)
	if r, _ := e.do(t, "GET", "/devices/bulk/result/7", "admin", nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("an update transaction: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/devices/bulk/result/8", "operator", nil); r.StatusCode != http.StatusForbidden {
		t.Errorf("operator: %d", r.StatusCode)
	}
}

// Why: Enter in a field of the scope form (the backup label) submits with the form's default
// button, the first submit button in tree order. Every row has a "×" submit button; if one of
// them came first, Enter would silently take a device out of the selection instead of running.
func TestBulkScopeDefaultButtonRunsTheAction(t *testing.T) {
	e, _, _ := actionEnv(t)
	for _, kind := range []string{"backup", "restart", "command"} {
		_, body := e.do(t, "POST", "/devices/bulk/"+kind, "admin", bulkForm("id", "1", "id", "2"))
		first := strings.Index(body, `type="submit"`)
		drop := strings.Index(body, `name="drop"`)
		if first < 0 || drop < 0 || first > drop {
			t.Fatalf("%s: the first submit button must not be a row's remove button: %s", kind, body)
		}
		if tag := body[strings.LastIndex(body[:first], "<"):first]; strings.Contains(tag, "name=") {
			t.Errorf("%s: the default button posts no field of its own: %s", kind, tag)
		}
	}
}

// Why: "×" redraws the restart page; the admin's "Devices at a time" must survive it, or the
// restart would run with a parallelism they did not choose.
func TestBulkRestartRedrawKeepsDevicesAtATime(t *testing.T) {
	e, _, _ := actionEnv(t)
	_, body := e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "1", "id", "2", "opts", "1", "parallel", "1", "drop", "2"))
	if !strings.Contains(body, `<option value="1" selected>`) {
		t.Errorf("the chosen parallelism is lost: %s", body)
	}
	_, body = e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "1", "parallel", "7"))
	if !strings.Contains(body, `<option value="3" selected>`) {
		t.Errorf("an invalid value falls back to the default 3: %s", body)
	}
}

// Why (#321): only the result page that follows the person's own send may add to the command
// history; opening the transaction later (bookmark, audit log, reload) must not bump an old command.
func TestBulkResultOffersCommandToHistoryOnlyAfterOwnSend(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindCommand, Commands: "Status 5", State: model.JobFailed, CreatedAt: now, UpdatedAt: now},
	)
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1", "admin", nil)
	if strings.Contains(body, "data-history-add") {
		t.Error("a later visit offered the command to the history")
	}
	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&sent=1", "admin", nil)
	if !strings.Contains(body, `data-history-add="Status 5"`) {
		t.Errorf("the page after the send did not offer the command: %s", body)
	}
}

// Why: a bulk action over many devices ends with a long list; the tiles say how many failed or
// were skipped, and a click on one shows just those devices, so the one failure among 40
// successes is found without scrolling. The counts stay the whole transaction's, a second click
// (or "Show all") shows every device again, and the filter survives the page's own refresh.
func TestBulkResultTilesFilterTheList(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobFailed, CreatedAt: now, UpdatedAt: now},
	)
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&sent=1", "admin", nil)
	for _, want := range []string{
		`href="/tf/devices/bulk/result/7?id=1&amp;id=2&amp;show=failed"`,
		`href="/tf/devices/bulk/result/7?id=1&amp;id=2&amp;show=skipped"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks tile link %q: %s", want, between(body, `class="bk-tiles"`, "</section>"))
		}
	}
	if strings.Contains(body, "show=ok") {
		t.Error("a tile counting 0 devices filters nothing and is no link")
	}

	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&show=failed", "admin", nil)
	list := between(body, `aria-label="Result per device"`, "</section>")
	if !strings.Contains(list, ">kitchen<") || strings.Contains(list, ">attic<") {
		t.Errorf("show=failed lists only the failed device: %s", list)
	}
	if !strings.Contains(body, `<div class="bk-tile-v">1</div>`) || strings.Count(body, `<div class="bk-tile-v">1</div>`) != 2 {
		t.Errorf("the tiles keep counting the whole transaction: %s", between(body, `class="bk-tiles"`, `aria-label="Result per device"`))
	}
	if !strings.Contains(body, `aria-current="true"`) || !strings.Contains(body, `href="/tf/devices/bulk/result/7?id=1&amp;id=2"`) {
		t.Errorf("the active tile is marked and a second click shows all again: %s", between(body, `class="bk-tiles"`, `aria-label="Result per device"`))
	}

	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&show=skipped", "admin", nil)
	list = between(body, `aria-label="Result per device"`, "</section>")
	if strings.Contains(list, ">kitchen<") || !strings.Contains(list, ">attic<") {
		t.Errorf("show=skipped lists only the skipped device: %s", list)
	}

	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&show=ok", "admin", nil)
	if !strings.Contains(body, "No device in this group.") || !strings.Contains(body, "Show all") {
		t.Errorf("an empty group says so and offers the way back: %s", between(body, `aria-label="Result per device"`, "</section>"))
	}
	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&show=bogus", "admin", nil)
	if list = between(body, `aria-label="Result per device"`, "</section>"); !strings.Contains(list, ">kitchen<") || !strings.Contains(list, ">attic<") {
		t.Errorf("an unknown filter shows every device: %s", list)
	}

	run := resultEnv(t, model.Job{ID: 1, BatchID: 8, DeviceID: 1, Kind: model.KindCommand, Commands: restartCommand, State: model.JobApplying, CreatedAt: now, UpdatedAt: now})
	_, body = run.do(t, "GET", "/devices/bulk/result/8?id=1&show=failed", "admin", nil)
	if !strings.Contains(body, `hx-get="/tf/devices/bulk/result/8?id=1&amp;show=failed"`) {
		t.Errorf("the refresh of a running page keeps the filter: %s", body)
	}
}

// Why: the result names the devices, and the next step after a failure is that device's own
// page (its log, its backups, a retry by hand); every listed device that still exists links there.
func TestBulkResultDeviceLinksToItsPage(t *testing.T) {
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now},
	)
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2", "admin", nil)
	list := between(body, `aria-label="Result per device"`, "</section>")
	for _, want := range []string{`href="/tf/devices/1"`, `href="/tf/devices/2"`} {
		if !strings.Contains(list, want) {
			t.Errorf("lacks device link %q: %s", want, list)
		}
	}
}

// Why: a bulk result of 40 devices is longer than the window. The tiles are the page's
// filter; scrolled down to find a row, they were out of sight, and changing the filter meant
// scrolling back up. The tile bar sticks below the sticky header instead, on the page's own
// background so the rows scrolling beneath do not show through.
func TestBulkResultTilesStayInView(t *testing.T) {
	e := resultEnv(t, model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobSucceeded, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1", "admin", nil)
	if !strings.Contains(body, `<div class="bk-tilebar"><div class="bk-tiles">`) {
		t.Errorf("the tiles sit in the sticky tile bar: %s", body)
	}
	raw, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_, rule, ok := strings.Cut(string(raw), "\n.bk-tilebar {")
	if !ok {
		t.Fatal("app.css has no .bk-tilebar rule")
	}
	rule, _, _ = strings.Cut(rule, "}")
	for _, want := range []string{"position: sticky", "top: var(--header-h)", "z-index: var(--z-sticky)", "background: var(--color-bg)"} {
		if !strings.Contains(rule, want) {
			t.Errorf(".bk-tilebar lacks %q: %s", want, rule)
		}
	}
	// The header is 94 px on a wide window (top bar, section tabs, two hairlines) and 56 px on a
	// phone, where both rows give way to the phone bar. The height sits next to the header rules for
	// both widths, so the bar does not stick a gap below the phone header with rows showing through.
	css := string(raw)
	if !strings.Contains(css, "--header-h: calc(52px + 40px + 2 * var(--hair-w));") {
		t.Error("app.css lacks the wide header height --header-h")
	}
	hide := strings.Index(css, "  .tb,\n  .sn {\n    display: none;\n  }")
	if hide < 0 {
		t.Fatal("app.css lacks the phone block that hides .tb and .sn")
	}
	phone := css[strings.LastIndex(css[:hide], "@media (max-width: 44.99rem) {"):]
	phone, _, _ = strings.Cut(phone, "\n}\n")
	if !strings.Contains(phone, "--header-h: 56px;") {
		t.Errorf("the phone block sets no --header-h: %s", phone)
	}
}

// Why: the filter shows the rows of a tile's group, and the tile counts them. Both come from the
// same switch over the job's state, so a renamed label (or a new state) cannot make the list show
// other devices than the tile counted.
func TestBulkResultRowGroupIsSetWithTheCount(t *testing.T) {
	if got := (bulkResultRow{Label: "Succeeded"}).Group; got != "" {
		t.Fatalf("a row built without its group has none, got %q", got)
	}
	now := time.Now()
	e := resultEnv(t,
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobCancelled, CreatedAt: now, UpdatedAt: now},
	)
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2&show=failed", "admin", nil)
	if list := between(body, `aria-label="Result per device"`, "</section>"); !strings.Contains(list, ">kitchen<") || strings.Contains(list, ">attic<") {
		t.Errorf("a cancelled job is in the Failed group, as in its tile: %s", list)
	}
}

// Why (#993): a backup run starts its devices in name order and the jobs are created in that order, but "Back up all
// now" posts the ids in device ID order and "Back up selected" in the list's sort. While the run goes the result
// page must show the order the run started in (the job order), not the posted one, or the page contradicts the run.
// A posted device that got no job (Skipped) follows the started ones. A command batch keeps the posted order: that
// rule is only for backups. Once the run is over the start order says nothing any more and the list follows the
// outcome rule of #1339 (checked here as well, because it replaces this order at that moment).
func TestBackupResultListsDevicesInStartOrderNotPostedOrder(t *testing.T) {
	now := time.Now()
	jobs := func(kind model.JobKind, cmd string, last model.JobState) []model.Job {
		// attic (device 2) was started first, kitchen (device 1) second; the last one is still going while running
		return []model.Job{
			{ID: 1, BatchID: 7, DeviceID: 2, Kind: kind, Commands: cmd, State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now},
			{ID: 2, BatchID: 7, DeviceID: 1, Kind: kind, Commands: cmd, State: last, CreatedAt: now, UpdatedAt: now},
		}
	}
	order := func(rows string, names ...string) []int {
		var at []int
		for _, n := range names {
			at = append(at, strings.Index(rows, ">"+n+"<"))
		}
		return at
	}
	e := resultEnv(t, jobs(model.KindBackup, model.BackupMarker, model.JobApplying)...)
	e.inv.devs[3] = model.Device{ID: 3, Name: "zebra", Address: "10.0.0.3"}
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=3&id=1&id=2", "admin", nil)
	rows := resultList(body)
	if at := order(rows, "attic", "kitchen", "zebra"); at[0] < 0 || at[1] < 0 || at[2] < 0 || at[0] > at[1] || at[1] > at[2] {
		t.Errorf("a running backup lists the started devices in job order, then the skipped one: %v\n%s", at, rows)
	}
	e = resultEnv(t, jobs(model.KindBackup, model.BackupMarker, model.JobSucceeded)...)
	e.inv.devs[3] = model.Device{ID: 3, Name: "zebra", Address: "10.0.0.3"}
	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=3&id=1&id=2", "admin", nil)
	if at := order(resultList(body), "zebra", "attic", "kitchen"); at[0] < 0 || at[1] < 0 || at[2] < 0 || at[0] > at[1] || at[1] > at[2] {
		t.Errorf("a finished backup lists the skipped device first, then the succeeded ones by name: %v", at)
	}

	e = resultEnv(t, jobs(model.KindCommand, "Power1 ON", model.JobApplying)...)
	_, body = e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2", "admin", nil)
	rows = resultList(body)
	if at := order(rows, "attic", "kitchen"); at[0] < 0 || at[1] < 0 || at[1] > at[0] {
		t.Errorf("a running command result keeps the posted order: %v", at)
	}
	if strings.Contains(rows, "bk-devid") {
		t.Error("only a backup run shows the device ID")
	}
}

// Why (#993): to see at a glance that a run went A to Z (and which device is which when names look alike), a
// backup run's result rows and the Backups table show the device ID as a small muted "#N" next to the name. It is
// not part of the name: the link text, the title and the aria-labels stay the bare name (the name is what the
// device reports and what people search for), and the "#N" sits outside the link.
func TestBackupRowsShowTheDeviceIDNextToTheName(t *testing.T) {
	now := time.Now()
	e := resultEnv(t, model.Job{ID: 1, BatchID: 7, DeviceID: 2, Kind: model.KindBackup, Commands: model.BackupMarker, State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now})
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=2", "admin", nil)
	if want := `>attic</a> <span class="muted nowrap bk-devid">#2</span>`; !strings.Contains(body, want) {
		t.Errorf("the result row lacks the muted #N after the name link, want %q in\n%s", want, between(body, `aria-label="Result per device"`, "</section>"))
	}

	fe := fleetEnv(t, fleetFixture(now))
	_, body = fe.do(t, "GET", "/devices/backups?filter=all", "admin", nil)
	devs := cardOf(t, body, "devices")
	for _, want := range []string{
		`title="attic"><span class="bk-nm"><a href="/tf/devices/1">attic</a><span class="muted nowrap bk-devid">#1</span></span></td>`,
		`title="porch"><span class="bk-nm"><a href="/tf/devices/6">porch</a><span class="muted nowrap bk-devid">#6</span></span></td>`,
		`aria-label="Select attic"`, // the checkbox names the device, not its ID
	} {
		if !strings.Contains(devs, want) {
			t.Errorf("the Backups table lacks %q", want)
		}
	}
	if strings.Contains(devs, `title="attic #1"`) || strings.Contains(devs, `aria-label="Select attic #1"`) {
		t.Error("the ID is not part of the name")
	}
}

// Why (#1188): "Back up all now" posts the ids in device ID order, so a scope page that keeps the posted order
// shows a list nobody can scan. Every bulk action's scope page lists the devices by name, case-insensitive and
// umlaut-aware ("Lüftung" under L, not after Z), equal names by address. The order must not depend on the order
// posted, or "Change selection" and back would shuffle the list.
func TestBulkScopeListsDevicesByName(t *testing.T) {
	e, _, _ := actionEnv(t)
	for id, d := range map[model.DeviceID][2]string{
		3: {"Tasmota TV", "10.0.1.3"}, 4: {"lüftung", "10.0.1.4"}, 5: {"Dingtian", "10.0.1.5"},
		6: {"Modbus Lüftung", "10.0.1.6"}, 7: {"Pump", "10.0.1.9"}, 8: {"Pump", "10.0.1.10"},
		9: {"attic fan", "10.0.1.11"}, 10: {"zebra", "10.0.1.12"}, 11: {"Zulu", "10.0.1.13"},
	} {
		e.inv.devs[id] = model.Device{ID: id, Name: d[0], Address: d[1]}
	}
	want := []string{"10.0.1.11", "10.0.1.5", "10.0.1.4", "10.0.1.6", "10.0.1.9", "10.0.1.10", "10.0.1.3", "10.0.1.12", "10.0.1.13"}
	// attic fan, Dingtian, lüftung, Modbus Lüftung, Pump (equal names: by address, numerically, so .9 before .10), Tasmota TV, zebra, Zulu
	for _, kind := range []string{"backup", "restart", "power", "command"} {
		for _, posted := range [][]string{
			{"3", "4", "5", "6", "7", "8", "9", "10", "11"},
			{"11", "10", "9", "8", "7", "6", "5", "4", "3"},
			{"6", "3", "9", "7", "11", "4", "8", "5", "10"},
		} {
			args := []string{"action", "ON"} // only the power page reads it
			for _, id := range posted {
				args = append(args, "id", id)
			}
			_, body := e.do(t, "POST", "/devices/bulk/"+kind, "admin", bulkForm(args...))
			at := -1
			for _, addr := range want {
				i := strings.Index(body, addr)
				if i < 0 || i < at {
					t.Fatalf("%s posted %v: %s at %d must come after the previous device (at %d)", kind, posted, addr, i, at)
				}
				at = i
			}
		}
	}
}

// doneEvents makes every job of jobs report reply as the device's answer, the way the engine stores it (the last
// event of a succeeded command job is "done" with the compacted reply as its detail).
func doneEvents(jobs []model.Job, replies map[model.JobID]string) func(*Deps) {
	return func(d *Deps) {
		ev := map[model.JobID][]model.JobEvent{}
		for _, j := range jobs {
			if r, ok := replies[j.ID]; ok {
				ev[j.ID] = []model.JobEvent{{Event: "done", Detail: r}}
			}
		}
		d.Jobs = &fakeJobs{jobs: jobs, events: ev}
	}
}

// resultList is the device list of a result page, without the header and the tiles.
func resultList(body string) string {
	return between(body, `aria-label="Result per device"`, "</section>")
}

// Why (#1131): a person who sent "Backlog SetOption19 0; TelePeriod 300" could not tell what happened: every row
// said Succeeded next to the device's raw answer, "{}". The row now says what happened in words, and the raw reply
// is one click away, because an expert still wants to see it. The word follows what the command IS (cmdpolicy), not
// the shape of the reply: Restart 1 answers {"Restart":"Restarting"} and still just "Done", and a query's reply
// is the answer the person asked for, so it stays visible instead of hiding behind a button.
func TestBulkCommandResultSaysWhatHappened(t *testing.T) {
	now := time.Now()
	job := func(id model.JobID, cmd string) model.Job {
		return model.Job{ID: id, BatchID: model.BatchID(id), DeviceID: 1, Kind: model.KindCommand, Commands: cmd, State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now}
	}
	jobs := []model.Job{
		job(1, "Backlog SetOption19 0; TelePeriod 300"),
		job(2, "TelePeriod 300"),
		job(3, "Status 2"),
		job(4, "Restart 1"),
		job(5, "Status 0"),
		job(6, "Power1 off"),
		job(7, "Backlog Power1 off; Delay 10; Power1 on"),
		job(8, "Backlog Status 5; Status 11"),
		job(9, "Backlog TelePeriod 60; Power1 on"),
		job(10, "Restart 99"),
		job(11, "Backlog TelePeriod; Status 1"),
	}
	e := resultEnvWith(t, doneEvents(jobs, map[model.JobID]string{
		1: `{}`, 2: `{"TelePeriod":300}`, 3: `{"StatusFWR":{"Version":"15.0.0"}}`,
		4: `{"Restart":"Restarting"}`, 5: `{"Status":{"Module":1},"StatusNET":{"IPAddress":"10.0.0.1"}}`, 6: `{"POWER1":"OFF"}`,
		7: `{"POWER1":"ON"}`, 8: `{"StatusNET":{"IPAddress":"10.0.0.1"}}`,
		9: `{"TelePeriod":60,"POWER1":"ON"}`, 10: `{"Restart":"Restarting"}`, 11: `{"TelePeriod":300,"StatusNET":{"IPAddress":"10.0.0.1"}}`,
	}), jobs...)
	rows := func(batch string) string {
		t.Helper()
		resp, body := e.do(t, "GET", "/devices/bulk/result/"+batch, "admin", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("batch %s: %d %s", batch, resp.StatusCode, body)
		}
		return resultList(body)
	}
	if r := rows("1"); !strings.Contains(r, "Done") || strings.Contains(r, "{}") || strings.Contains(r, "Show reply") {
		t.Errorf("a reply without values reads Done, shows no {} and has nothing to show: %s", r)
	}
	if r := rows("2"); !strings.Contains(r, "Settings changed") || !strings.Contains(r, "Show reply") || !strings.Contains(r, "TelePeriod") {
		t.Errorf("a reply with the values that were set reads Settings changed, the raw reply behind Show reply: %s", r)
	} else if strings.Index(r, "TelePeriod") < strings.Index(r, "Show reply") {
		t.Errorf("the raw reply sits inside the Show reply disclosure, not beside the word: %s", r)
	}
	if r := rows("3"); strings.Contains(r, "Settings changed") || strings.Contains(r, "Show reply") || !strings.Contains(r, "StatusFWR") {
		t.Errorf("a query's reply is the answer: visible, no word: %s", r)
	}
	if r := rows("4"); !strings.Contains(r, "Done") || strings.Contains(r, "Settings changed") {
		t.Errorf("Restart 1 is an action, its reply has a value but nothing was set: %s", r)
	}
	if r := rows("5"); strings.Contains(r, "Settings changed") || !strings.Contains(r, "StatusNET") {
		t.Errorf("Status 0 only reads, whatever class its confirmation gives it: %s", r)
	}
	if r := rows("6"); !strings.Contains(r, "Done") || strings.Contains(r, "Settings changed") {
		t.Errorf("Power1 off is an operator action: %s", r)
	}
	// A Backlog reads like its parts (#1492): cmdpolicy.ChangesSettings looks at each one. The form's own example only
	// switches a relay and paces itself with Delay, and a Backlog of queries only reads: neither set a value.
	for _, batch := range []string{"7", "8", "11"} {
		if r := rows(batch); !strings.Contains(r, "Done") || strings.Contains(r, "Settings changed") {
			t.Errorf("a Backlog without a part that sets a value reads Done (batch %s): %s", batch, r)
		}
	}
	if r := rows("9"); !strings.Contains(r, "Settings changed") || !strings.Contains(r, "Show reply") || !strings.Contains(r, "TelePeriod") {
		t.Errorf("a Backlog with a part that sets a value reads Settings changed, the merged reply behind Show reply: %s", r)
	}
	if r := rows("10"); !strings.Contains(r, "Done") || strings.Contains(r, "Settings changed") {
		t.Errorf("Restart 99 is an action like Restart 1, its reply has a value but nothing was set: %s", r)
	}
}

// Why (#1131): while the batch still runs the page reloads itself every 3 s (outerHTML), which would close an
// opened disclosure under the person's finger. So the raw reply is offered only once the run has finished and the
// reload has stopped.
func TestBulkResultOffersTheReplyOnlyWhenFinished(t *testing.T) {
	now := time.Now()
	jobs := []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindCommand, Commands: "TelePeriod 300", State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now},
		{ID: 2, BatchID: 7, DeviceID: 2, Kind: model.KindCommand, Commands: "TelePeriod 300", State: model.JobApplying, CreatedAt: now, UpdatedAt: now},
	}
	e := resultEnvWith(t, doneEvents(jobs, map[model.JobID]string{1: `{"TelePeriod":300}`}), jobs...)
	_, body := e.do(t, "GET", "/devices/bulk/result/7", "admin", nil)
	if r := resultList(body); !strings.Contains(r, "Settings changed") || strings.Contains(r, "Show reply") {
		t.Errorf("a running batch reloads itself: the word is there, the disclosure is not: %s", r)
	}
	jobs[1].State = model.JobSucceeded
	e = resultEnvWith(t, doneEvents(jobs, map[model.JobID]string{1: `{"TelePeriod":300}`, 2: `{"TelePeriod":300}`}), jobs...)
	_, body = e.do(t, "GET", "/devices/bulk/result/7", "admin", nil)
	if n := strings.Count(resultList(body), "Show reply"); n != 2 {
		t.Errorf("a finished batch offers the reply of each row: %d", n)
	}
}

// Why (#1131): the audit counted the same news five times: the title, the state badge, the tiles and a badge per
// row. Succeeded stays where it counts (the tile), a badge stays where it is an exception: a Failed, Skipped or
// Cancelled row, and a state badge only when something failed. A run in which nothing failed and nothing succeeded
// (every device skipped) must not claim Succeeded either.
func TestBulkResultNamesTheOutcomeOnce(t *testing.T) {
	now := time.Now()
	ok := model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindCommand, Commands: "TelePeriod 300", State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now}
	e := resultEnv(t, ok)
	_, body := e.do(t, "GET", "/devices/bulk/result/7?id=1&id=2", "admin", nil)
	main := between(body, `<main id="main" tabindex="-1">`, "</main>")
	if strings.Contains(main, "Succeeded</span>") {
		t.Errorf("no badge says Succeeded: the title and the tile already do: %s", main)
	}
	if !strings.Contains(main, "Succeeded</div>") || !strings.Contains(main, "Skipped</span>") {
		t.Errorf("the tile counts Succeeded and the skipped row keeps its badge: %s", main)
	}
	bad := ok
	bad.ID, bad.DeviceID, bad.State = 2, 2, model.JobFailed
	e = resultEnv(t, ok, bad)
	_, body = e.do(t, "GET", "/devices/bulk/result/7", "admin", nil)
	main = between(body, `<main id="main" tabindex="-1">`, "</main>")
	if n := strings.Count(main, "Failed</span>"); n != 1 {
		t.Errorf("the exception keeps its badge: %d\n%s", n, main)
	}
	if tone, state := (bulkResultView{Skipped: 3}).State(); state != "" {
		t.Errorf("nothing ran, so no state: %q (%s)", state, tone)
	}
	if _, state := (bulkResultView{Failed: 2, Cancelled: 2}).State(); state != "Cancelled" {
		t.Errorf("a cancelled run keeps its state: %q", state)
	}
}

// Why (#1131): the option texts named Tasmota commands and features ("Relay 1 only (POWER1)", "Restart 1 saves the
// settings", "Use Backlog"), and the restart page warned twice. The labels are plain, each help says what the
// option does, and there is one warning.
func TestBulkOptionsSpeakPlainly(t *testing.T) {
	e, _, _ := actionEnv(t)
	_, body := e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "1"))
	aside := between(body, `<aside class="bk-aside"`, "</aside>")
	for _, want := range []string{"Restart a few at a time", "Lower is gentler on your network", "Save settings first"} {
		if !strings.Contains(aside, want) {
			t.Errorf("restart options lack %q: %s", want, aside)
		}
	}
	for _, bad := range []string{"Restart 1 saves", "Devices at a time", "Save settings before restarting"} {
		if strings.Contains(aside, bad) {
			t.Errorf("restart options still say %q", bad)
		}
	}
	if n := strings.Count(body, "switch off for a few seconds"); n != 1 {
		t.Errorf("the consequence is said once, in the banner: %d", n)
	}
	_, body = e.do(t, "POST", "/devices/bulk/power", "admin", bulkForm("id", "1", "action", "ON"))
	for _, want := range []string{"First relay only", "Switch on one after the other (1 s apart)"} {
		if !strings.Contains(body, want) {
			t.Errorf("power options lack %q", want)
		}
	}
	if strings.Contains(body, "POWER1") || strings.Contains(body, "Stagger") {
		t.Error("the power options name no Tasmota keyword")
	}
	e2 := setupWith(t, func(d *Deps) { d.DeviceCmd = &fakeCmd{}; d.CommandBatch = &fakeBatch{} })
	_, body = e2.do(t, "POST", "/devices/bulk/command", "admin", bulkForm("id", "1"))
	for _, want := range []string{`placeholder="e.g. Power1 off"`, "Several commands: Backlog Power1 off; Delay 10; Power1 on", "Clear command history"} {
		if !strings.Contains(body, want) {
			t.Errorf("command form lacks %q", want)
		}
	}
	if strings.Contains(body, "Use Backlog") {
		t.Error("the old jargon help is gone")
	}
}

// Why (#1339): a run of 48 devices buried the three that need attention somewhere in the middle. Once the batch is
// over the list opens with what failed (a cancelled device is counted as failed, like its tile), then what was
// skipped, then what worked; inside a group by name, so the list stays steady and findable. While it runs the
// order stays the posted one: rows jumping around under a person who watches progress would be worse than any
// order.
func TestBulkResultSortsByOutcomeOnceFinished(t *testing.T) {
	now := time.Now()
	devs := map[model.DeviceID]string{1: "kitchen", 2: "attic", 3: "zebra", 4: "boiler", 5: "cellar", 6: "Ägir"}
	mk := func(id model.DeviceID, st model.JobState) model.Job {
		return model.Job{ID: model.JobID(id), BatchID: 7, DeviceID: id, Kind: model.KindCommand, Commands: "TelePeriod 300", State: st, CreatedAt: now, UpdatedAt: now}
	}
	finished := []model.Job{mk(1, model.JobSucceeded), mk(3, model.JobFailed), mk(4, model.JobSucceeded), mk(5, model.JobCancelled), mk(6, model.JobSucceeded)}
	order := func(jobs []model.Job, query string) []string {
		t.Helper()
		e := resultEnv(t, jobs...)
		for id, n := range devs {
			e.inv.devs[id] = model.Device{ID: id, Name: n, Address: "10.0.1." + strconv.Itoa(int(id))}
		}
		_, body := e.do(t, "GET", "/devices/bulk/result/7?"+query, "admin", nil)
		rows := resultList(body)
		type at struct {
			i int
			n string
		}
		var found []at
		for _, n := range devs {
			if i := strings.Index(rows, ">"+n+"<"); i >= 0 {
				found = append(found, at{i, n})
			}
		}
		slices.SortFunc(found, func(a, b at) int { return a.i - b.i })
		var out []string
		for _, f := range found {
			out = append(out, f.n)
		}
		return out
	}
	// device 2 (attic, offline) is posted without a job: Skipped
	got := order(finished, "id=1&id=2&id=3&id=4&id=5&id=6")
	want := []string{"cellar", "zebra", "attic", "Ägir", "boiler", "kitchen"}
	if !slices.Equal(got, want) {
		t.Errorf("finished: failed (cancelled too) by name, skipped, succeeded by name: %v, want %v", got, want)
	}
	running := append([]model.Job{}, finished...)
	running[0].State = model.JobApplying
	got = order(running, "id=6&id=5&id=4&id=3&id=2&id=1")
	want = []string{"Ägir", "cellar", "boiler", "zebra", "attic", "kitchen"}
	if !slices.Equal(got, want) {
		t.Errorf("running: the posted order, whatever the outcome: %v, want %v", got, want)
	}
}
