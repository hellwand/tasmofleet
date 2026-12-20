package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// BackupKeeper is the N1 part of the backup service: keeping (pinning) runs,
// the retention in force, what the next pruning removes, and failed attempts
// (*backup.Manager implements it). Deps.Backups is asserted against it like
// BackupAdmin; without it the Keep route answers 404.
type BackupKeeper interface {
	SetKept(ctx context.Context, actor string, id model.BackupID, kept bool) (model.Backup, error)
	Retention() backup.Retention
	PrunedAtNextRun(ctx context.Context, device model.DeviceID) ([]model.Backup, error)
	Attempts(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupAttempt, error)
}

// BackupBulkDeleter deletes several runs at once ("Delete selected", N1) and
// every backup of a device ("Delete the backups too", N2).
type BackupBulkDeleter interface {
	PlanDeleteRuns(ctx context.Context, device model.DeviceID, ids []model.BackupID) (backup.Deletion, error)
	DeleteRuns(ctx context.Context, actor string, device model.DeviceID, ids []model.BackupID) (backup.Deletion, error)
	DeleteAll(ctx context.Context, actor string, device model.DeviceID) (backup.Deletion, error)
	// The failed attempts (#1717): selected ones, or those a newer backup settled ("Prune now").
	DeleteAttempts(ctx context.Context, actor string, device model.DeviceID, ids []int64) (int, error)
	PruneAttempts(ctx context.Context, actor string, device model.DeviceID) (int, error)
}

func (h *handler) backupKeeper() (BackupKeeper, bool) {
	k, ok := h.d.Backups.(BackupKeeper)
	return k, ok
}

func (h *handler) backupBulkDeleter() (BackupBulkDeleter, bool) {
	k, ok := h.d.Backups.(BackupBulkDeleter)
	return k, ok
}

func (h *handler) registerBackupKeep(route routeFunc, op, adm func(http.Handler) http.Handler) {
	if _, ok := h.backupKeeper(); ok {
		route("POST /backups/{id}/keep", op, h.backupKeep)
	}
	if _, ok := h.backupBulkDeleter(); ok {
		route("POST /devices/{id}/backups/delete", adm, h.backupDeleteSelected)
		route("GET /devices/{id}/backups/delete", adm, h.backupDeleteSelectedConfirm)
		if _, ok := h.backupKeeper(); ok {
			route("GET /devices/{id}/backups/prune", adm, h.backupPruneConfirm)
		}
	}
}

// backupKeep keeps (kept=1) or releases (kept=0) the run the backup belongs
// to: the Keep toggle posts the state it switches to, so a double submit
// cannot flip it back. Operators may do it: it only protects a backup from
// the retention, it deletes nothing.
func (h *handler) backupKeep(w http.ResponseWriter, r *http.Request) {
	k, _ := h.backupKeeper()
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		h.notFound(w, r)
		return
	}
	limitBody(w, r)
	var kept bool
	switch r.PostFormValue("kept") {
	case "1":
		kept = true
	case "0":
	default:
		h.message(w, r, http.StatusUnprocessableEntity, h.view(r, "Nothing changed", "devices", messageData{Text: "Nothing changed: say whether to keep the backup."}))
		return
	}
	b, err := k.SetKept(r.Context(), actor(r), model.BackupID(n), kept)
	switch {
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	ok := "kept"
	if !kept {
		ok = "released"
	}
	redirect(w, r, backupsHome(b)+"ok="+ok)
}

// backupsHome is the page that lists b, ready for a query: the device's
// Backups tab, or Devices -> Backups for a backup of a deleted device.
func backupsHome(b model.Backup) string {
	if b.DeviceID == 0 {
		return "/devices/backups?"
	}
	return fmt.Sprintf("/devices/%d/backups?", b.DeviceID)
}

// backupDeleteSelected deletes the runs of the selected backups and the selected failed attempts (attempt=, #1717;
// attempts=settled: every one a newer backup settled, from Prune now). The confirmation that names the count and whether the newest
// goes is the caller's dialog (PlanDeleteRuns gives both); the server insists
// on confirm=1 and on every id belonging to the device in the URL.
func (h *handler) backupDeleteSelected(w http.ResponseWriter, r *http.Request) {
	id, ok := h.deviceID(w, r)
	if !ok {
		return
	}
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	ids, ok := backupIDsOf(r.PostForm["id"])
	attempts, ok2 := attemptIDsOf(r.PostForm["attempt"])
	if !ok || !ok2 {
		h.notFound(w, r)
		return
	}
	settled := r.PostFormValue("attempts") == attemptsSettled
	if len(ids) == 0 && len(attempts) == 0 && !settled { // nothing to delete, with or without the confirmation: back to the list, which says so (#1126)
		nothingBack(w, r, devPath(id, "/backups"), "selected")
		return
	}
	if r.PostFormValue("confirm") != "1" { // a guard, not a soft notice: it names backups and stays refused
		h.message(w, r, http.StatusUnprocessableEntity, h.view(r, "Nothing deleted", "devices", messageData{
			Text: "Nothing was deleted: the deletion was not confirmed.", LinkText: "Back to the backups",
			Link: devPath(id, "/backups"), LinkOnly: true}))
		return
	}
	del, _ := h.backupBulkDeleter()
	ctx := bulkWork(r) // accepted: every selected run goes whether or not the browser still waits (#1534)
	// The runs first: which backup is the newest, and with it which attempts are settled, is read after they are gone.
	var d backup.Deletion
	var err error
	if len(ids) > 0 {
		if d, err = del.DeleteRuns(ctx, actor(r), id, ids); err == nil {
			h.backupDeleted(d)
		}
	}
	gone := 0
	if err == nil && len(attempts) > 0 {
		gone, err = del.DeleteAttempts(ctx, actor(r), id, attempts)
	}
	if err == nil && settled {
		var n int
		n, err = del.PruneAttempts(ctx, actor(r), id)
		gone += n
	}
	switch {
	case errors.Is(err, backup.ErrForeignBackup), errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
	case err != nil:
		h.fail(w, r.WithContext(ctx), err)
	case d.Runs == 0 && gone == 0: // only attempts were selected, and somebody else removed them meanwhile
		nothingBack(w, r, devPath(id, "/backups"), "gone")
	default:
		q := fmt.Sprintf("/devices/%d/backups?ok=deleted&n=%d", id, d.Runs)
		if gone > 0 {
			q += fmt.Sprintf("&attempts=%d", gone)
		}
		redirect(w, r, q)
	}
}

// backupRetentionView is the view data of the retention line and the row
// labels of the Backups tab (N1 UI hook): "Keeps the last 5 backups and
// backups you keep forever. 3 will be pruned at the next run.", "Pruned at next run",
// "Kept", and the "Failed" rows.
type backupRetentionView struct {
	Keep     int
	MaxAge   time.Duration
	Pruned   map[time.Time]bool    // runs (by TakenAt) the next pruning removes
	Runs     int                   // len(Pruned)
	Attempts []model.BackupAttempt // the newest attemptRows
	All      []model.BackupAttempt // every failed attempt
}

// attemptRows is how many failed attempts the tab lists.
const attemptRows = 20

// attemptsSettled is the value of attempts= that stands for every attempt a newer backup settled.
const attemptsSettled = "settled"

// Line is the retention sentence above the list (#1124): the three rules, as one sentence a person can read aloud.
func (v backupRetentionView) Line() string {
	s := "Keeps the last " + plural(v.Keep, "backup")
	if v.MaxAge > 0 {
		s += ", everything from the last " + longDuration(v.MaxAge) + ", and backups you keep forever."
	} else {
		s += " and backups you keep forever."
	}
	if v.Runs > 0 {
		s += fmt.Sprintf(" %d will be pruned at the next run.", v.Runs)
	}
	return s
}

// IsPruned reports whether the run of b goes with the next pruning.
func (v backupRetentionView) IsPruned(b model.Backup) bool { return v.Pruned[b.TakenAt] }

// backupRetention collects the view data; ok is false when the backup service
// has no N1 support (tests with a plain fake).
func (h *handler) backupRetention(ctx context.Context, device model.DeviceID) (backupRetentionView, bool, error) {
	k, ok := h.backupKeeper()
	if !ok {
		return backupRetentionView{}, false, nil
	}
	ret := k.Retention()
	v := backupRetentionView{Keep: ret.Keep, MaxAge: ret.MaxAge, Pruned: map[time.Time]bool{}}
	pruned, err := k.PrunedAtNextRun(ctx, device)
	if err != nil {
		return v, true, err
	}
	for _, b := range pruned {
		v.Pruned[b.TakenAt] = true
	}
	v.Runs = len(v.Pruned)
	if v.All, err = k.Attempts(ctx, device, 0); err != nil {
		return v, true, err
	}
	v.Attempts = v.All[:min(len(v.All), attemptRows)]
	return v, true, nil
}

// backupTriggerText is what started a backup, for the row's second line.
// Backups from before v0.11 have no trigger and show none.
func backupTriggerText(t model.BackupTrigger, ref string) string {
	switch t {
	case model.TriggerManual:
		return "Manual"
	case model.TriggerScheduled:
		return "Scheduled"
	case model.TriggerUpdate:
		if ref != "" {
			return "Automatic, before update to " + ref
		}
		return "Automatic, before update"
	case model.TriggerRestore:
		return "Automatic, before restore"
	case model.TriggerReplace:
		return "Automatic, during replace"
	case model.TriggerBulk:
		return "Bulk backup"
	}
	return ""
}
