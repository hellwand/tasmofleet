package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/schedule"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// BackupFleet is what the Devices, Backups page (#409) reads: the last scheduled run, one row per
// device, and what the next prune removes. Optional: without it the page and the dashboard hint
// say nothing about runs.
type BackupFleet interface {
	// LastRun is the last finished scheduled run; ok is false when there is none yet.
	LastRun(ctx context.Context) (run model.BackupRun, ok bool, err error)
	// Runs lists the stored scheduled runs newest first, at most limit, the ones cut short included, without
	// their items; with a device (not 0) only the runs that held it, each with that device's items alone (#1242).
	Runs(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupRun, error)
	// Run is one stored scheduled run with its items; ok is false when there is no such run.
	Run(ctx context.Context, id int64) (run model.BackupRun, ok bool, err error)
	// Overview has one row per inventory device and does no device I/O: it reads the database and,
	// for the files columns, the manifest of each device's newest archive on disk. Files is the number
	// of stored files in that archive; FilesNote says why the newest run has none and is empty otherwise: "settings
	// only: ..." for a device without file access ("settings only: no file system"), "files archive could not be
	// read" when the manifest of the newest archive cannot be read, else the files sentence the run carries
	// (backup.NoteFilesPrefix and its reason, #1197), which the page shows as a partial backup. The page shows each as is.
	Overview(ctx context.Context) ([]model.BackupDeviceRow, error)
	// PrunePlan says, per device, what Prune now would remove (#622): the runs the retention lists
	// minus the newest run and the runs a restore uses, and whether the device is left out.
	PrunePlan(ctx context.Context) ([]PruneDevice, error)
	// LastMissed is when a scheduled run was last skipped because TasmoFleet was down at its time
	// (#601); zero when that never happened.
	LastMissed(ctx context.Context) (time.Time, error)
}

// PruneDevice is what Prune now does with one device. The rule for one device (never its newest
// run, never one a restore uses) is backup.PruneNowSet; the one fleet rule, LeftOut, is the
// implementer's.
type PruneDevice struct {
	Device model.DeviceID
	Name   string
	// Files are the files of the runs Prune now removes from the device (never empty).
	Files []model.Backup
	// Held counts the runs the retention lists that Prune now keeps (newest, used by a restore).
	Held int
	// LeftOut is why Prune now leaves the device alone ("its last run did not back it up"); empty
	// when it takes part.
	LeftOut string
}

// whyText is why a device was skipped, failed or left out: the reason as a sentence, and when the
// device went offline as an instant the page words like every other time.
type whyText struct {
	Reason    string
	Since     time.Time
	SinceText string // the fallback text of Since
	SinceFull string // the fallback title of Since; time.js shows the full date in the reader's zone
}

// Plain is the reason alone, for the title of a cell that cuts it off; the time inside has its own
// title that time.js writes in the reader's zone.
func (w whyText) Plain() string { return w.Reason }

func newWhy(now time.Time, reason string, since time.Time) whyText {
	w := whyText{Reason: fleetSentence(reason), Since: since}
	if !since.IsZero() {
		w.SinceText, w.SinceFull = ui.StampRelativeText(now, since), ui.StampText(since, ui.StampTitle)
	}
	return w
}

// fleetPath is Devices -> Backups (#409). The schedule form on it posts to the same path.
const fleetPath = "/devices/backups"

// onBackups says whether the request is for the Backups page or something below it, so the shared
// settings handlers answer with that page.
func onBackups(r *http.Request) bool {
	return r.URL.Path == fleetPath || strings.HasPrefix(r.URL.Path, fleetPath+"/")
}

// The filter chips of the device table. The keys are what ?filter= takes. A request with no key, or one that is not
// listed, shows Needs attention while a device needs it and All otherwise (fleetOf); All has its own key, so a link
// that means every device says so (#1127).
const (
	fleetAll       = "all"
	fleetAttention = "attention"
	fleetNone      = "none"
	fleetOld       = "old"
	fleetFailed    = "failed"
	fleetSkipped   = "skipped"
)

// fleetMinOld is the least age that makes a backup "older than": max(this, 2 x the longest gap between runs).
const fleetMinOld = 7 * 24 * time.Hour

type fleetChip struct {
	Key, Label, Href string
	N                int
	Current          bool
}

// fleetRow is one device of the table.
type fleetRow struct {
	ID                   model.DeviceID
	Name, BackupsHref    string
	DeviceHref           string
	ReplaceHref          string // empty for a role that may not replace, or without the restore service
	Newest               time.Time
	Ago                  string
	Runs                 int
	RunsTitle            string
	Files                string // "12 files", or ""
	FilesBadge, FilesWhy string // "Partial" or "Settings only" with its full sentence; "" without
	FilesTone            ui.Tone
	Outcome              model.BackupOutcome
	Reason               string
	Why                  whyText
	NotInRun             bool // the last run does not name this device (added after it)
	Skip                 bool // a run started now would leave it out
	// SetPWHref is the device's MQTT password form when its last result failed and only a usable MQTT password would let
	// MQTT carry its backup (#997); "" otherwise, and for a viewer who may not open the form.
	SetPWHref  string
	sortResult int
}

// fleetPrune is one device in "Pruned at the next run".
type fleetPrune struct {
	Name, Href string
	Runs       int
	Oldest     time.Time
	Size       string
	LeftOut    string // why Prune now leaves it alone; empty: it takes part
}

// fleetPruneRun is one backup run Prune now removes: the id is the run's dump row, what the form posts.
type fleetPruneRun struct {
	ID    model.BackupID
	Name  string
	Taken time.Time
	Bytes int64
}

// fleetView is everything the Backups page shows beyond the settings form.
type fleetView struct {
	Base        string
	Admin       bool
	Now         time.Time
	Run         *model.BackupRun
	RunHref     string    // the page of Run (#1242); empty when there is none
	Activity    bool      // the Activity list exists (Updates on), so the card can point there
	Scheduled   bool      // a backup schedule is set (BACKUP_DAYS has a weekday)
	Zone        string    // the server's time zone as the clock shows it ("CET"), for the note that times are on its clock
	Plan        string    // the schedule in words, "Mon, Wed, Fri at 03:00"; empty when off
	Next        time.Time // the next scheduled run; zero when off
	Missed      time.Time // when the newest skipped run was noticed, when that is newer than the last run; else zero
	Chips       []fleetChip
	Rows        []fleetRow
	Total       int    // devices, whatever the filter
	Filter      string // the filter in effect: the requested key, or what an empty or unknown one resolves to
	Sort, Dir   string
	Pager       ui.PagerData     // the table is paged (#1127); Pager.Page is the page shown, Pager.Size the devices per page
	PerDef      int              // the person's default page size, which a link needs no per= for
	AllIDs      []model.DeviceID // the devices a run started now would try
	ACL         bool             // a broker is configured, so a backup travels over MQTT: the broker ACL notice (#853)
	SkippedIDs  []model.DeviceID // the ones it would leave out
	SkippedNow  int
	OldDays     int
	Runs, Kept  int
	Size        string
	Without     int
	WithoutHref string
	Keep        string // BACKUP_KEEP as shown, for the prune note
	PruneRuns   int    // runs the retention lists for the next backups, left-out devices included
	Prune       []fleetPrune
	PruneSize   string
	// What Prune now takes (#622): the listed runs of the devices that take part.
	PruneNow        []fleetPruneRun
	PruneNowDevices int
	PruneNowSize    string
	PruneLeftOut    []string // the names of the devices left out
	PruneHeld       int      // runs kept back by the never-the-newest and restore rules
	CanBulk         bool     // admin and the backup service can run the bulk actions
	// PWNeeded counts the devices whose last result failed and that need a usable MQTT password for MQTT to carry
	// their backup (#997); the page notes them from 2 on, with PWHref (System, MQTT, the devices' passwords; "" for a
	// viewer who may not open it).
	PWNeeded int
	PWHref   string
	// Sig is the signature of the page as rendered with Sig empty (fleetLiveSig, #1153): the Devices card hands it
	// back with every live refresh, and a refresh that would draw the same page is answered 204.
	Sig string
	// Notice is the banner a "nothing to do" answer left (fleetNothingNotice, #1126). It is set after the signature is
	// taken, so the signature stays that of the page without it: the first refresh finds nothing changed and answers 204.
	Notice string
	// Bar is the shared filter bar (listfilter.templ) as this request asks for it, and BarQ its parameters as they stand in
	// an address, which every link of the card keeps (#1198).
	Bar  listFilter
	BarQ url.Values
	// FilteredIDs are the devices of the list on every page (the status chip and the bar applied), FleetIDs every device
	// of the page: what "Select all N filtered" takes and what drops a selected device that is gone. Admin only, as
	// only an admin has boxes.
	FilteredIDs, FleetIDs []model.DeviceID
}

// pwNoteMin is from how many devices the Backups page notes the devices that need their MQTT password; one device is
// served by the link in its own row.
const pwNoteMin = 2

// PWNote is the note about the devices that need their MQTT password, "" below pwNoteMin.
func (v fleetView) PWNote() string {
	if v.PWNeeded < pwNoteMin {
		return ""
	}
	return fmt.Sprintf("%d devices failed their last backup and have no usable MQTT password, so their backups cannot use MQTT.", v.PWNeeded)
}

// setPasswordPath is the device form that sets its MQTT password (#609).
func setPasswordPath(id model.DeviceID) string { return devPath(id, "/edit") }

// devicePasswordsPath is the Device MQTT passwords card on System, MQTT, with "Use the broker password for these…".
var devicePasswordsPath = sysTabPath("mqtt") + "#card-devicepasswords"

// needBackupPassword says which of ids could be backed up over MQTT once their MQTT password is usable, from the live
// facts (transport.BackupPasswordBlocker, the router's own rule, #997). The links it drives are a hint: facts that
// cannot be read give none.
func (h *handler) needBackupPassword(ctx context.Context, ids []model.DeviceID) map[model.DeviceID]bool {
	if h.d.Transport == nil || len(ids) == 0 {
		return nil
	}
	var all map[model.DeviceID]transport.Facts
	if src, ok := h.d.Transport.(AllFactsSource); ok {
		f, err := src.AllFacts(ctx)
		if err != nil {
			h.log.WarnContext(ctx, "backups: could not read the transport facts", "err", err)
			return nil
		}
		all = f
	}
	out := map[model.DeviceID]bool{}
	for _, id := range ids {
		f, ok := all[id]
		if all == nil {
			var err error
			if f, err = h.d.Transport.Facts(ctx, id); err != nil {
				continue
			}
			ok = true
		}
		if ok && transport.BackupPasswordBlocker(f) != "" {
			out[id] = true
		}
	}
	return out
}

// fleetSchedule is the effective backup schedule (BACKUP_DAYS, BACKUP_TIME); no weekday is "manual only".
func (h *handler) fleetSchedule() schedule.Schedule {
	return h.scheduleOf("BACKUP_DAYS", "BACKUP_TIME")
}

// scheduleOf is the effective schedule of a pair of settings (weekdays, time of day); no weekday is off.
func (h *handler) scheduleOf(daysKey, timeKey string) schedule.Schedule {
	if h.d.SysConfig == nil {
		return schedule.Schedule{}
	}
	var days, clock string
	for _, st := range h.d.SysConfig.State() {
		switch st.Key {
		case daysKey:
			days = st.Value
		case timeKey:
			clock = st.Value
		}
	}
	s, err := schedule.New(days, clock)
	if err != nil {
		return schedule.Schedule{} // validation keeps this from being stored
	}
	return s
}

// The three spellings of a weekday, kept side by side so they cannot drift: dayFull is the whole name (the day
// picker's aria-label), dayLabels the short word in a sentence ("Mon, Wed at 03:00") and dayTwo the two letters on
// a day chip, which sit in a seven-column grid that must never wrap (#1119).
var dayFull = map[string]string{"mon": "Monday", "tue": "Tuesday", "wed": "Wednesday", "thu": "Thursday", "fri": "Friday", "sat": "Saturday", "sun": "Sunday"}
var dayLabels = map[string]string{"mon": "Mon", "tue": "Tue", "wed": "Wed", "thu": "Thu", "fri": "Fri", "sat": "Sat", "sun": "Sun"}
var dayTwo = map[string]string{"mon": "Mo", "tue": "Tu", "wed": "We", "thu": "Th", "fri": "Fr", "sat": "Sa", "sun": "Su"}

// schedulePlan words a schedule: "every day at 03:00", "Mon, Wed, Fri at 03:00"; empty when off.
func schedulePlan(s schedule.Schedule) string {
	if s.Off() {
		return ""
	}
	days := strings.Split(s.Days.String(), ",")
	if len(days) == 7 {
		return "every day at " + s.Clock()
	}
	for i, d := range days {
		days[i] = dayLabels[d]
	}
	return strings.Join(days, ", ") + " at " + s.Clock()
}

// backupsRender draws Devices -> Device backups: only the Backups part of the settings layout, with the
// fleet read now. An operator sees the same page without anything that starts or changes a run.
func (h *handler) backupsRender(w http.ResponseWriter, r *http.Request, status int, p sysPage) {
	p.Tabs = slices.DeleteFunc(p.Tabs, func(t sysTab) bool { return t.Slug != sysBackupsSlug })
	// view takes the stream's sequence number before the fleet below is read (#160), so a backup stored
	// while the page is built is told to the browser as a resync. The cards follow a run from the stream (#950).
	v := h.view(r, "Device backups", "backups", nil)
	v.Live = true
	v.Flash = backupsNotice(r)
	if r.URL.Query().Get("ok") == "saved" {
		v.Flash = "Saved."
	}
	if p.Storage == nil {
		st, err := h.sysStorageOf(r, p.Base)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		p.Storage = st
	}
	fv, err := h.fleetOf(r, v.IsAdmin)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if st := p.Storage; st != nil {
		fv.Runs, fv.Kept, fv.Size = st.Runs, st.Kept, st.Size // the totals include the backups of deleted devices
		st.CanBulk = fv.CanBulk
		if !v.IsAdmin { // an operator may look and keep, never delete
			st.CanDelete = false
			for i := range st.Orphans {
				st.Orphans[i].DeleteText, st.Orphans[i].Download = "", "" // both routes are admin-only
			}
		}
	}
	p.Fleet = fv
	// #1153: sse:device comes for every inventory change of every device, and the card's refresh used to redraw
	// everything each time. The refresh sends the signature of the page it shows; when this render has the same
	// one, nothing is to be drawn. The answer is 204, not a 200 with HX-Reswap: none, because htmx 2 never swaps
	// a 204, so the out-of-band cards are left alone too, and no page is built for the answer. (The device page
	// answers 200 and flags the part, deviceoverview.go: its answer holds several parts that may each change.)
	// A signature that cannot be computed is empty and never matches, so the page is drawn as before.
	sig := h.fleetLiveSig(r, p)
	if status == http.StatusOK && r.Method == http.MethodGet && r.Header.Get("HX-Request") == "true" && sig != "" && sig == r.URL.Query().Get("sig") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p.Fleet.Sig = sig
	p.Fleet.Notice = fleetNothingNotice(r.URL.Query(), p.Fleet, p.Storage)
	h.show(w, r, status, "backups", v, fleetBackupsPage(p))
}

// fleetNothingNotice is the banner of a nothing-to-do answer (the bulk routes' redirects) on Devices -> Backups, for an
// admin only: only admins reach those routes. The states ("nothing to prune", "no file is left") show only while the
// page itself shows that state, so an old link cannot say so beside a Prune now or Delete all button; the others state
// what happened to the request and need no check. A banner ends with the next navigation, which carries no nothing=,
// and with the next live refresh that draws anything (bk-notice is swapped by it, LiveOOB).
func fleetNothingNotice(q url.Values, v *fleetView, st *sysStorage) string {
	key := q.Get(nothingKey)
	if !v.Admin {
		return ""
	}
	switch key {
	case "prune":
		if !v.CanBulk || len(v.PruneNow) > 0 {
			return ""
		}
	case "files":
		if st == nil || !st.CanBulk || len(st.Unreferenced) > 0 {
			return ""
		}
	}
	return fleetNothing[key]
}

// fleetLiveSig is the signature of what the Backups page shows (#1153): a hash of the page's own render, the
// Devices card and the four cards swapped out of band included, with the signature input left empty. Hashing
// the render, not a list of fields, means it cannot miss something a template shows or drift from the
// templates. It holds nothing secret (the viewer receives this HTML) and is never reflected: the server
// computes its own and compares. The hash keeps 8 bytes like activitySig. "" when the render fails.
func (h *handler) fleetLiveSig(r *http.Request, p sysPage) string {
	// The filter bar stands outside the region the refresh swaps and keeps what the page was opened with, while the
	// refresh's own address spells out the filter, sort and size (#1198): the signature is of what the refresh replaces.
	fv := *p.Fleet
	fv.Sig, fv.Bar = "", listFilter{}
	p.Fleet = &fv
	var buf bytes.Buffer
	if err := fleetBackupsPage(p).Render(r.Context(), &buf); err != nil {
		h.log.WarnContext(r.Context(), "backups: the page signature could not be computed", "err", err)
		return ""
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:8])
}

func (h *handler) fleetBackupsPage(w http.ResponseWriter, r *http.Request) {
	h.sysRender(w, r, http.StatusOK, h.sysData(r, nil, nil))
}

func (h *handler) registerFleetBackups(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), op, adm func(http.Handler) http.Handler) {
	if !h.runsOn() {
		return
	}
	route("GET "+fleetPath, op, h.fleetBackupsPage)
	route("GET "+fleetPath+"/runs/{id}", op, h.backupRunPage) // a stored scheduled run (#1242)
	route("POST "+fleetPath, adm, h.sysSave)
	route("POST "+fleetPath+"/stepup", adm, h.sysStepUpPost)
	h.registerFleetBulk(route, adm)
}

// fleetOf reads the last run and the per-device overview and arranges them for the page.
func (h *handler) fleetOf(r *http.Request, admin bool) (*fleetView, error) {
	ctx := r.Context()
	base := httpBase(r)
	fv := &fleetView{Base: base, Admin: admin, ACL: h.brokerACLOpen(), Now: h.d.Clock.Now(), WithoutHref: base + fleetPath + "?filter=" + fleetNone}
	sched := h.fleetSchedule()
	fv.Scheduled = !sched.Off()
	fv.Plan, fv.Next = schedulePlan(sched), sched.Next(fv.Now)
	fv.Zone, _ = fv.Now.Zone()
	oldAfter := max(fleetMinOld, 2*sched.LongestGap())
	fv.OldDays = int(oldAfter.Hours() / 24)
	for _, st := range h.d.SysConfig.State() {
		if st.Key == "BACKUP_KEEP" {
			fv.Keep = st.Value
		}
	}
	run, ok, err := h.d.BackupFleet.LastRun(ctx)
	if err != nil {
		return nil, err
	}
	if ok {
		fv.Run, fv.RunHref = &run, base+runPath(run.ID)
	}
	fv.Activity = h.d.updatesOn()
	missed, err := h.d.BackupFleet.LastMissed(ctx)
	if err != nil {
		return nil, err
	}
	if fv.Scheduled && !missed.IsZero() && (fv.Run == nil || missed.After(fv.Run.StartedAt)) {
		fv.Missed = missed
	}
	over, err := h.d.BackupFleet.Overview(ctx)
	if err != nil {
		return nil, err
	}
	// The bar is the device list's (#1198): the search, the Chip, the Environment and the Tag test the stored device, one matcher. A row of the
	// overview without a stored device (a delete that raced the read) cannot be tested, so it fails closed whenever the
	// bar narrows anything; with no bar filter every row shows as it always did.
	bar := barFilterOf(r.URL.Query())
	devs, err := h.d.Inventory.List(ctx)
	if err != nil {
		return nil, err
	}
	stored := make(map[model.DeviceID]model.Device, len(devs))
	facetN := newFacetCount()
	for _, d := range devs {
		stored[d.ID] = d
		facetN.add(d)
	}
	in := make([]bool, len(over)) // the rows the bar leaves
	nIn := 0
	for i, o := range over {
		d, ok := stored[o.DeviceID]
		if in[i] = !bar.On() || ok && bar.match(d); in[i] {
			nIn++
		}
	}
	_, canReplace := h.d.Restore.(restore.Replacer)
	var all []fleetRow
	var bytes int64
	for _, o := range over {
		row := fleetRow{ID: o.DeviceID, Name: o.Name, BackupsHref: fmt.Sprintf("%s/devices/%d/backups", base, o.DeviceID),
			DeviceHref: fmt.Sprintf("%s/devices/%d", base, o.DeviceID), Newest: o.NewestAt, Runs: o.Runs,
			Outcome: o.LastOutcome, Reason: o.LastReason, Why: newWhy(fv.Now, o.LastReason, o.LastSince), Skip: o.SkipReason != "", NotInRun: ok && o.LastOutcome == ""}
		if admin && canReplace {
			row.ReplaceHref = fmt.Sprintf("%s/devices/%d/replace", base, o.DeviceID)
		}
		if !o.NewestAt.IsZero() {
			row.Ago = agoWords(fv.Now, o.NewestAt)
		}
		row.RunsTitle = plural(o.Kept, "kept backup") + ", never pruned"
		if o.Kept == 0 {
			row.RunsTitle = "0 kept, none protected from pruning"
		}
		switch {
		case o.Files > 0:
			row.Files = plural(o.Files, "file")
		case o.FilesNote != "":
			row.FilesBadge, row.FilesTone = fleetFilesBadge(o.FilesNote)
			row.FilesWhy = o.FilesNote
		}
		switch o.LastOutcome {
		case model.BackupOutcomeFailed:
			row.sortResult = 0
		case model.BackupOutcomeSkipped:
			row.sortResult = 1
		case model.BackupOutcomeOK:
			row.sortResult = 3
		default:
			row.sortResult = 2
		}
		fv.Runs += o.Runs
		fv.Kept += o.Kept
		bytes += o.Bytes
		if o.Runs == 0 {
			fv.Without++
		}
		if row.Skip {
			fv.SkippedNow++
			fv.SkippedIDs = append(fv.SkippedIDs, o.DeviceID)
		} else {
			fv.AllIDs = append(fv.AllIDs, o.DeviceID)
		}
		all = append(all, row)
	}
	fv.Size = humanBytes(bytes)
	fv.Total = len(all)
	h.fleetPasswords(ctx, base, all)
	for i := range all {
		if all[i].SetPWHref == "" {
			continue
		}
		fv.PWNeeded++
		if !admin {
			all[i].SetPWHref = "" // the form is admin only; the note still counts the device
		}
	}
	if admin {
		fv.PWHref = base + devicePasswordsPath
	}
	// chips and the filtered table
	count := map[string]int{fleetAll: nIn}
	var match func(key string, o model.BackupDeviceRow) bool
	match = func(key string, o model.BackupDeviceRow) bool {
		switch key {
		case fleetAttention: // the three reasons to look at a device, from the rules of their own filters
			return match(fleetNone, o) || match(fleetOld, o) || match(fleetFailed, o)
		case fleetNone:
			return o.Runs == 0
		case fleetOld:
			return !o.NewestAt.IsZero() && fv.Now.Sub(o.NewestAt) > oldAfter
		case fleetFailed:
			return o.LastOutcome == model.BackupOutcomeFailed
		case fleetSkipped:
			return o.LastOutcome == model.BackupOutcomeSkipped
		}
		return true
	}
	keys := []string{fleetAttention, fleetNone, fleetOld, fleetFailed, fleetSkipped}
	for i, o := range over {
		if !in[i] {
			continue
		}
		for _, key := range keys {
			if match(key, o) {
				count[key]++
			}
		}
	}
	// The counts come first because the page opens on Needs attention only while a device needs it (#1127). A key that
	// is asked for stays what it is, empty or not, so a bookmark or a notification link never shows another list.
	fv.Filter = r.URL.Query().Get("filter")
	if fv.Filter != fleetAll && !slices.Contains(keys, fv.Filter) {
		fv.Filter = fleetAll
		if count[fleetAttention] > 0 {
			fv.Filter = fleetAttention
		}
	}
	for i, o := range over {
		if in[i] && match(fv.Filter, o) {
			fv.Rows = append(fv.Rows, all[i])
		}
	}
	fv.Sort, fv.Dir = r.URL.Query().Get("sort"), r.URL.Query().Get("dir")
	if !slices.Contains([]string{"device", "newest", "result"}, fv.Sort) {
		fv.Sort = "device"
	}
	if fv.Dir != "desc" {
		fv.Dir = "asc"
	}
	slices.SortStableFunc(fv.Rows, func(a, b fleetRow) int {
		var c int
		switch fv.Sort {
		case "newest": // never first when ascending: the oldest news first
			c = a.Newest.Compare(b.Newest)
		case "result":
			c = cmp.Compare(a.sortResult, b.sortResult)
		}
		if c == 0 {
			c = strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		}
		if fv.Dir == "desc" {
			return -c
		}
		return c
	})
	// paging, as the audit log does it: the page is cut after the sort, from the clamped page of the pager
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	fv.PerDef = savedPageSize(h.userPrefs(r))
	size := pageSize(r.URL.Query(), fv.PerDef)
	fv.BarQ = bar.values()
	fv.Pager = newPager(base+fleetPath, fv.withBar(url.Values{"filter": {fv.Filter}, "sort": {fv.Sort}, "dir": {fv.Dir}}), page, size, fv.PerDef, len(fv.Rows), "devices")
	if admin {
		for _, o := range over {
			fv.FleetIDs = append(fv.FleetIDs, o.DeviceID)
		}
		for _, row := range fv.Rows {
			fv.FilteredIDs = append(fv.FilteredIDs, row.ID)
		}
	}
	lo := (fv.Pager.Page - 1) * size
	fv.Rows = fv.Rows[lo:min(lo+size, len(fv.Rows))]
	chip := func(key, label string) fleetChip {
		href := base + fleetPath + "?" + fv.withBar(url.Values{"filter": {key}}).Encode()
		if key == fleetAttention && count[key] > 0 {
			href = base + fleetPath // the way in: what a bare address shows while a device needs it
			if q := fv.BarQ.Encode(); q != "" {
				href += "?" + q
			}
		}
		return fleetChip{Key: key, Label: label, N: count[key], Href: href, Current: key == fv.Filter}
	}
	// A chip with nothing behind it is left out, except All and the one in effect (#1127).
	for _, ch := range []fleetChip{chip(fleetAll, "All"), chip(fleetAttention, "Needs attention"), chip(fleetNone, "No backup"),
		chip(fleetOld, "Older than "+plural(fv.OldDays, "day")), chip(fleetFailed, "Failed last run"), chip(fleetSkipped, "Skipped")} {
		if ch.N > 0 || ch.Current || ch.Key == fleetAll {
			fv.Chips = append(fv.Chips, ch)
		}
	}
	// The bar's own form carries the state of the list, but only what was asked for: a status chip that was never chosen
	// stays the default, which a changed bar then picks again from its own counts.
	asked := r.URL.Query()
	fam, tags, envs := facetN.options()
	fv.Bar = listFilter{Form: fleetFilterForm, Q: bar.Q, Family: bar.Family, Tag: bar.Tag, Env: string(bar.Env), Families: fam, Tags: tags, Envs: envs}
	if asked.Get("filter") == fv.Filter {
		fv.Bar.Hidden = append(fv.Bar.Hidden, hiddenParam{"filter", fv.Filter})
	}
	if asked.Get("sort") != "" {
		fv.Bar.Hidden = append(fv.Bar.Hidden, hiddenParam{"sort", fv.Sort})
	}
	if asked.Get("dir") != "" {
		fv.Bar.Hidden = append(fv.Bar.Hidden, hiddenParam{"dir", fv.Dir})
	}
	if asked.Get("per") != "" {
		fv.Bar.Hidden = append(fv.Bar.Hidden, hiddenParam{"per", strconv.Itoa(fv.Pager.Size)})
	}
	_, bulk := h.d.Backups.(BackupBulk)
	fv.CanBulk = admin && bulk
	if err := h.fleetPrune(ctx, base, fv); err != nil {
		return nil, err
	}
	return fv, nil
}

// fleetPasswords links the password form from the failed rows whose device needs a usable MQTT password
// (needBackupPassword); fleetOf counts them and keeps the links for an admin only.
func (h *handler) fleetPasswords(ctx context.Context, base string, rows []fleetRow) {
	var failed []model.DeviceID
	for _, r := range rows {
		if r.Outcome == model.BackupOutcomeFailed {
			failed = append(failed, r.ID)
		}
	}
	need := h.needBackupPassword(ctx, failed)
	for i := range rows {
		if need[rows[i].ID] {
			rows[i].SetPWHref = base + setPasswordPath(rows[i].ID)
		}
	}
}

// fleetFilesBadge is the short word of a table cell for a run without files, with its tone. A files sentence (the run's
// files could not be taken, #1197) is a warning "Partial"; a device without file access is a neutral "Settings only", its
// norm. A note of any other kind (an archive that cannot be read) is shown as it is.
func fleetFilesBadge(note string) (string, ui.Tone) {
	switch {
	case strings.HasPrefix(note, backup.NoteFilesPrefix):
		return "Partial", ui.ToneWarn
	case strings.HasPrefix(note, "settings only"):
		return "Settings only", ui.ToneNeutral
	}
	return note, ui.ToneNeutral
}

// pruneRunsOf groups a device's files into the runs Prune now removes, oldest first. The id is the
// run's dump row (or its first file when the run has no dump): the confirmation posts it, and the
// POST works the same list out again to see what is still allowed.
func pruneRunsOf(d PruneDevice) []fleetPruneRun {
	var out []fleetPruneRun
	at := map[time.Time]int{}
	for _, b := range d.Files {
		i, ok := at[b.TakenAt]
		if !ok {
			i = len(out)
			at[b.TakenAt] = i
			out = append(out, fleetPruneRun{ID: b.ID, Name: d.Name, Taken: b.TakenAt})
		} else if b.Kind == model.BackupConfigDump {
			out[i].ID = b.ID
		}
		out[i].Bytes += b.Size
	}
	slices.SortFunc(out, func(a, b fleetPruneRun) int { return a.Taken.Compare(b.Taken) })
	return out
}

// fleetPrune fills the Storage card's prune list and Prune now's confirmation from the plan: per
// device the runs, the oldest and the size; the runs Prune now takes; the devices it leaves out.
func (h *handler) fleetPrune(ctx context.Context, base string, fv *fleetView) error {
	plan, err := h.d.BackupFleet.PrunePlan(ctx)
	if err != nil {
		return err
	}
	var all, now int64
	for _, d := range plan {
		runs := pruneRunsOf(d)
		fp := fleetPrune{Name: d.Name, Href: fmt.Sprintf("%s/devices/%d/backups", base, d.Device), Runs: len(runs), Oldest: runs[0].Taken, LeftOut: d.LeftOut}
		var size int64
		for _, r := range runs {
			size += r.Bytes
		}
		fp.Size = humanBytes(size)
		fv.Prune = append(fv.Prune, fp)
		fv.PruneRuns += len(runs)
		fv.PruneHeld += d.Held
		all += size
		if d.LeftOut != "" {
			fv.PruneLeftOut = append(fv.PruneLeftOut, d.Name)
			continue
		}
		fv.PruneNow = append(fv.PruneNow, runs...)
		fv.PruneNowDevices++
		now += size
	}
	slices.SortStableFunc(fv.Prune, func(a, b fleetPrune) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	slices.SortStableFunc(fv.PruneNow, func(a, b fleetPruneRun) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return a.Taken.Compare(b.Taken)
	})
	slices.Sort(fv.PruneLeftOut)
	fv.PruneSize, fv.PruneNowSize = humanBytes(all), humanBytes(now)
	return nil
}

// fleetIDList is a list of device ids as the page carries it for select.js: "2,3,4".
func fleetIDList(ids []model.DeviceID) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strconv.FormatInt(int64(id), 10)
	}
	return strings.Join(out, ",")
}

// fleetFilterForm is the id of the empty GET form the filter bar's controls belong to (their form attribute): the bar
// stands inside the schedule's form on this page, and a form cannot hold a form.
const fleetFilterForm = "bk-filter"

// withBar adds the filter bar's parameters to the ones of a link, so a chip, a sort header, a page link and the live
// address keep the search, the Chip and the Tag.
func (v fleetView) withBar(q url.Values) url.Values {
	for k, vs := range v.BarQ {
		q[k] = vs
	}
	return q
}

// ChipHref is the page with the device table filtered by a chip, scrolled to the table.
func (v fleetView) ChipHref(filter string) string {
	return v.Base + fleetPath + "?filter=" + filter + "#card-devices"
}

// ResultTitle is the full text of the Last result cell of a failed or skipped device, for the cell that cuts
// it to one line; empty when the cell holds nothing that can be cut.
func (r fleetRow) ResultTitle() string {
	if r.Outcome == model.BackupOutcomeFailed || r.Outcome == model.BackupOutcomeSkipped {
		return r.Why.Plain()
	}
	return ""
}

// fleetScheduleLine is the retention under the schedule's days and time: what is kept per device, and how
// long a backup is protected from deletion, whatever the count (nothing is said when no age protects).
func fleetScheduleLine(c sysCard) string {
	var keep, age string
	for _, row := range c.Rows {
		switch row.Key {
		case "BACKUP_KEEP":
			keep = row.Value
		case "BACKUP_MAX_AGE":
			age = fleetScheduleValue(row)
		}
	}
	if age == "" || age == "0 days" {
		return keep + " kept per device."
	}
	return keep + " kept per device · backups younger than " + age + " are never deleted."
}

// orphanSummary counts the backups of deleted devices, how many of them are kept and what they take.
func orphanSummary(st sysStorage) string {
	kept := 0
	for _, o := range st.Orphans {
		if o.Kept {
			kept++
		}
	}
	s := plural(len(st.Orphans), "backup") + " · " + st.OrphanSize
	if kept > 0 {
		s += fmt.Sprintf(" · %d kept", kept)
	}
	return s
}

// orphanGroup is the backups of one deleted device (name and MAC), newest first.
type orphanGroup struct {
	MAC  string
	Runs []sysOrphan
}

// OrphanGroups groups the runs by deleted device, in the order of each device's newest run.
func (st sysStorage) OrphanGroups() []orphanGroup {
	var out []orphanGroup
	at := map[[2]string]int{}
	for _, o := range st.Orphans {
		k := [2]string{o.Name, o.MAC}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, orphanGroup{MAC: o.MAC})
		}
		out[i].Runs = append(out[i].Runs, o)
	}
	return out
}

// Selectable counts the runs a bulk delete may take: every run that is not kept.
func (st sysStorage) Selectable() int {
	n := 0
	for _, o := range st.Orphans {
		if !o.Kept {
			n++
		}
	}
	return n
}

// SelectAllText labels the box above the list; it says what a kept run does to the count.
func (st sysStorage) SelectAllText() string {
	n, kept := st.Selectable(), len(st.Orphans)-st.Selectable()
	s := fmt.Sprintf("Select all that can go (%d", n)
	if kept > 0 {
		s += fmt.Sprintf("; %d kept stay", kept)
	}
	return s + ")"
}

// LastLine is the one line of the no-schedule state: the last stored run in words. A backup without its files counts
// as backed up and is named apart: "32 backed up, 3 of them partial · 4 failed" (#1197).
func (v fleetView) LastLine() string {
	r := v.Run
	s := fmt.Sprintf("%d backed up", r.OK)
	if n := v.Partial(); n > 0 {
		s += fmt.Sprintf(", %d of them partial", n)
	}
	return s + failedSkipped(r.Failed, r.Skipped)
}

// Partial counts the OK items of the last run whose reason is a files sentence: the backups that stored the settings
// and not the files (#1197). The scheduled run writes that reason (fleetrun partialReason); an item from before has none
// and is not counted. Only an OK item counts, so a failed or skipped one that carried such a text stays what it is.
func (v fleetView) Partial() int {
	if v.Run == nil {
		return 0
	}
	n := 0
	for _, it := range v.Run.Items {
		if it.Outcome == model.BackupOutcomeOK && backup.FilesPartial(it.Reason) {
			n++
		}
	}
	return n
}

func failedSkipped(failed, skipped int) string {
	var s string
	if failed > 0 {
		s += fmt.Sprintf(" · %d failed", failed)
	}
	if skipped > 0 {
		s += fmt.Sprintf(" · %d skipped", skipped)
	}
	return s
}

// SortHref is the table's own address with the filter kept and the sort set; a second click on the
// current column reverses it.
func (v fleetView) SortHref(col string) string {
	dir := "asc"
	if v.Sort == col && v.Dir == "asc" {
		dir = "desc"
	}
	q := v.withBar(url.Values{"filter": {v.Filter}, "sort": {col}, "dir": {dir}}) // a new order starts at the first page
	if v.Pager.Size != v.PerDef {
		q.Set("per", strconv.Itoa(v.Pager.Size))
	}
	return v.Base + fleetPath + "?" + q.Encode()
}

// LiveHref is the address the Devices card reloads itself from (#950): this page with the filter in effect, the sort
// and the page the reader is on. The filter is always spelled out, so a refresh that finds nothing left to look at
// stays on that list instead of falling to All. The notice of a save (ok=) is not kept, or every refresh would show
// it again.
func (v fleetView) LiveHref() string {
	q := v.withBar(url.Values{"filter": {v.Filter}, "sort": {v.Sort}, "dir": {v.Dir}, "page": {strconv.Itoa(v.Pager.Page)}, "per": {strconv.Itoa(v.Pager.Size)}})
	return v.Base + fleetPath + "?" + q.Encode()
}

// LiveOOB names what the same reload replaces besides the Devices card: the cards a backup run changes (Last
// run, Storage), Prune now's dialog, which is built from the same plan as the Storage card, and for an admin
// the ids Back up all now posts. The reload carries no nothing=, so it also empties the banner of a nothing-to-do
// answer (bk-notice): a state it announced ("nothing to prune") cannot outlive the change that ended it. The
// schedule, the deleted devices' backups and the unreferenced files hold a draft, an open fold or a form of their
// own and are never swapped. Each id is on the page once, empty or not, so the swap always finds it.
func (v fleetView) LiveOOB() string {
	ids := "card-lastrun,card-storage,bk-prune,bk-notice"
	if v.Admin {
		ids += ",bk-all"
	}
	return ids
}

// SortClass and AriaSort mark the sorted column.
func (v fleetView) SortClass(col string) string {
	switch {
	case v.Sort != col:
		return "sortlink"
	case v.Dir == "asc":
		return "sortlink is-asc"
	}
	return "sortlink is-desc"
}

func (v fleetView) AriaSort(col string) string {
	switch {
	case v.Sort != col:
		return "none"
	case v.Dir == "asc":
		return "ascending"
	}
	return "descending"
}

// TotalsLine is the Storage card's line of totals: "38 backups · 80.0 KiB · 8 kept (never pruned)". The devices without
// a backup follow it as a link (the template), so the one line says what the four tiles did (#1127).
func (v fleetView) TotalsLine() string {
	s := plural(v.Runs, "backup") + " · " + v.Size
	if v.Kept > 0 {
		s += fmt.Sprintf(" · %d kept (never pruned)", v.Kept)
	}
	return s
}

// AllHref is the table with every device, whatever the page is on.
func (v fleetView) AllHref() string { return v.Base + fleetPath + "?filter=" + fleetAll }

// EmptyText is the line under the chips of a list with no device in it: a filter that nothing matches any more
// (a bookmark, the notification's link, a refresh after the last one was backed up) says so.
func (v fleetView) EmptyText() string {
	if v.Filter == fleetAttention {
		return "No device needs attention."
	}
	return "No device matches this filter."
}

// AllTitle explains what "Back up all now" leaves out.
func (v fleetView) AllTitle() string {
	if v.SkippedNow == 0 {
		return "Backs up every device."
	}
	return "Backs up every device except the " + strconv.Itoa(v.SkippedNow) + " that would be skipped (offline or never answered)."
}
