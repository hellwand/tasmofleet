package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// A stored scheduled backup run in Activity and on its own page (#1242). The scheduled run is no job: it is stored
// apart (backup_runs), so it has no TX number, and its page lives below Device backups, which exists with Updates off.

// runsLimit is how many stored runs Activity lists at most; the audit retention prunes them anyway.
const runsLimit = 200

// runPath is the page of one stored scheduled run.
func runPath(id int64) string { return fleetPath + "/runs/" + strconv.FormatInt(id, 10) }

// runsOn says whether the stored runs can be read and their page exists: Device backups is registered.
func (h *handler) runsOn() bool { return h.d.BackupFleet != nil && h.d.SysConfig != nil }

// runTxID is the id a person sees for a stored run: "RUN-0012", like "TX-0143" for a job (#1725).
func runTxID(id int64) string { return fmt.Sprintf("RUN-%04d", id) }

// runByWords is who starts a scheduled run, where a job names a person.
const runByWords = "Scheduler"

// runResult is a stored run's result in words, the one rule of its Activity row and its page head. A run that a
// shutdown cut short says so first (its counts cover only what it reached), then failures; a run that left devices
// out completed with warnings: a skipped device is no failure (#409), but the run did not back it up either.
func runResult(r model.BackupRun) (string, ui.Tone) {
	switch {
	case !r.Completed:
		return "Cut short", ui.ToneWarn
	case r.Failed > 0:
		return fmt.Sprintf("%d failed", r.Failed), ui.ToneDanger
	case r.Skipped > 0:
		return "Completed with warnings", ui.ToneWarn
	}
	return "Succeeded", ui.ToneOK
}

// itemResult is one device's outcome in a run: its badge word and tone, and the result tile it is counted in.
func itemResult(o model.BackupOutcome) (string, ui.Tone, string) {
	switch o {
	case model.BackupOutcomeOK:
		return "Succeeded", ui.ToneOK, bulkGroupOK
	case model.BackupOutcomeFailed:
		return "Failed", ui.ToneDanger, bulkGroupFailed
	case model.BackupOutcomeSkipped:
		return "Skipped", ui.ToneNeutral, bulkGroupSkipped
	}
	return label(string(o)), ui.ToneNeutral, ""
}

// runTitle names a run by the devices it took up: backed up, failed and skipped. Whole texts per count (#1465).
func runTitle(r model.BackupRun) string {
	n := r.OK + r.Failed + r.Skipped
	if n == 1 {
		return "Scheduled backup of 1 device"
	}
	return fmt.Sprintf("Scheduled backup of %d devices", n)
}

// runCounts is a run's Devices cell in Activity: whole texts, and each count keeps its word on one line (U+00A0),
// so a narrow cell wraps between the counts, never between a number and its word.
func runCounts(r model.BackupRun) string {
	switch {
	case r.Failed > 0 && r.Skipped > 0:
		return fmt.Sprintf("%d\u00a0backed\u00a0up · %d\u00a0failed · %d\u00a0skipped", r.OK, r.Failed, r.Skipped)
	case r.Failed > 0:
		return fmt.Sprintf("%d\u00a0backed\u00a0up · %d\u00a0failed", r.OK, r.Failed)
	case r.Skipped > 0:
		return fmt.Sprintf("%d\u00a0backed\u00a0up · %d\u00a0skipped", r.OK, r.Skipped)
	}
	return fmt.Sprintf("%d\u00a0backed\u00a0up", r.OK)
}

// mergeRuns puts the stored runs into the Activity history by their start. at holds each row's instant, the one
// the row shows. The job rows keep their order (by batch id): a run goes before the first row that began before it.
// With a device (not 0) only the runs that held it are listed, each with that device's own result, as its jobs are.
func (h *handler) mergeRuns(ctx context.Context, rows []txHistRow, at []time.Time, device model.DeviceID, base string, now time.Time) ([]txHistRow, error) {
	if !h.runsOn() {
		return rows, nil
	}
	runs, err := h.d.BackupFleet.Runs(ctx, device, runsLimit)
	if err != nil {
		return nil, err
	}
	out := make([]txHistRow, 0, len(rows)+len(runs))
	i := 0
	for _, run := range runs {
		for i < len(rows) && !at[i].Before(run.StartedAt) {
			out = append(out, rows[i])
			i++
		}
		row := txHistRow{ID: runTxID(run.ID), Title: runTitle(run), Devices: runCounts(run),
			By: runByWords, When: ui.StampRelativeText(now, run.StartedAt), At: run.StartedAt.Format(time.RFC3339), Href: base + runPath(run.ID)}
		row.Result, row.Tone = runResult(run)
		if device != 0 && len(run.Items) > 0 {
			row.Devices = plural(1, "device")
			row.Result, row.Tone, _ = itemResult(run.Items[0].Outcome)
		}
		out = append(out, row)
	}
	return append(out, rows[i:]...), nil
}

// runPage is GET /devices/backups/runs/{id}: one stored run, its devices as the bulk result lists them.
type runPage struct {
	Base, Title, State, Took string
	Tone                     ui.Tone
	Run                      model.BackupRun
	Now                      time.Time
	Body                     bulkResultView
}

func (h *handler) backupRunPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		h.notFoundRun(w, r)
		return
	}
	run, ok, err := h.d.BackupFleet.Run(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !ok {
		h.notFoundRun(w, r)
		return
	}
	devs, err := h.d.Inventory.List(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	byID := make(map[model.DeviceID]model.Device, len(devs))
	for _, d := range devs {
		byID[d.ID] = d
	}
	v := h.view(r, "Scheduled backup", "backups", nil)
	v.Crumbs = []ui.Crumb{{Label: runTxID(run.ID)}}
	p := runPage{Base: v.Base, Title: runTitle(run), Run: run, Now: h.d.Clock.Now()}
	p.State, p.Tone = runResult(run)
	if !run.FinishedAt.IsZero() {
		p.Took = humanDuration(run.FinishedAt.Sub(run.StartedAt).Round(time.Second))
	}
	rv := bulkResultView{Kind: bulkBackup, Base: v.Base, Filter: bulkFilter(r.URL.Query().Get("show")), TilePath: v.Base + r.URL.Path}
	for _, it := range run.Items {
		row := bulkResultRow{Name: it.DeviceName, DeviceID: it.DeviceID}
		row.Label, row.Tone, row.Group = itemResult(it.Outcome)
		if d, ok := byID[it.DeviceID]; ok {
			row.Addr, row.Href = d.Address, v.Base+"/devices/"+devStr(d.ID)
		}
		switch row.Group {
		case bulkGroupOK:
			rv.OK++
			row.Detail = "Backed up"
		case bulkGroupFailed:
			rv.Failed++
		case bulkGroupSkipped:
			rv.Skipped++
		}
		if it.Reason != "" { // a failure, a skip, or the files a backed-up run could not take (#1197)
			row.Why = newWhy(p.Now, it.Reason, it.Since)
		}
		rv.Rows = append(rv.Rows, row)
	}
	sortResultRows(rv.Rows, true)
	p.Body = rv
	h.show(w, r, http.StatusOK, "backup_run", v, backupRunPageView(p))
}

// notFoundRun answers 404 for a run that is not stored: pruned with the history, a marker, or a mistyped link.
func (h *handler) notFoundRun(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r, "Run not found", "This backup run doesn’t exist",
		"Runs are kept as long as the audit log; this one may have been removed, or the link is mistyped.",
		ui.Btn{Label: "Device backups", Kind: "primary", Href: fleetPath}, ui.Btn{Label: "Go to dashboard", Href: "/"})
}
