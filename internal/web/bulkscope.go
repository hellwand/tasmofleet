package web

import (
	"cmp"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The bulk action pages of design v2 (WP P7, prototype screen "bulk"): one scope page for every
// action of the bulk bar (the selected devices with who is skipped, the options of the action in
// an aside, the run button) and one result page (Succeeded / Failed / Skipped tiles, a row per
// device). The selection is the scope: there is no "all devices" choice, and nothing runs without
// devices posted from the list (the bar's "Select all N" selects the whole fleet).

type bulkKind string

const (
	bulkCmd     bulkKind = "cmd"
	bulkBackup  bulkKind = "backup"
	bulkRestart bulkKind = "restart"
	bulkOn      bulkKind = "on"
	bulkOff     bulkKind = "off"
)

// bulkWords are the prototype's words per action (KM in design/v2/template.html): page title,
// subtitle, the title of the finished result.
var bulkWords = map[bulkKind][3]string{
	bulkCmd:     {"Send a console command", "Runs the command on each device and collects every response.", "Command finished"},
	bulkBackup:  {"Back up devices", "Downloads each device’s configuration and stores it with a label.", "Backups finished"},
	bulkRestart: {"Restart devices", "Each device reboots.", "Restart finished"},
	bulkOn:      {"Power on", "Switches the relays of each device on.", "Power on finished"},
	bulkOff:     {"Power off", "Switches the relays of each device off.", "Power off finished"},
}

// bulkVerbs are the run button's whole labels per action: the sentence for one device, and the format (the count
// as its one placeholder) for any other number.
var bulkVerbs = map[bulkKind][2]string{
	bulkCmd:     {"Send to 1 device", "Send to %d devices"},
	bulkBackup:  {"Back up 1 device", "Back up %d devices"},
	bulkRestart: {"Restart 1 device", "Restart %d devices"},
	bulkOn:      {"Switch on 1 device", "Switch on %d devices"},
	bulkOff:     {"Power off 1 device", "Power off %d devices"},
}

// bulkRunning is the result's title while the transaction still runs.
var bulkRunning = map[bulkKind]string{bulkCmd: "Command running", bulkBackup: "Backups running", bulkRestart: "Restart running"}

// bulkRow is one selected device on the scope page.
type bulkRow struct {
	ID                 model.DeviceID
	Name, Addr, Status string
	Tone               ui.Tone
	Skip               bool // not online: nothing is sent to it
}

// bulkScopeView is the scope page of one bulk action.
type bulkScopeView struct {
	Kind        bulkKind
	Base, CSRF  string
	Self        string // the scope route: "Remove" posts the form here without the device
	Run         string // the form's action
	Rows        []bulkRow
	RunN, SkipN int
	Token       string // restart: the server-held command and devices the run takes
	Error       string // the action cannot run as posted (banner)
	// Send command
	Command, CommandError string
	Wait, Serial          bool
	// Back up
	Label string
	Keep  bool
	// ACL shows the broker ACL notice: backups travel over MQTT when a broker is configured (#840).
	ACL bool
	// Left are the devices "Back up all now" left out (skipped by the fleet rule) with their reason;
	// LeftIDs are posted back so the list survives a removed row (#409).
	Left    []leftItem
	LeftIDs []model.DeviceID
	// Restart
	Parallel int
	// Power on / off
	Action  string // ON or OFF
	Relay   string // "all" or "1"
	Stagger bool
}

func (v bulkScopeView) Title() string { return bulkWords[v.Kind][0] }
func (v bulkScopeView) Sub() string   { return bulkWords[v.Kind][1] }

// Verb is the run button: "Send to 6 devices".
func (v bulkScopeView) Verb() string {
	if v.RunN == 1 {
		return bulkVerbs[v.Kind][0]
	}
	return fmt.Sprintf(bulkVerbs[v.Kind][1], v.RunN)
}

// Destructive says whether the run button is danger-solid: Restart and Power off interrupt what the devices do
// (#1093); sending a command, backing up and powering on are not.
func (v bulkScopeView) Destructive() bool { return v.Kind == bulkRestart || v.Kind == bulkOff }

// Summary is the line above the run button: "6 devices run · 2 skipped".
func (v bulkScopeView) Summary() string {
	return fmt.Sprintf("%s run · %d skipped", plural(v.RunN, "device"), v.SkipN)
}

// SkipNote is the one sentence that says who is left out when some devices are not reachable: the bulk dialog
// shows it (the scope page has the "Will be skipped" badge of each row and the summary line instead, #1145).
// "Not reachable now" covers the devices that are offline or unknown and the ones whose HTTP API is off with no
// other way to them, which bulkScope counts the same.
func (v bulkScopeView) SkipNote() string {
	if v.SkipN == 1 {
		return "1 device is skipped: not reachable now."
	}
	return fmt.Sprintf("%d devices are skipped: not reachable now.", v.SkipN)
}

// scopeKey is the sort key of a device name on a scope page (#1188): lower case, with the umlauts and the
// common Latin accents folded to their base letter, so "Lüftung" sorts under L and "lüftung" next to
// "Lueftung" neighbours instead of after Z. golang.org/x/text/collate is not in the spec's dependency list, so
// this is a deliberate simple key, not full locale collation (ß is "ss", ligatures and other scripts fall back
// to their code point order).
var scopeKey = strings.NewReplacer(
	"ä", "a", "ö", "o", "ü", "u", "ß", "ss", "à", "a", "á", "a", "â", "a", "ã", "a", "å", "a",
	"è", "e", "é", "e", "ê", "e", "ë", "e", "ì", "i", "í", "i", "î", "i", "ï", "i",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ù", "u", "ú", "u", "û", "u", "ç", "c", "ñ", "n", "ý", "y",
)

// scopeLess orders two devices for a scope page: by folded name, then by address (numerically for IPs, so
// .9 comes before .10), then port and ID so the order never depends on the posted order.
func scopeLess(a, b model.Device) int {
	if c := strings.Compare(scopeKey.Replace(strings.ToLower(a.Name)), scopeKey.Replace(strings.ToLower(b.Name))); c != 0 {
		return c
	}
	if ia, err := netip.ParseAddr(a.Address); err == nil {
		if ib, err := netip.ParseAddr(b.Address); err == nil {
			if c := ia.Compare(ib); c != 0 {
				return c
			}
		}
	}
	return cmp.Or(strings.Compare(a.Address, b.Address), cmp.Compare(a.Port, b.Port), cmp.Compare(a.ID, b.ID))
}

// bulkScope builds the scope page from the posted devices, sorted by name (#1188; the posted order is
// the list's sort or the device ID order, and "Change selection" must not shuffle it). A device that no longer exists is left out; a device
// that is not online is listed and skipped. "drop" removes one device ("×" on a row).
func (h *handler) bulkScope(r *http.Request, kind bulkKind, self, run string) (bulkScopeView, []model.DeviceID, error) {
	v := h.view(r, "", "devices", nil)
	sv := bulkScopeView{Kind: kind, Base: v.Base, CSRF: v.CSRF, Self: v.Base + self, Run: v.Base + run}
	ids := h.formIDs(r)
	if drop, err := strconv.ParseInt(r.PostFormValue("drop"), 10, 64); err == nil {
		kept := ids[:0]
		for _, id := range ids {
			if id != model.DeviceID(drop) {
				kept = append(kept, id)
			}
		}
		ids = kept
	}
	devs, err := h.d.Inventory.List(r.Context())
	if err != nil {
		return sv, nil, err
	}
	byID := make(map[model.DeviceID]model.Device, len(devs))
	for _, d := range devs {
		byID[d.ID] = d
	}
	slices.SortStableFunc(ids, func(a, b model.DeviceID) int { return scopeLess(byID[a], byID[b]) }) // an unknown id sorts first and is left out below
	act := bulkAction(kind)
	if cmd := r.PostFormValue("command"); kind == bulkCmd && strings.TrimSpace(cmd) != "" {
		act = transport.CommandAction(cmd) // a read needs only a way to read, not the strict rule of writes
	} else if kind == bulkCmd {
		act = transport.ActCommands // no command typed yet: the scope page does not judge by the write rule
	}
	var ready []model.DeviceID
	for _, id := range ids {
		d, ok := byID[id]
		if !ok {
			continue
		}
		st := h.d.Health.Get(id).State
		row := bulkRow{ID: id, Name: d.Name, Addr: d.Address, Status: label(st), Tone: healthTone(st)}
		if d.Port != 0 {
			row.Addr += ":" + strconv.Itoa(d.Port)
		}
		hl := h.d.Health.Get(id)
		if reachableNow(st) && hl.APIOff() && h.apiOffBlock(r.Context(), id, act) != "" {
			row.Status, row.Tone = "HTTP API off", ui.ToneWarn // online, but nothing can carry the action (#447)
			row.Skip = true
			sv.SkipN++
		} else if reachableNow(st) {
			ready = append(ready, id)
		} else {
			row.Skip = true
			sv.SkipN++
		}
		sv.Rows = append(sv.Rows, row)
	}
	sv.RunN = len(ready)
	if kind == bulkBackup {
		if err := h.bulkLeftOut(r, &sv); err != nil {
			return sv, nil, err
		}
	}
	if len(sv.Rows) == 0 {
		sv.Error = "Select the devices in the device list first."
	} else if sv.RunN == 0 {
		sv.Error = "None of the devices is online."
	}
	return sv, ready, nil
}

// bulkLeftOut names the devices a "Back up all now" left out: the posted `left` ids that the fleet
// overview says a run would skip, with the reason. Other ids are ignored, so the list can only say
// what the fleet rule says.
func (h *handler) bulkLeftOut(r *http.Request, sv *bulkScopeView) error {
	if h.d.BackupFleet == nil {
		return nil
	}
	var want []model.DeviceID
	for _, v := range r.PostForm["left"] {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			want = append(want, model.DeviceID(n))
		}
	}
	if len(want) == 0 {
		return nil
	}
	rows, err := h.d.BackupFleet.Overview(r.Context())
	if err != nil {
		return err
	}
	for _, id := range want {
		for _, row := range rows {
			if row.DeviceID == id && row.SkipReason != "" && !slices.Contains(sv.LeftIDs, id) {
				sv.LeftIDs = append(sv.LeftIDs, id)
				w := newWhy(h.d.Clock.Now(), row.SkipReason, row.SkipSince)
				sv.Left = append(sv.Left, leftItem{Name: row.Name, Reason: w.Reason, Since: w.Since, SinceText: w.SinceText, SinceFull: w.SinceFull})
			}
		}
	}
	return nil
}

// firstVisit reports whether the scope page is opened from the bar: its form always posts
// opts=1, so an option left unchecked there stays unchecked on a redraw.
func firstVisit(r *http.Request) bool { return r.PostFormValue("opts") == "" }

// dropping reports whether the post is a "×" on a row, which only redraws the scope page.
func dropping(r *http.Request) bool { return r.PostFormValue("drop") != "" }

// dialogAsked reports whether the post is the bulk bar asking for its dialog (#1145). Such a post only draws a
// question: it never switches or runs anything, whatever else it carries (a stale or forged confirm=1 included).
func dialogAsked(r *http.Request) bool { return r.PostFormValue("dialog") == "1" }

// answerDialog draws the bulk dialog when the bar's htmx request asked for it and reports whether it did. A post
// that carries the flag without htmx (a replayed form) gets the scope page, which is a question as well.
func (h *handler) answerDialog(w http.ResponseWriter, r *http.Request, sv bulkScopeView) bool {
	if !dialogAsked(r) || r.Header.Get("HX-Request") == "" {
		return false
	}
	h.component(w, r, http.StatusOK, bulkDialog(sv))
	return true
}

// showBulkScope renders the scope page; a page that cannot run answers 422.
func (h *handler) showBulkScope(w http.ResponseWriter, r *http.Request, sv bulkScopeView) {
	status := http.StatusOK
	if sv.Error != "" || sv.CommandError != "" {
		status = http.StatusUnprocessableEntity
	}
	v := h.view(r, bulkTitle, "devices", nil)
	v.Crumbs = bulkCrumbs
	h.show(w, r, status, "bulk_scope", v, bulkScopePage(sv))
}

// bulkTitle names every bulk page in the window title and the phone header (the prototype's TITLE).
const bulkTitle = "Bulk action"

// bulkCrumbs is the end of the trail of the bulk pages: Devices / List / Bulk action (#1000).
var bulkCrumbs = []ui.Crumb{{Label: "Bulk action"}}

// healthTone is the dot of a device's health: online green, offline red, the rest grey.
func healthTone(st model.HealthState) ui.Tone {
	switch st {
	case model.HealthOnline:
		return ui.ToneOK
	case model.HealthOffline, model.HealthAuthFailed:
		return ui.ToneDanger
	case model.HealthStale:
		return ui.ToneWarn
	case model.HealthUnknown:
	}
	return ui.ToneNeutral
}

// bulkAction is the path an action of a bulk kind needs: the backup's, else a change (power, restart, a command).
func bulkAction(k bulkKind) transport.Action {
	if k == bulkBackup {
		return transport.ActBackup
	}
	return transport.ActWrites
}

// skippedReason is the result line of a device that got nothing because it was not online, or because its HTTP
// API is off and nothing else reaches it (#447).
func skippedReason(hl model.Health) string {
	if reachableNow(hl.State) && hl.APIOff() {
		return apiOffName + ". Not attempted. " + apiOffFix
	}
	switch hl.State {
	case model.HealthOffline:
		return "Offline. Not attempted."
	case model.HealthUnknown:
		return "Has never answered. Not attempted."
	case model.HealthOnline, model.HealthStale, model.HealthAuthFailed:
	}
	return label(hl.State) + ". Not attempted."
}

// bulkResultRow is one device of the result page.
type bulkResultRow struct {
	Name, Addr, Label, Detail string
	DeviceID                  model.DeviceID // shown as a muted #N after the name on a backup run (#993)
	Href                      string         // the device's page; "" when the device no longer exists
	Group                     string         // the tile the row is counted in (bulkGroup*); "" while queued or running
	// Reply is the device's raw answer, offered behind "Show reply" next to the words of Detail (#1131); "" when
	// there is nothing to add to the words, or while the batch runs (the page reloads itself then).
	Reply string
	Tone  ui.Tone
	// SetPWHref is the device's MQTT password form on a failed backup while only a usable MQTT password would let MQTT
	// carry it (#997); "" otherwise.
	SetPWHref string
}

// The groups of the result tiles; a tile's click shows only its group (?show=). A row's group is
// set where its label is set and its tile counted, so the list and the counts cannot drift apart.
const (
	bulkGroupOK      = "ok"
	bulkGroupFailed  = "failed"
	bulkGroupSkipped = "skipped"
)

// bulkResultView is the result page of a bulk action.
type bulkResultView struct {
	Kind                bulkKind
	Base                string
	Self                string // the page's own URL while it refreshes; "" when finished
	Running             bool
	Command             string // Send command: the redacted command line
	HistoryAdd          string // Send command: the command the browser may keep for Arrow Up ("" keeps nothing)
	When                time.Time
	Took, By            string
	Batch               model.BatchID // 0: no transaction (power is switched in the request)
	OK, Failed, Skipped int
	Cancelled           int // counted in Failed too (the tile), named apart in the header
	Rows                []bulkResultRow
	CanRetry            bool
	HideAudit           bool   // Simple mode (#1051) and a role that cannot open /audit leave out the Audit log button
	Filter              string // the group the list shows ("" all of them)
	TilePath            string // the page's own path for the tile links; "" (power: a POST) makes plain tiles
	TileQuery           url.Values
}

// TileHref is the link of a tile: the list filtered to its group, or back to every device when
// the tile is the active one. "" when the tile is no link (no page to link to, or nothing to show).
func (v bulkResultView) TileHref(group string, n int) string {
	if v.TilePath == "" || (n == 0 && v.Filter != group) {
		return ""
	}
	q := url.Values{}
	for k, vs := range v.TileQuery {
		q[k] = vs
	}
	if v.Filter != group {
		q.Set("show", group)
	}
	if len(q) == 0 {
		return v.TilePath
	}
	return v.TilePath + "?" + q.Encode()
}

// AllHref is the list without a filter.
func (v bulkResultView) AllHref() string {
	return v.TileHref(v.Filter, 1)
}

// ShownRows are the rows of the active filter.
func (v bulkResultView) ShownRows() []bulkResultRow {
	if v.Filter == "" {
		return v.Rows
	}
	var out []bulkResultRow
	for _, r := range v.Rows {
		if r.Group == v.Filter {
			out = append(out, r)
		}
	}
	return out
}

// bulkFilter is the ?show= of the result page; an unknown value shows every device.
func bulkFilter(s string) string {
	switch s {
	case bulkGroupOK, bulkGroupFailed, bulkGroupSkipped:
		return s
	}
	return ""
}

func (v bulkResultView) Title() string {
	if v.Running {
		return bulkRunning[v.Kind]
	}
	return bulkWords[v.Kind][2]
}

// State is the badge beside the title. A run in which nothing failed has none: the title says it is over and the
// tiles count what happened, so "Succeeded" there would be the same news a third time (#1131), and a run that only
// skipped devices must not claim it.
func (v bulkResultView) State() (ui.Tone, string) {
	switch {
	case v.Running:
		return ui.ToneAccent, "Running"
	case v.Failed > 0 && v.OK == 0 && v.Cancelled == 0:
		return ui.ToneDanger, label(model.JobFailed)
	case v.Failed > 0 && v.OK == 0 && v.Cancelled == v.Failed:
		return ui.ToneDanger, label(model.JobCancelled)
	case v.Failed > 0:
		return ui.ToneDanger, resultCounts(v.OK, v.Failed-v.Cancelled, v.Cancelled)
	}
	return ui.ToneOK, ""
}

// resultURL is the result page of a bulk transaction. It carries the posted devices in their
// order: the page lists them so, and the ones without a job in the transaction (not online, so
// never started) as skipped.
func resultURL(batch model.BatchID, posted []model.DeviceID) string {
	q := url.Values{}
	for _, id := range posted {
		q.Add("id", strconv.FormatInt(int64(id), 10))
	}
	u := "/devices/bulk/result/" + strconv.FormatInt(int64(batch), 10)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// bulkResult shows a bulk transaction (Send command, Back up, Restart) the way the prototype
// shows a finished bulk action, refreshing itself while it runs. The transaction page keeps the
// full per-device log.
func (h *handler) bulkResult(w http.ResponseWriter, r *http.Request) {
	p, ok := h.batchData(w, r)
	if !ok {
		return
	}
	first := p.Jobs[0].Job
	kind := bulkCmd
	switch {
	case first.IsBackup():
		kind = bulkBackup
	case first.IsCommand() && first.Commands == restartCommand:
		kind = bulkRestart
	case !first.IsCommand():
		h.notFoundBatch(w, r) // an update or Make compliant: the transaction page shows it
		return
	}
	started, end := first.CreatedAt, first.UpdatedAt
	for _, j := range p.Jobs {
		if j.Job.CreatedAt.Before(started) {
			started = j.Job.CreatedAt
		}
		if j.Job.UpdatedAt.After(end) {
			end = j.Job.UpdatedAt
		}
	}
	if p.Active {
		end = h.d.Clock.Now()
	}
	v := h.view(r, "", "devices", nil)
	rv := bulkResultView{
		Kind: kind, Base: v.Base, Running: p.Active, Batch: p.Batch, When: started,
		Took: humanDuration(end.Sub(started).Round(time.Second)), By: h.pr.Text(p.By),
		CanRetry: !p.Active && p.Failed+p.Canceled > 0 && v.IsAdmin, HideAudit: v.Simple,
	}
	if kind == bulkCmd {
		rv.Command = strings.TrimPrefix(txTarget(first), "Send ") // the redacted command
		if r.URL.Query().Get("sent") == "1" {                     // only the page the person's own send led to; later visits add nothing
			rv.HistoryAdd = historyText(rv.Command)
		}
	}
	q := r.URL.Query()
	q.Del("sent") // a refresh or a tile's click is not a send
	if rv.Running {
		rv.Self = v.Base + r.URL.Path // handlers see the path below the base
		if len(q) > 0 {
			rv.Self += "?" + q.Encode() // keeps the filter too
		}
	}
	rv.Filter = bulkFilter(q.Get("show"))
	q.Del("show")
	rv.TilePath, rv.TileQuery = v.Base+r.URL.Path, q
	byDev := map[model.DeviceID]bulkResultRow{}
	jobOf := map[model.DeviceID]model.JobID{}
	var order []model.DeviceID
	for _, j := range p.Jobs {
		byDev[j.Job.DeviceID] = h.jobResultRow(r, j, &rv)
		jobOf[j.Job.DeviceID] = j.Job.ID
		order = append(order, j.Job.DeviceID)
	}
	if kind == bulkBackup && v.IsAdmin { // the password form is admin only, like this page
		var failed []model.DeviceID
		for id, row := range byDev {
			if row.Label == "Failed" {
				failed = append(failed, id)
			}
		}
		for id := range h.needBackupPassword(r.Context(), failed) {
			row := byDev[id]
			row.SetPWHref = v.Base + setPasswordPath(id)
			byDev[id] = row
		}
	}
	if kind == bulkBackup {
		// A backup starts its devices in name order (the engine takes jobs by job ID, and they are created in that
		// order, #993), so the rows follow the job IDs whatever order the ids were posted in. Posted devices that got
		// no job (the Skipped rows) follow the started ones in posted order.
		slices.SortFunc(order, func(a, b model.DeviceID) int { return cmp.Compare(jobOf[a], jobOf[b]) })
		for _, id := range h.formIDs(r) {
			if !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
	} else {
		slices.Sort(order) // the device ID order, then the posted order below
		if posted := h.formIDs(r); len(posted) > 0 {
			for _, id := range order {
				if !slices.Contains(posted, id) {
					posted = append(posted, id)
				}
			}
			order = posted
		}
	}
	for _, id := range order {
		if row, ok := byDev[id]; ok {
			rv.Rows = append(rv.Rows, row)
			continue
		}
		d, err := h.d.Inventory.Get(r.Context(), id)
		if err != nil {
			continue
		}
		rv.Rows = append(rv.Rows, bulkResultRow{Name: d.Name, DeviceID: id, Addr: d.Address, Href: v.Base + "/devices/" + devStr(id), Label: "Skipped", Group: bulkGroupSkipped, Tone: ui.ToneNeutral, Detail: skippedReason(h.d.Health.Get(id))})
		rv.Skipped++
	}
	sortResultRows(rv.Rows, !rv.Running)
	v.Title, v.Crumbs, v.Live = bulkTitle, bulkCrumbs, true
	h.show(w, r, http.StatusOK, "bulk_result", v, bulkResultPage(rv))
}

// jobResultRow is the result row of one device's job; it counts the job in the tiles.
func (h *handler) jobResultRow(r *http.Request, j jobView, rv *bulkResultView) bulkResultRow {
	row := bulkResultRow{Name: j.Device, DeviceID: j.Job.DeviceID}
	reply := ""
	if evs, err := h.d.Jobs.JobEvents(r.Context(), j.Job.ID); err == nil && len(evs) > 0 {
		last := evs[len(evs)-1]
		row.Detail = eventText(last, j.Job, h.pr, eventStageMinimal(evs, len(evs)-1, j.Job))
		if last.Detail != "" && last.Event != "cancel" { // a cancel's detail is a subject id; eventText names the person
			row.Detail = last.Detail // the device's reply or the reason, without the step's name
			reply = last.Detail
		}
	}
	if d, err := h.d.Inventory.Get(r.Context(), j.Job.DeviceID); err == nil {
		row.Addr, row.Href = d.Address, rv.Base+"/devices/"+devStr(j.Job.DeviceID)
	}
	switch j.Job.State { //nolint:exhaustive // every other state is a running step
	case model.JobSucceeded:
		row.Label, row.Tone, row.Group = "Succeeded", ui.ToneOK, bulkGroupOK
		rv.OK++
		if j.Job.IsCommand() { // a backup's detail is already a sentence
			var raw string
			row.Detail, raw = commandResultText(j.Job.Commands, reply)
			if !rv.Running { // a running page reloads itself every few seconds and would close the disclosure
				row.Reply = raw
			}
		}
	case model.JobFailed:
		row.Label, row.Tone, row.Group = "Failed", ui.ToneDanger, bulkGroupFailed
		rv.Failed++
		if row.Detail == "" {
			row.Detail = humanReason(j.Job.LastError)
		}
	case model.JobCancelled:
		row.Label, row.Tone, row.Group = "Cancelled", ui.ToneNeutral, bulkGroupFailed // counted in the Failed tile
		rv.Failed++
		rv.Cancelled++
	case model.JobQueued:
		row.Label, row.Tone = label(model.JobQueued), ui.ToneNeutral
	case model.JobScheduled:
		row.Label, row.Tone = "Planned", ui.ToneNeutral // waits for its start (#604)
	default:
		// The device's reply of an earlier step is not shown while the job still runs: the
		// row would say "Running" next to a finished answer. The step in progress is.
		row.Label, row.Tone = "Running", ui.ToneAccent
		if j.StepLabel != "" {
			row.Detail = j.StepLabel
		}
	}
	return row
}

// The words a succeeded command or restart row says about what the device did (#1131).
const (
	wordDone            = "Done"
	wordSettingsChanged = "Settings changed"
)

// commandResultText turns the device's reply to cmd into the row's detail in words, and gives back the raw reply
// when it adds something behind "Show reply". What the command IS decides, not the shape of the reply: a query
// (cmdpolicy.ReportsOnly; Status 0 is one in effect, only its confirmation makes it an admin command) shows the
// answer the person asked for as it is; a reply without values, or any answer to an operator action (Power,
// Restart 1, which answers {"Restart":"Restarting"}), reads "Done"; any other command answered with values
// changed settings. A Backlog also reads "Done": the device answers it with the merged replies of its parts
// (mqttcmd/backlog.go), cmdpolicy classes every Backlog as a change whatever its parts do, and "Backlog Power1
// off; Delay 10; Power1 on" changed no setting. Its merged reply is behind "Show reply". cmdpolicy reads the
// command, so this does not parse it a second time (P7). Known limit: a Status 12 or higher is classed as a
// change by cmdpolicy and reads "Settings changed"; the reply behind "Show reply" is the answer.
func commandResultText(cmd, reply string) (detail, raw string) {
	reply = strings.TrimSpace(reply)
	if reply == "" || reply == "{}" {
		return wordDone, ""
	}
	if cmdpolicy.ReportsOnly(cmd) || cmdpolicy.RunsStatus0(cmd) {
		return reply, ""
	}
	if v, err := cmdpolicy.Classify(cmd); err == nil && (v.Class == cmdpolicy.ClassOperator || strings.EqualFold(v.Name, "Backlog")) {
		return wordDone, reply
	}
	return wordSettingsChanged, reply
}

// outcomeRank orders the rows of a finished result: what needs attention first (#1339). A cancelled device is
// counted as failed, like its tile; a row without a group (still queued or running) goes last.
func outcomeRank(group string) int {
	switch group {
	case bulkGroupFailed:
		return 0
	case bulkGroupSkipped:
		return 1
	case bulkGroupOK:
		return 2
	}
	return 3
}

// sortResultRows lists a finished result's rows failed, skipped, succeeded, each by name (scopeKey, #1188), so a
// run of 48 devices does not bury the three that need attention. While the batch runs the rows keep the order they
// have (posted, or the start order of a backup): rows that jump around under a person who watches progress are
// worse than any order. Stable, so equal names keep their order.
func sortResultRows(rows []bulkResultRow, finished bool) {
	if !finished {
		return
	}
	key := func(r bulkResultRow) string { return scopeKey.Replace(strings.ToLower(r.Name)) }
	slices.SortStableFunc(rows, func(a, b bulkResultRow) int {
		return cmp.Or(cmp.Compare(outcomeRank(a.Group), outcomeRank(b.Group)), strings.Compare(key(a), key(b)))
	})
}

// verbKind is the run button's kind: danger-solid for an action that interrupts devices, else primary.
func (v bulkScopeView) verbKind() string {
	if v.Destructive() {
		return "danger-solid"
	}
	return "primary"
}
