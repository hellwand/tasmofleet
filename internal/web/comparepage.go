package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The backup comparison (design v2 screen "compare", WP P10): two backups of one device, the
// settings that differ, or with "Show all" every setting; side by side or unified. Secrets are
// never shown, a changed secret only appears as a row.

// compareView is the comparison page.
type compareView struct {
	Base, Action string // the form's GET address
	Sub          string // "Living Room Ceiling Light · 4 of 17 settings differ"
	Options      []compareOption
	A, B         model.BackupID // the decoded copies compared (older, newer)
	All, Unified bool
	NAll         int
	Diff         ui.DiffData
	Identical    bool   // no difference and not showing all
	OlderDecoder bool   // one of the two copies was made by an older decoder: its values may be off
	Hiding       bool   // free-text bodies are hidden for this role
	RestoreHref  string // restore the older backup; empty when the viewer may not
	BackHref     string
}

// compareOption is one backup in the Older and Newer selects.
type compareOption struct {
	ID    model.BackupID
	Label string // "15 Oct 2026, 03:00 · Scheduled"
}

// triggerShort is the trigger in the comparison's selects: "Scheduled", "Before update".
func triggerShort(t model.BackupTrigger) string {
	switch t {
	case model.TriggerManual:
		return "Manual"
	case model.TriggerScheduled:
		return "Scheduled"
	case model.TriggerUpdate:
		return "Before update"
	case model.TriggerRestore:
		return "Before restore"
	case model.TriggerReplace:
		return "During replace"
	case model.TriggerBulk:
		return "Bulk backup"
	}
	return ""
}

// pairState says whether comparePair found two backups to compare.
type pairState int

const (
	pairOK        pairState = iota
	pairNotFound            // an id that is not one of this device's backups (or malformed)
	pairUndecoded           // the backups exist but one has no decoded copy (no decoder), or fewer than two have
)

// comparePair picks the two decoded copies to compare: a and b (decoded ids), or two selected
// rows (id, any file of a run), or the two newest. When a picked run has no decoded copy it
// returns the picked rows with pairUndecoded.
func comparePair(list []model.Backup, dev model.DeviceID, q url.Values) (older, newer model.Backup, st pairState) {
	decoded, newest := decodedCopies(list, dev) // the rule the Backups tab marks its rows by (#1125)
	byID := map[model.BackupID]model.Backup{}
	for _, b := range list {
		if b.DeviceID != dev {
			continue // never compare another device's backup through this page
		}
		byID[b.ID] = b
	}
	pick := func(s string, wantDecoded bool) (model.Backup, pairState) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			return model.Backup{}, pairNotFound
		}
		b, found := byID[model.BackupID(n)]
		if !found || (wantDecoded && b.Kind != model.BackupDecoded) {
			return model.Backup{}, pairNotFound
		}
		d, found := decoded[b.TakenAt]
		if !found {
			return b, pairUndecoded // the picked run: the answer names it (#1125)
		}
		return d, pairOK
	}
	worst := func(a, b pairState) pairState {
		if a == pairNotFound || b == pairNotFound {
			return pairNotFound
		}
		if a == pairUndecoded || b == pairUndecoded {
			return pairUndecoded
		}
		return pairOK
	}
	var x, y model.Backup
	switch ids := q["id"]; {
	case q.Get("a") != "" || q.Get("b") != "":
		var sa, sb pairState
		x, sa = pick(q.Get("a"), true)
		y, sb = pick(q.Get("b"), true)
		if st := worst(sa, sb); st != pairOK {
			return x, y, st
		}
	case len(ids) > 0:
		if len(ids) != 2 {
			return x, y, pairNotFound
		}
		var sa, sb pairState
		x, sa = pick(ids[0], false)
		y, sb = pick(ids[1], false)
		if st := worst(sa, sb); st != pairOK {
			return x, y, st
		}
	default:
		if len(newest) < 2 {
			return x, y, pairUndecoded
		}
		x, y = newest[1], newest[0]
	}
	if y.TakenAt.Before(x.TakenAt) {
		x, y = y, x
	}
	return x, y, pairOK
}

// stuckRun is the run an undecoded answer is about, the newest one the decoder's age explains: of the picked runs (x and
// y, as comparePair returns them), or without a pick of the device's runs, the newest that has no decoded copy and was
// kept raw because the decoder was older than its firmware (#1125). The decoder's version is not asked here: the text
// does, because the run is also the one the sentence names.
func stuckRun(list []model.Backup, dev model.DeviceID, picked ...model.Backup) (backupRun, bool) {
	decoded, _ := decodedCopies(list, dev)
	var own []model.Backup
	for _, b := range list {
		if b.DeviceID == dev {
			own = append(own, b)
		}
	}
	var found backupRun
	ok := false
	for _, run := range backupRuns(own) {
		if _, has := decoded[run.TakenAt]; has || run.Kind != model.BackupConfigDump || decodeNoteOf(run.Note) != backup.NoteDecoderOutdated {
			continue
		}
		if pickedAny := slices.ContainsFunc(picked, func(p model.Backup) bool { return p.ID != 0 }); pickedAny &&
			!slices.ContainsFunc(picked, func(p model.Backup) bool { return p.TakenAt.Equal(run.TakenAt) }) {
			continue
		}
		if !ok || run.TakenAt.After(found.TakenAt) {
			found, ok = run, true
		}
	}
	return found, ok
}

// decoderGapText is the empty comparison's text when the decoder is older than the firmware of the run it is stuck
// on, "" when the general text is the true one (the decoder is current now, there is none, the firmware is unknown, or
// the cause was another). Since #1334 a decoder that is older only in the build part decodes a new backup, so there a
// new backup is the way; every other gap needs a newer decoder, which TasmoFleet brings.
func decoderGapText(decoder string, run backupRun) string {
	if decoder == "" || run.Version == "" || backup.CheckDecoder(decoder, run.Version) == nil {
		return ""
	}
	way := "Update TasmoFleet to compare them."
	if backup.OlderOnlyInBuild(decoder, run.Version) {
		way = "Take a new backup to compare."
	}
	return "These backups can’t be compared. The decoder (v" + decoder + ") is older than the firmware (" + run.Version + "). " + way
}

// diffRows turns the comparison into the component's rows; values that may not be shown are
// replaced by a word.
func diffRows(cs []backup.Change) []ui.DiffRow {
	rows := make([]ui.DiffRow, 0, len(cs))
	for _, c := range cs {
		r := ui.DiffRow{Key: c.Path, Old: c.Old, New: c.New, Changed: !c.Same}
		switch {
		case c.Secret && c.Same:
			r.Old, r.New = "secret (not shown)", "secret (not shown)"
		case c.Secret:
			r.Old, r.New = "secret (not shown)", "secret value changed (not shown)"
		case c.Hidden && c.Same:
			r.Old, r.New = "text (visible to admins only)", "text (visible to admins only)"
		case c.Hidden:
			r.Old, r.New = "text (visible to admins only)", "text changed (visible to admins only)"
		default:
			if r.Old == "" {
				r.Old = "(absent)"
			}
			if r.New == "" {
				r.New = "(removed)"
			}
		}
		rows = append(rows, r)
	}
	return rows
}

func (h *handler) backupDiff(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	list, err := h.d.Backups.List(r.Context(), d.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	a, b, st := comparePair(list, d.ID, q)
	switch st {
	case pairNotFound:
		h.notFound(w, r)
		return
	case pairUndecoded:
		v := h.view(r, "Compare backups", "device", nil)
		v.Crumbs = []ui.Crumb{{Label: d.Name, Path: fmt.Sprintf("/devices/%d", d.ID)}, {Label: "Compare backups"}}
		why := ""
		if run, ok := stuckRun(list, d.ID, a, b); ok {
			why = decoderGapText(h.d.DecoderVersion, run)
		}
		h.show(w, r, http.StatusOK, "compare", v, compareUndecoded(d.Name, fmt.Sprintf("%s/devices/%d/backups", v.Base, d.ID), v.Base, why))
		return
	case pairOK:
	}
	da, _, err := h.d.Backups.Open(r.Context(), a.ID)
	if errors.Is(err, backup.ErrFileMissing) {
		h.backupFileMissing(w, r, a)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	db, _, err := h.d.Backups.Open(r.Context(), b.ID)
	if errors.Is(err, backup.ErrFileMissing) {
		h.backupFileMissing(w, r, b)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	all, err := backup.Compare(da, db)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	all = backup.HideMisread(all, backup.DecodedByOlder(a), backup.DecodedByOlder(b))
	v := h.view(r, "Compare backups", "device", nil)
	if !v.IsAdmin {
		all = backup.HideBodies(all)
	}
	p := compareView{Base: v.Base, Action: fmt.Sprintf("%s/devices/%d/backups/diff", v.Base, d.ID), A: a.ID, B: b.ID,
		All: q.Get("all") == "1", Unified: q.Get("view") == "unified", NAll: len(all), Hiding: !v.IsAdmin,
		OlderDecoder: backup.DecodedByOlder(a) || backup.DecodedByOlder(b),
		BackHref:     fmt.Sprintf("%s/devices/%d/backups", v.Base, d.ID)}
	var changed []backup.Change
	for _, c := range all {
		if !c.Same {
			changed = append(changed, c)
		}
	}
	p.Sub = fmt.Sprintf("%s · %d of %s differ", d.Name, len(changed), plural(len(all), "setting"))
	shown := changed
	if p.All {
		shown = all
	}
	p.Identical = len(shown) == 0
	p.Diff = ui.DiffData{OldAt: a.TakenAt, NewAt: b.TakenAt, Unified: p.Unified, Rows: diffRows(shown)}
	for _, x := range list {
		if x.Kind != model.BackupDecoded {
			continue
		}
		label := ui.StampText(x.TakenAt, ui.StampDateTime) // an option holds text only
		if t := triggerShort(x.Trigger); t != "" {
			label += " · " + t
		}
		p.Options = append(p.Options, compareOption{ID: x.ID, Label: label})
		if v.IsAdmin && h.d.Restore != nil {
			for _, f := range list {
				if f.Kind == model.BackupConfigDump && f.TakenAt.Equal(a.TakenAt) && x.ID == a.ID {
					p.RestoreHref = fmt.Sprintf("%s/backups/%d/restore", v.Base, f.ID)
				}
			}
		}
	}
	v.Crumbs = []ui.Crumb{{Label: d.Name, Path: fmt.Sprintf("/devices/%d", d.ID)}, {Label: "Compare backups"}}
	h.show(w, r, http.StatusOK, "compare", v, comparePage(p))
}
