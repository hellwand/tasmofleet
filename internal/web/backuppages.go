package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The Backups tab of a device (design v2 screen "device", tab "backups", WP P10): one row per
// backup run, newest first, with the failed attempts among them; the retention line, Prune
// now, Back up now; select two rows to compare them, or several to delete them.

// backupsView is the Backups tab.
type backupsView struct {
	Base, CSRF string
	DeviceID   model.DeviceID
	Head       templ.Component // the device header and tabs (P3 owns it; the legacy partial until then)

	Retention    string // "Keeps the last 5 backups and backups you keep forever. 3 will be pruned at the next run."
	CanRetention bool   // admins: "Change retention" opens Devices, Backups
	Total        string // "9 backups · 36.3 KiB"

	CanBackup bool   // Back up now and Retry (operators and admins)
	Schedule  string // the backup schedule in words ("every day at 03:00"), empty when off: the empty tab names it (#601)
	// RestoreBlocked is why Restore… is disabled for every row (no path to the device), "" when it may be used.
	RestoreBlocked string
	Blocked        string // why Back up now cannot be used right now
	BlockedBy      string // the id of the line on the page that says it already (the device header's: Back up names it)
	CanEdit        bool   // the Edit link of the empty tab's next step (admins)
	CanKeep        bool   // the Keep toggle (N1)
	CanDelete      bool   // Delete per row, Delete selected, Prune now (admins)
	// Notice is the banner a "nothing to do" answer left on the tab (deviceNothingNotice), "" for none.
	Notice string

	Rows      []backupRow
	Prune     []backupRow // the runs the next pruning removes: the Prune now dialog
	Settled   int         // the failed attempts a newer backup settled: Prune now removes them too (#1717)
	PruneText string      // why they go
	Jobs      []restoreRow
}

// backupRow is one run (dump, snapshot and decoded copy taken together) or one failed attempt.
type backupRow struct {
	ID     model.BackupID // the run's dump (or its snapshot when it has no dump): selection, keep, delete
	Taken  time.Time
	Detail string // "4.1 KiB · Tasmota 14.3.0 · Manual"
	// Notes are the sentences of the row's fold (#1124): the incomplete snapshot, the dump's own notes and the reason
	// the run has no files, except the reason of a partial run, which sits on the row (PartialWhy).
	Notes []string
	// Partial marks a run whose files could not be taken although the device could have them (#1197): its settings are
	// backed up, its files are not. PartialWhy is the reason, shown on the row; a device without file access is never
	// partial (SettingsOnly at most).
	Partial    bool
	PartialWhy string
	// EditHref is the newest partial run's next step: the device's Edit page, for an admin (SetPWHref when only an MQTT
	// password would let MQTT carry the files). Older partial runs are history and have none.
	EditHref string
	// SettingsOnly marks a run without files while the device's other backups have them: the one row that differs.
	SettingsOnly bool
	// OlderDecoder is the badge of a run whose decoded copy an older decoder made (#1334), "" for every other run.
	OlderDecoder string
	// NoCompare is why the run cannot be part of a comparison (#1125), "" when it can: the box carries it as
	// data-no-compare, which the selection bar reads. NoCompareShown puts it on the row; otherwise it is in the Details fold.
	NoCompare      string
	NoCompareShown bool
	File           string // the stored file as on disk (base name of the run's dump): lets users verify the output in the file system
	Size           string
	Newest         bool
	Kept           bool
	Pruned         bool // "Pruned at next run"
	Missing        bool // the file was deleted by hand: no Download or Restore, the row can be deleted

	Superseded bool   // a failed attempt that is not the device's latest: no Retry (#1196)
	Failed     bool   // a failed attempt: nothing was stored
	AttemptID  int64  // its id: selection and Delete (#1717)
	Reason     string // why it failed (never credentials)
	// SetPWHref is the device's MQTT password form on a failed attempt since the last good backup, while only a usable
	// MQTT password would let MQTT carry the backup (#997); "" otherwise, and for a viewer who may not open the form.
	SetPWHref string

	Download, Restore string     // links; empty when the viewer may not or the run has no dump
	Files             *filesView // the run's Files fold; nil: none
	DeleteText        string     // the delete dialog's text; empty: no Delete
}

// restoreRow is one recent restore of the device.
type restoreRow struct {
	Href, Actor, State, Detail string
	Started                    time.Time
	Tone                       ui.Tone
}

// noCompareInFold is whether the reason a run cannot be compared sits in its Details fold: a plain absence is no
// warning, and a row that carries one on every backup says nothing (#1124).
func (b backupRow) noCompareInFold() bool { return b.NoCompare != "" && !b.NoCompareShown }

// noCompareID is the id of the element that holds the row's reason, which the box and the bar's note point to.
func noCompareID(b backupRow) string { return "bk-nc-" + bkStr(b.ID) }

// noCompareAttrs mark the box of a run that cannot be part of a comparison. The box stays enabled: it serves Delete
// selected too. The selection bar reads data-no-compare and disables Compare while such a box is ticked; the
// description reaches a screen reader that never sees the bar.
func noCompareAttrs(b backupRow) templ.Attributes {
	if b.NoCompare == "" {
		return nil
	}
	return templ.Attributes{"data-no-compare": b.NoCompare, "aria-describedby": noCompareID(b)}
}

// attemptNoCompare is the reason a ticked failed attempt gives the selection bar.
const attemptNoCompare = "Can’t be compared: a failed attempt has no settings"

// attemptDeleteHref is the confirmation page of a failed attempt's Delete, for a browser without JavaScript.
func attemptDeleteHref(p backupsView, b backupRow) string {
	return p.Base + devPath(p.DeviceID, "/backups/delete") + "?attempt=" + strconv.FormatInt(b.AttemptID, 10)
}

// attemptDeleteAttrs are the data-dlg-* values of a failed attempt's Delete (#1717): it posts the attempt to the
// Delete selected route, confirmed by the dialog.
func attemptDeleteAttrs(p backupsView, b backupRow) templ.Attributes {
	return templ.Attributes{
		"data-dlg-title":         "Delete this failed attempt?",
		"data-dlg-text":          plainAt("The failed backup of ", b.Taken, " is removed from this list. "+msgAttemptInAudit),
		"data-dlg-at":            ui.StampISO(b.Taken),
		"data-dlg-ts":            ui.StampDateTime.Key,
		"data-dlg-shown":         ui.StampText(b.Taken, ui.StampDateTime),
		"data-dlg-action":        p.Base + devPath(p.DeviceID, "/backups/delete"),
		"data-dlg-verb":          "Delete entry",
		"data-dlg-danger":        true,
		"data-dlg-field-attempt": strconv.FormatInt(b.AttemptID, 10),
		"data-dlg-field-confirm": "1",
	}
}

// backupDeleteAttrs are the data-dlg-* values dialog.js copies into the delete dialog: what it asks, which backup,
// the instant and the post address.
func backupDeleteAttrs(p backupsView, b backupRow) templ.Attributes {
	return templ.Attributes{
		"data-dlg-title":  "Delete this backup?",
		"data-dlg-text":   b.DeleteText,
		"data-dlg-at":     ui.StampISO(b.Taken),
		"data-dlg-ts":     ui.StampDateTime.Key,
		"data-dlg-shown":  ui.StampText(b.Taken, ui.StampDateTime),
		"data-dlg-action": p.Base + "/backups/" + bkStr(b.ID) + "/delete",
		"data-dlg-verb":   "Delete backup",
		"data-dlg-danger": true, // the dialog's verb is danger-solid; dialog.js sets the tone from the opener
	}
}

func bkStr(id model.BackupID) string  { return strconv.FormatInt(int64(id), 10) }
func devStr(id model.DeviceID) string { return strconv.FormatInt(int64(id), 10) }

// pruneText says why the listed runs go at the next pruning.
func pruneText(ret backupRetentionView) string {
	why := "These are older than the last " + strconv.Itoa(ret.Keep) + " and not kept."
	if ret.MaxAge > 0 {
		why = "These are outside the retention (the last " + strconv.Itoa(ret.Keep) + " and everything from the last " + longDuration(ret.MaxAge) + ") and not kept."
	}
	return why + " Kept backups and the newest backup are never pruned."
}

// pruneSentence says why Prune now removes the runs and the settled failed attempts, whichever there are.
func pruneSentence(ret backupRetentionView, runs, attempts int) string {
	switch {
	case attempts == 0:
		return pruneText(ret)
	case runs == 0:
		return msgPruneAttempts(attempts)
	}
	return pruneText(ret) + " " + msgPruneAttempts(attempts)
}

// plainAt is a sentence with one instant as plain text, for an attribute that cannot hold an element (an aria-label):
// the instant is written by ui/stamp.go, in the server's zone.
func plainAt(lead string, t time.Time, tail string) string {
	return ui.Stamped{Lead: lead, At: t, Tail: tail}.Plain()
}

// backupRun is one backup run as the tab lists it: the dump (or the snapshot of a run without
// a dump) and the missing parts of the run's snapshot, if it is incomplete.
type backupRun struct {
	model.Backup
	Gaps string
	// FilesWhy is the reason a run has no files when its dump note does not say (see runFilesInfo).
	FilesWhy string
	// Partial: the dump note says the files could not be taken and the run has no archive (#1197).
	Partial bool
	// OlderDecoder is the badge's text when the run's decoded copy was made by a decoder older than the firmware.
	OlderDecoder string
	// NoCompare and NoCompareShown are the row's (#1125); set by backupsPage, which knows the decoded copies.
	NoCompare      string
	NoCompareShown bool
}

// olderDecoderText is the badge of a decoded copy an older decoder made, "" for an exact one. It names the two versions
// only when they are in the relation that led to the mark: the stored firmware can come from the inventory.
func olderDecoderText(b model.Backup) string {
	switch {
	case !backup.DecodedByOlder(b):
		return ""
	case backup.OlderOnlyInBuild(b.DecoderVersion, b.Version):
		return "Decoded with older decoder (" + b.DecoderVersion + " < " + b.Version + ")"
	}
	return "Decoded with older decoder"
}

// backupRuns groups a device's backup files into runs, newest first: one row per run, keyed
// by the dump (or the snapshot of a run without a dump). Decoded copies only feed the
// comparison, so they are not rows; one an older decoder made marks its run.
func backupRuns(list []model.Backup) []backupRun {
	var runs []backupRun
	seen := map[time.Time]int{}
	for _, b := range list {
		if b.Kind == model.BackupDecoded || b.Kind == model.BackupFiles { // the files archive belongs to its run's row
			continue
		}
		i, ok := seen[b.TakenAt]
		if !ok {
			i = len(runs)
			seen[b.TakenAt] = i
			runs = append(runs, backupRun{Backup: b})
		} else if b.Kind == model.BackupConfigDump {
			runs[i].Backup = b
		}
		if b.Kind == model.BackupSnapshot {
			runs[i].Gaps = snapshotGaps(b.Note)
		}
	}
	for _, b := range list { // the list has no order inside a run
		if i, ok := seen[b.TakenAt]; ok && backup.DecodedByOlder(b) {
			runs[i].OlderDecoder = olderDecoderText(b)
		}
	}
	return runs
}

// storedFileName is the file's name as on disk; empty when the row has no path.
func storedFileName(p string) string {
	if p == "" {
		return ""
	}
	return path.Base(p)
}

// runDetail is a row's one detail line: size, firmware, what started it. Everything else a run can say about itself
// is in runNotes, in the row's fold (#1124).
func runDetail(r backupRun) string {
	parts := []string{humanBytes(r.Size)}
	if r.Version != "" {
		parts = append(parts, "Tasmota "+r.Version)
	}
	if t := backupTriggerText(r.Trigger, r.TriggerRef); t != "" {
		parts = append(parts, t)
	}
	return strings.Join(parts, " · ")
}

// runNotes are the sentences of the row's fold: the dump's own notes, the incomplete snapshot, and the reason the run
// has no files (worded once, from the files step's answer or from the dump's note). A partial run's reason is not here:
// it is on the row.
func runNotes(r backupRun) []string {
	var notes []string
	note := backup.WithoutFilesNote(r.Note)
	if r.NoCompare != "" { // the decode note is the reason of the mark: said there, once
		note = withoutDecodeNote(r.Note)
	}
	if note != "" && snapshotGaps(note) == "" {
		notes = append(notes, sentence(note))
	}
	if r.Gaps != "" {
		notes = append(notes, "Incomplete snapshot, missing "+r.Gaps+".")
	}
	if why := runFilesWhy(r); why != "" && !r.Partial { // a partial run says it on the row
		notes = append(notes, upperFirst(why)+".")
	}
	return notes
}

// runFilesWhy is the reason a run has no files: the files step's answer, or else its dump note.
func runFilesWhy(r backupRun) string {
	if r.FilesWhy != "" {
		return r.FilesWhy
	}
	return filesWhyText(backup.FilesNoteOf(r.Note))
}

// noComparePrefix starts every reason a run cannot be compared (#1125).
const noComparePrefix = "Can’t be compared: "

// decodedCopies are the decoded files of one device's backups by the time of their run, and the same files newest first
// (the order of List). It is the one place that knows which files are the device's own: a comparison never uses another
// device's backup, and the rows of the Backups tab are marked by the same map the comparison picks from.
func decodedCopies(list []model.Backup, dev model.DeviceID) (byTime map[time.Time]model.Backup, newestFirst []model.Backup) {
	byTime = map[time.Time]model.Backup{}
	for _, b := range list {
		if b.DeviceID != dev || b.Kind != model.BackupDecoded {
			continue
		}
		byTime[b.TakenAt] = b
		newestFirst = append(newestFirst, b)
	}
	return byTime, newestFirst
}

// decodeNoteOf is the decode note a dump's note ends with ("decoder outdated", "decode failed", "decode failed:
// version"), "" when it ends in none. The note is "<label>; <decode note>; <files sentence>", and a label is free
// text, so only the last part counts and only an exact match: a label that reads like a decode note decides nothing.
func decodeNoteOf(dumpNote string) string {
	rest := backup.WithoutFilesNote(dumpNote)
	if i := strings.LastIndex(rest, "; "); i >= 0 {
		rest = rest[i+2:]
	}
	switch rest {
	case backup.NoteDecoderOutdated, backup.NoteDecodeFailed, backup.NoteDecodeFailed + ": version":
		return rest
	}
	return ""
}

// withoutDecodeNote is the dump's note without the files sentence and without its decode note: what is left is the
// run's own label.
func withoutDecodeNote(dumpNote string) string {
	rest := backup.WithoutFilesNote(dumpNote)
	d := decodeNoteOf(dumpNote)
	if d == "" {
		return rest
	}
	return strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(rest, d)), ";")
}

// noCompareWhy is why a run cannot be part of a comparison, "" when it can, and whether the row shows it (the
// reasons the person can act on) or only its Details fold (a plain absence; backupsPage shows it on the row too once
// another run of the device can be compared, because then the list does differ). The decoded copy decides, as it does in
// comparePair; the dump's note only words the reason, in fixed words: it holds free text. decoder is the version the
// app runs with: "newer than the decoder" is said only while that is still true, never from an empty version.
func noCompareWhy(run backupRun, copyOf *model.Backup, copyGone bool, decoder string) (why string, shown bool) {
	switch {
	case copyOf != nil && !copyGone:
		return "", false
	case copyOf != nil:
		return noComparePrefix + "its decoded copy is missing", true
	case run.Kind != model.BackupConfigDump:
		return noComparePrefix + "it has no settings dump", false
	}
	switch decodeNoteOf(run.Note) {
	case backup.NoteDecoderOutdated:
		if decoder != "" && backup.CheckDecoder(decoder, run.Version) != nil {
			return noComparePrefix + "newer than the decoder", true
		}
		return noComparePrefix + "it was newer than the decoder when it was taken", true
	case backup.NoteDecodeFailed, backup.NoteDecodeFailed + ": version":
		return noComparePrefix + "the decoder could not read it", true
	}
	return noComparePrefix + "it has no decoded copy", false
}

// settingsOnlyRuns are the runs that lack the files the device's other backups have (#1124): a run with no archive
// and a reason for it, while another run of the device has an archive. When every run is settings only nothing
// differs and no row says so.
func settingsOnlyRuns(runs []backupRun, filesOf map[model.BackupID]runFilesInfo) map[model.BackupID]bool {
	hasArchive := false
	for _, r := range runs {
		hasArchive = hasArchive || filesOf[r.ID].View != nil
	}
	out := map[model.BackupID]bool{}
	if !hasArchive {
		return out
	}
	for _, r := range runs {
		if filesOf[r.ID].View == nil && !r.Partial && runFilesWhy(r) != "" { // a partial run is its own state
			out[r.ID] = true
		}
	}
	return out
}

// attemptDetail is the second line of a failed attempt: nothing was stored, so no size.
func attemptDetail(a model.BackupAttempt) string {
	var parts []string
	if t := backupTriggerText(a.Trigger, a.TriggerRef); t != "" {
		parts = append(parts, t)
	}
	v := "—"
	if a.Version != "" {
		v = a.Version
	}
	parts = append(parts, "Tasmota "+v)
	// The device's state read right after the failure (#887); 0 is "not read". The heap is the free heap
	// afterwards: the failed transfer had released its buffer by then.
	if a.HeapKB > 0 {
		parts = append(parts, fmt.Sprintf("free heap afterwards %d kB", a.HeapKB))
	}
	if a.UptimeSec > 0 {
		parts = append(parts, "up "+humanDuration(time.Duration(a.UptimeSec)*time.Second))
	}
	return strings.Join(parts, " · ")
}

func (h *handler) backupsPage(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	list, err := h.d.Backups.List(r.Context(), d.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, d.Name+" backups", "device", nil)
	tabs := h.tabsOf(r, v, d, "backups")
	_, canDelete := h.backupAdmin()
	_, canKeep := h.backupKeeper()
	p := backupsView{Base: v.Base, CSRF: v.CSRF, DeviceID: d.ID, Head: deviceHeader(tabs),
		CanRetention: v.IsAdmin && v.Features.SysConfig, CanBackup: true, Blocked: tabs.BackupWhy, BlockedBy: tabs.describedBy(), CanEdit: v.IsAdmin, RestoreBlocked: tabs.RestoreWhy,
		CanKeep: canKeep, CanDelete: canDelete && v.IsAdmin, Schedule: schedulePlan(h.fleetSchedule())}
	ret, hasRet, err := h.backupRetention(r.Context(), d.ID)
	if err != nil {
		h.log.WarnContext(r.Context(), "backups: retention", "err", err) // only the labels go
	}
	if hasRet {
		p.Retention, p.PruneText = ret.Line(), pruneText(ret)
	}
	pruneKnown := hasRet && err == nil
	newest := backup.NewestRun(list)
	runs := backupRuns(list)
	var total int64
	filesOf := h.runFilesInfos(r.Context(), runs, v.Base, v.IsAdmin)
	copies, _ := decodedCopies(list, d.ID)
	anyComparable := false // a run with a decoded copy that is still there: the rest of the list differs from it
	for i := range runs {
		runs[i].FilesWhy = filesOf[runs[i].ID].Why
		runs[i].Partial = filesOf[runs[i].ID].View == nil && backup.FilesPartial(runs[i].Note)
		var copyOf *model.Backup
		if c, ok := copies[runs[i].TakenAt]; ok {
			copyOf = &c
		}
		runs[i].NoCompare, runs[i].NoCompareShown = noCompareWhy(runs[i], copyOf, copyOf != nil && h.fileMissing(*copyOf), h.d.DecoderVersion)
		anyComparable = anyComparable || runs[i].NoCompare == ""
	}
	if anyComparable { // a plain absence is news only beside runs that can be compared (the rule of settingsOnlyRuns, #1124)
		for i := range runs {
			runs[i].NoCompareShown = runs[i].NoCompare != ""
		}
	}
	settingsOnly := settingsOnlyRuns(runs, filesOf)
	for _, run := range runs {
		b := run.Backup
		total += b.Size
		info := filesOf[b.ID]
		row := backupRow{ID: b.ID, Taken: b.TakenAt, Detail: runDetail(run), Notes: runNotes(run), SettingsOnly: settingsOnly[b.ID], OlderDecoder: run.OlderDecoder,
			NoCompare: run.NoCompare, File: storedFileName(b.Path), Size: humanBytes(b.Size),
			Newest: b.TakenAt.Equal(newest), Kept: b.Kept, Pruned: ret.IsPruned(b), Files: info.View}
		if run.Partial {
			row.Partial, row.PartialWhy = true, upperFirst(runFilesWhy(run))+"."
		}
		row.Missing = h.fileMissing(b)
		row.NoCompareShown = run.NoCompareShown && !row.Missing // a deleted file says so already, once
		if v.IsAdmin && !row.Missing {
			row.Download = fmt.Sprintf("%s/backups/%d", v.Base, b.ID)
		}
		if b.Kind == model.BackupConfigDump {
			if v.IsAdmin && h.d.Restore != nil && !row.Missing {
				row.Restore = fmt.Sprintf("%s/backups/%d/restore", v.Base, b.ID)
			}
			if p.CanDelete {
				row.DeleteText = backupData{}.DeleteText(b)
				if row.Newest {
					row.DeleteText += " This is the newest backup of this device: afterwards you can only restore it to an older state."
				}
			}
		}
		p.Rows = append(p.Rows, row)
		if row.Pruned {
			p.Prune = append(p.Prune, row)
		}
	}
	if len(runs) > 0 {
		p.Total = plural(len(runs), "backup") + " · " + humanBytes(total)
	}
	if pruneKnown && p.CanDelete {
		p.Settled = backup.SettledAttempts(list, ret.All)
		p.PruneText = pruneSentence(ret, len(p.Prune), p.Settled)
	}
	p.Notice = deviceNothingNotice(r.URL.Query(), p, pruneKnown)
	p.Rows = withAttempts(p.Rows, ret.Attempts)
	if v.IsAdmin {
		h.linkPasswordForm(r.Context(), v.Base, d.ID, p.Rows)
		h.linkPartialStep(r.Context(), v.Base, d.ID, p.Rows)
	}
	if v.IsAdmin && h.d.Restore != nil {
		jobs, err := h.d.Restore.List(r.Context(), d.ID, 10)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		for _, j := range jobs {
			p.Jobs = append(p.Jobs, restoreRow{Href: fmt.Sprintf("%s/restores/%d", v.Base, j.ID), Actor: h.pr.Text(j.Actor),
				State: restoreLabel(j.State), Detail: sentence(j.Detail), Started: j.CreatedAt, Tone: restoreTone(j.State)})
		}
	}
	if n := backupsNotice(r); n != "" { // the tab's own answers; the header's Back up keeps the flash h.view worded
		v.Flash = n
	}
	h.headPage(w, r, http.StatusOK, "backups", v, d, backupsTab(p))
}

// linkPasswordForm links the device's MQTT password form from the failed attempts since its last good backup (rows
// newest first) while the device needs a usable MQTT password for MQTT to carry its backup (#997). An older failure
// behind a good backup is history and keeps its reason alone.
func (h *handler) linkPasswordForm(ctx context.Context, base string, id model.DeviceID, rows []backupRow) {
	if len(rows) == 0 || !rows[0].Failed || !h.needBackupPassword(ctx, []model.DeviceID{id})[id] {
		return
	}
	for i := range rows {
		if !rows[i].Failed {
			return
		}
		rows[i].SetPWHref = base + setPasswordPath(id)
	}
}

// linkPartialStep gives the device's newest run (a failed attempt above it does not count), when it is partial, its next step (#1197): the MQTT password form where
// only a usable MQTT password lets MQTT carry the files (the live rule of linkPasswordForm), the Edit page otherwise. One
// rule, not one per reason: the reason stays on the row. An older partial run is history and gets none. Called for an
// admin only: both pages are admin only.
func (h *handler) linkPartialStep(ctx context.Context, base string, id model.DeviceID, rows []backupRow) {
	for i := range rows {
		if !rows[i].Newest {
			continue
		}
		if !rows[i].Partial {
			return
		}
		if h.needBackupPassword(ctx, []model.DeviceID{id})[id] {
			rows[i].SetPWHref = base + setPasswordPath(id)
		} else {
			rows[i].EditHref = base + devPath(id, "/edit")
		}
		return
	}
}

// withAttempts puts the failed attempts among the runs by time, newest first. Only the device's latest attempt, the
// top row, can be retried: a failure with anything newer above it (a run, or another failure) is Superseded, history
// that keeps its reason and loses Retry (#1196). A run and a failure at the same second count as the run being newer.
// Worked out here from the rows on every render, so it follows what is stored: delete the newer run and the failure
// is the latest again.
func withAttempts(rows []backupRow, attempts []model.BackupAttempt) []backupRow {
	for _, a := range attempts {
		row := backupRow{Taken: a.At, Failed: true, AttemptID: a.ID, Reason: a.Reason, Detail: attemptDetail(a)}
		i := 0
		for i < len(rows) && !rows[i].Taken.Before(a.At) {
			i++
		}
		rows = append(rows[:i], append([]backupRow{row}, rows[i:]...)...)
	}
	for i := 1; i < len(rows); i++ {
		rows[i].Superseded = rows[i].Failed
	}
	return rows
}

// backupTraced takes the backup of one device from the device page and says which way it went: the
// run's own report names the transport of the dump and of the files, as the engine's backup job
// does, so both word the same path for the same kind of run (#882, #926).
func (h *handler) backupTraced(r *http.Request, id model.DeviceID) ([]model.Backup, backup.Report, error) {
	ctx, rep := backup.WithReport(r.Context())
	bs, err := h.d.Backups.Backup(ctx, actor(r), id)
	return bs, *rep, err
}

// backupTakenQuery is the query of the redirect after a backup: the flash key plus what the run
// holds and how it travelled, as short codes. The page that shows the flash words them again with
// backup.Note, which only ever prints its own fixed words, so a link cannot carry a sentence.
func backupTakenQuery(ok string, bs []model.Backup, rep backup.Report) string {
	q := url.Values{"ok": {ok}}
	kinds := make([]string, 0, len(bs))
	for _, k := range backup.KindsOf(bs) {
		kinds = append(kinds, string(k))
	}
	if len(kinds) > 0 {
		q.Set("parts", strings.Join(kinds, ","))
		q.Set("via", rep.Dump)
		if rep.Files != "" {
			q.Set("files", rep.Files)
		}
	}
	return q.Encode()
}

// backupTakenText is the flash after a backup on the device page (#882): the same sentence the bulk
// result and the transaction page give (#838). A link without parts reads as the plain sentence.
func backupTakenText(q url.Values) string {
	var kinds []model.BackupKind
	for _, k := range strings.Split(q.Get("parts"), ",") {
		kinds = append(kinds, model.BackupKind(k))
	}
	return backup.Note(kinds, q.Get("via"), q.Get("files")) + "."
}

// nothingKey is the query key of a "nothing to do" answer: Delete selected with nothing ticked, Prune now with
// nothing to prune. Such an answer deletes nothing, so it is not a page of its own: it goes back (303) to the list the
// person was on and the list says it in a banner (#1126). The value is a key of deviceNothing or fleetNothing and
// never a sentence, so a link cannot put words on the page. It is not ok=, which feeds the flash (a green toast that
// fades after a few seconds): this banner stays until the next navigation, which carries no nothing=.
const nothingKey = "nothing"

// deviceNothing words the keys of the device's Backups tab.
var deviceNothing = map[string]string{
	"selected": "No backup selected. Pick one in the list.",
	"prune":    "Nothing to prune: every backup is within the retention or kept.",
	"gone":     "Nothing to delete: the selected entries are gone already.",
}

// fleetNothing words the keys of Devices -> Backups: the bulk routes' answers. "left" and "file" have no state to
// check on the page, so they are said as they come; "prune" and "files" are states, see fleetNothingNotice.
var fleetNothing = map[string]string{
	"selected": "No backup selected. Pick one in the list.",
	"left":     "Nothing to delete: the selected backups are kept or gone. A kept backup is released before it can be deleted.",
	"file":     "No file selected.",
	"files":    "Nothing to delete: no file is left that no backup entry points to.",
	"prune":    "Nothing to prune: no device has a backup beyond the retention that Prune now may take.",
}

// nothingBack answers a request that has nothing to do: back to the list at page, with the key of the reason.
func nothingBack(w http.ResponseWriter, r *http.Request, page, key string) {
	redirect(w, r, page+"?"+url.Values{nothingKey: {key}}.Encode())
}

// deviceNothingNotice is the banner of a nothing-to-do answer on the device's Backups tab. Only an admin sees it,
// because only an admin's routes produce it. "Nothing to prune" is a state: it shows only while the tab itself lists
// nothing to prune (pruneKnown: the retention was read), so an old link cannot say so above a Prune now button.
func deviceNothingNotice(q url.Values, p backupsView, pruneKnown bool) string {
	key := q.Get(nothingKey)
	if !p.CanDelete || (key == "prune" && (!pruneKnown || len(p.Prune) > 0 || p.Settled > 0)) {
		return ""
	}
	return deviceNothing[key]
}

// backupsNotice is the notice after an action that came back to the tab.
func backupsNotice(r *http.Request) string {
	q := r.URL.Query()
	switch q.Get("ok") {
	case "deleted", "pruned":
		n, err := strconv.Atoi(q.Get("n"))
		if a, aerr := strconv.Atoi(q.Get("attempts")); aerr == nil && err == nil && a > 0 {
			return msgBackupsAndAttempts(n, a) + " deleted."
		}
		if err != nil || n == 1 {
			return "Backup deleted."
		}
		return plural(n, "backup") + " deleted."
	case "backed-up":
		return backupTakenText(q)
	case "kept":
		return "Backup kept: the retention never prunes it."
	case "released":
		return "Backup released: the retention may prune it again."
	}
	return bulkNotice(q)
}

// restoreLabel is the badge word of a restore job state: a finished restore is Succeeded, as every other result
// (the shared "done" word is the step of an update job).
func restoreLabel(state string) string {
	if state == store.RestoreDone {
		return label(model.JobSucceeded)
	}
	return label(state)
}

// restoreTone is the badge tone of a restore job state.
func restoreTone(state string) ui.Tone {
	switch state {
	case store.RestoreDone:
		return ui.ToneOK
	case store.RestoreFailed:
		return ui.ToneDanger
	}
	return ui.ToneAccent
}

// backupIDsOf reads the selected backups (id per row) of a query or form.
func backupIDsOf(vals []string) ([]model.BackupID, bool) {
	var ids []model.BackupID
	for _, s := range vals {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			return nil, false
		}
		ids = append(ids, model.BackupID(n))
	}
	return ids, true
}

// attemptIDsOf reads the selected failed attempts (attempt per row) of a query or form.
func attemptIDsOf(vals []string) ([]int64, bool) {
	ids, ok := backupIDsOf(vals)
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out, ok
}

// backupDeleteSelectedConfirm is the confirmation of "Delete selected" (and the page form of
// "Prune now" through backupPruneConfirm): it names the count and whether the newest backup
// goes; the form posts the ids to the existing delete route.
func (h *handler) backupDeleteSelectedConfirm(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	ids, ok := backupIDsOf(r.URL.Query()["id"])
	attempts, ok2 := attemptIDsOf(r.URL.Query()["attempt"])
	switch {
	case !ok || !ok2:
		h.notFound(w, r)
	case len(ids) == 0 && len(attempts) == 0:
		nothingBack(w, r, devPath(d.ID, "/backups"), "selected")
	default:
		h.confirmRunDeletion(w, r, d, ids, attempts, false)
	}
}

// backupPruneConfirm is "Prune now" as a page (the dialog's twin without JavaScript): the runs
// the next pruning removes, deleted now through the same route as Delete selected.
func (h *handler) backupPruneConfirm(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	k, _ := h.backupKeeper()
	pruned, err := k.PrunedAtNextRun(r.Context(), d.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var ids []model.BackupID
	for _, b := range backupRuns(pruned) {
		ids = append(ids, b.ID)
	}
	settled, err := h.settledAttempts(r.Context(), d.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if len(ids) == 0 && len(settled) == 0 {
		nothingBack(w, r, devPath(d.ID, "/backups"), "prune")
		return
	}
	h.confirmRunDeletion(w, r, d, ids, settled, true)
}

// settledAttempts lists the failed attempts of the device that a newer backup settled (backup.SettledAttempts).
func (h *handler) settledAttempts(ctx context.Context, id model.DeviceID) ([]int64, error) {
	k, ok := h.backupKeeper()
	if !ok {
		return nil, nil
	}
	list, err := h.d.Backups.List(ctx, id)
	if err != nil {
		return nil, err
	}
	all, err := k.Attempts(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, a := range all[len(all)-backup.SettledAttempts(list, all):] { // newest first: the settled ones are the tail
		ids = append(ids, a.ID)
	}
	return ids, nil
}

// confirmRunDeletion shows the confirmation page for deleting the runs of ids and the failed attempts (#1717):
// "Delete selected", or "Prune now" (prune).
func (h *handler) confirmRunDeletion(w http.ResponseWriter, r *http.Request, d model.Device, ids []model.BackupID, attempts []int64, prune bool) {
	back := fmt.Sprintf("/devices/%d/backups", d.ID)
	del, ok := h.backupBulkDeleter()
	if !ok {
		h.notFound(w, r)
		return
	}
	var plan backup.Deletion
	var err error
	if len(ids) > 0 {
		plan, err = del.PlanDeleteRuns(r.Context(), d.ID, ids)
	}
	switch {
	case err == nil:
	case errors.Is(err, backup.ErrForeignBackup), errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	default:
		h.fail(w, r, err)
		return
	}
	// Name every backup that goes. The plan counts runs; the list says which. When the two cannot be matched the page
	// cannot say what it would delete, and an irreversible deletion that cannot be named is not offered.
	list, err := h.d.Backups.List(r.Context(), d.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	facts, named := runFacts(list, ids, plan.Runs)
	if !named {
		h.notFound(w, r)
		return
	}
	failed, named := h.attemptFacts(w, r, d.ID, attempts)
	if !named {
		return
	}
	facts = append(facts, failed...)
	what := msgBackupsAndAttempts(plan.Runs, len(attempts))
	text := what + " of " + d.Name + " (dump, snapshot and decoded copy of each backup) will be deleted."
	if plan.Runs == 0 {
		text = what + " of " + d.Name + " will be removed from the backup list."
	}
	if len(attempts) > 0 {
		text += " " + msgAttemptInAudit
	}
	c := actionConfirm{
		Title:  "Delete " + what + "?",
		Text:   text + " This cannot be undone.",
		Crumbs: []ui.Crumb{{Label: d.Name, Path: devPath(d.ID, "")}, {Label: "Backups", Path: back}},
		Last:   "Delete selected", Action: fmt.Sprintf("/devices/%d/backups/delete", d.ID), Verb: "Delete " + what,
		CancelHref: back, CancelLabel: "Cancel", Facts: facts,
	}
	if prune {
		c.Title, c.Last, c.Verb = "Prune "+what+" now?", "Prune now", "Prune "+what
		if k, ok := h.backupKeeper(); ok {
			c.Text = pruneSentence(backupRetentionView{Keep: k.Retention().Keep, MaxAge: k.Retention().MaxAge}, plan.Runs, len(attempts)) + " This cannot be undone."
		}
	}
	if plan.Newest {
		c.Warning = "This includes the newest backup of " + d.Name + ". Afterwards the device can only be restored to an older state."
	}
	for _, id := range ids {
		c.Fields = append(c.Fields, confirmField{Name: "id", Value: strconv.FormatInt(int64(id), 10)})
	}
	for _, id := range attempts {
		c.Fields = append(c.Fields, confirmField{Name: "attempt", Value: strconv.FormatInt(id, 10)})
	}
	c.Fields = append(c.Fields, confirmField{Name: "confirm", Value: "1"})
	h.renderActionConfirm(w, r, "device", c)
}

// attemptFacts is one row per failed attempt of ids, newest first, with its reason. An id that is not an attempt of
// the device answers 404 (ok false, the answer is written): what cannot be named is not offered for deletion.
func (h *handler) attemptFacts(w http.ResponseWriter, r *http.Request, dev model.DeviceID, ids []int64) (facts []confirmFact, ok bool) {
	if len(ids) == 0 {
		return nil, true
	}
	k, ok := h.backupKeeper()
	if !ok {
		h.notFound(w, r)
		return nil, false
	}
	all, err := k.Attempts(r.Context(), dev, 0)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	for _, a := range all {
		if want[a.ID] {
			delete(want, a.ID)
			facts = append(facts, confirmFact{Name: "Failed attempt", At: a.At, Tail: " · " + a.Reason})
		}
	}
	if len(want) > 0 {
		h.notFound(w, r)
		return nil, false
	}
	return facts, true
}

// runFacts is one row per backup the posted ids name, newest first: its instant (a time element, so the viewer reads
// it in their own zone like in the list), then what the list's row says (size, firmware, what started it). ok is
// false when the ids and the list cannot be matched: an id the list does not hold, a run it has no row for, or a
// number of runs other than want (what the plan counted).
func runFacts(list []model.Backup, ids []model.BackupID, want int) (facts []confirmFact, ok bool) {
	byID := make(map[model.BackupID]model.Backup, len(list))
	for _, b := range list {
		byID[b.ID] = b
	}
	taken := map[time.Time]bool{}
	for _, id := range ids {
		b, found := byID[id]
		if !found {
			return nil, false
		}
		taken[b.TakenAt] = true
	}
	for _, run := range backupRuns(list) {
		if taken[run.TakenAt] {
			delete(taken, run.TakenAt)
			facts = append(facts, confirmFact{Name: "Backup", At: run.TakenAt, Tail: " · " + runDetail(run)})
		}
	}
	return facts, len(taken) == 0 && len(facts) == want
}
