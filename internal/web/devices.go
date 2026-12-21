package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/fleetstatus"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/stability"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// healthStates is the display order of the health states.
var healthStates = []model.HealthState{
	model.HealthOnline, model.HealthStale, model.HealthOffline, model.HealthAuthFailed, model.HealthUnknown,
}

// vitals are the uptime, Wi-Fi and restart cells of a row.
type vitals struct {
	Uptime  string    // compact, "12h 55m"
	Restart time.Time // zero when unknown
	RSSI    int       // percent, 0 unknown
	Bars    int       // 0..4
	DBm     int       // approximate, from the percentage
	// WifiW is the filled width of the 34 px signal bar (the prototype's scale: -92 dBm empty,
	// about -40 dBm full, at least a sliver), WifiOK a signal above -70 dBm (green, else amber).
	WifiW  int
	WifiOK bool
	// Down: the device stopped answering (offline, wrong password); Seen is when it last answered,
	// shown in the Uptime column instead of the uptime ("seen 3h ago", the prototype's).
	Down bool
	Seen time.Time
}

type deviceRow struct {
	Device  model.Device
	Health  model.Health
	Minimal bool
	// PollsFailed: the tracker says Offline, although the list shows the device Unknown because it never answered
	// (shownHealth). The update picker keeps it unselectable: its polls fail, a version read over MQTT does not change that.
	PollsFailed bool
	Vitals      vitals
	Power       powerCell
	// Outdated and Deviations are set by fleetFacts.annotate on the device
	// list and the dashboard only (N7); elsewhere they stay zero.
	// ViaMQTT: commands to the device go over MQTT now (Paths.Commands is MQTT), the "MQTT" marker.
	ViaMQTT    bool
	Outdated   bool   // a newer stable release is in the cached feed
	UpdateTo   string // that release, "Update 16.2.0" in the list (set with Outdated)
	Deviations int    // policy values that differ from a rule
	NoBackup   bool   // no backup run (set by annotateBackups on the device list only)
	// Stab is the stability verdict of an online device (annotateStability); nil = not judged.
	Stab *stability.Result
	// Status is what the tile of its location counts the device as (#1768), set on the device list only.
	Status fleetstatus.Status
	// Location is the name of the device's location (#1341), set on the device list only (devicesPageData).
	Location string
}

type rowsData struct {
	Base    string
	Admin   bool // Restart and Delete in the row menu
	Console bool // Console and Restart need the command service
	Select  bool
	Rows    []deviceRow
	None    bool         // the inventory is empty (not just filtered to nothing)
	AddHref string       // where Add devices leads for an admin, empty for everyone else
	Simple  bool         // Simple mode (#1051): no policy badge; the one rule is devs
	Filter  deviceFilter // the page's filter and sort, for the links of the Tags and Location columns
	Sort    tableSort
	// Groups are the location headings of a list grouped by location (#1732), by the index of the row they stand
	// before; nil when the list is not grouped.
	Groups map[int]ui.GroupData
}

// tagHref is the list narrowed to one tag, from the Tags column: the page's search, selects, chip and sort stay, the
// tag is the one clicked. Unlike chipHref it keeps the health filter: a tag is no status filter, so a click narrows
// the view the person is looking at. It sets the same ?tag= as the Tag select of the filter bar.
func (d rowsData) tagHref(tag string) string {
	f := d.Filter
	f.Tag = tag
	return d.Base + "/devices?" + d.Sort.values(f.values()).Encode()
}

// locationHref is the list narrowed to one location, from the Location column: like tagHref it keeps everything else.
func (d rowsData) locationHref(id model.LocationID) string {
	f := d.Filter
	f.Loc = id
	return d.Base + "/devices?" + d.Sort.values(f.values()).Encode()
}

// badges are the reasons of a warning beside the policy badge (#1768), none in Simple mode.
func (d rowsData) badges(r deviceRow) []ui.BadgeData {
	if d.Simple {
		return nil
	}
	return statusBadges(r.Status)
}

// devs is how many policy deviations the row's badge counts: none in Simple mode (#1051), which leaves the badge out
// of the table and of the phone cards. The one place that rule lives; the row's Deviations itself stays the data.
func (d rowsData) devs(r deviceRow) int {
	if d.Simple {
		return 0
	}
	return r.Deviations
}

type deviceFilter struct {
	Q, Health, Family, Tag, Chip string
	Env                          model.Environment // #1335: one of model.Environments or "" (envOf)
	Loc                          model.LocationID  // #1341: 0 for All
	Group                        string            // #1732: groupByLocation or "" (no grouping); no filter, it orders the rows
}

// groupByLocation is the one value of ?group=: the list in one block per location (#1732).
const groupByLocation = "location"

// groupOf reads ?group=: anything but "location" is no grouping.
func groupOf(s string) string {
	if s == groupByLocation {
		return s
	}
	return ""
}

type devicesPage struct {
	Filter   deviceFilter
	Query    string
	States   []model.HealthState
	Families []facet // the Chip select: every chip family in the fleet with its device count
	Tags     []facet
	Envs     []facet // the Environment select, in display order (#1335)
	Locs     []facet // the Location select; none draws none (locationFacets, #1341)
	Rows     []deviceRow
	RowsData rowsData
	Summary  fleetSummary // N7: Summary.Chips are the filter chips with their counts
	Sort     tableSort
	SortBase string // the page's URL with the filters, without the sort
	New      int    // discovered devices waiting for an admin (newDeviceCount): the count on Add devices
	// Groupable offers "Group by" (#1732): there is more than one location.
	Groupable bool
	// Table and Cards are the rendered device table and phone cards (devicelist.go).
	Table, Cards template.HTML
}

func (h *handler) rows(ctx context.Context) ([]deviceRow, error) {
	devs, err := h.d.Inventory.List(ctx)
	if err != nil {
		return nil, err
	}
	all := h.d.Health.All()
	minimal, _ := h.d.Health.(interface{ Minimal(model.DeviceID) bool })
	failing := h.failingHTTP(ctx, devs)
	out := make([]deviceRow, 0, len(devs))
	for _, d := range devs {
		hl, ok := all[d.ID]
		if !ok {
			hl = model.Health{DeviceID: d.ID, State: model.HealthUnknown}
		}
		polls := hl.State == model.HealthOffline
		hl = shownHealth(d, hl)
		r := deviceRow{Device: d, Health: hl, PollsFailed: polls, Vitals: vitalsOf(hl), Power: h.powerCellOf(httpx.BasePath(ctx), d.ID, hl)}
		if minimal != nil {
			r.Minimal = minimal.Minimal(d.ID)
		}
		if f, ok := failing[d.ID]; ok {
			r.ViaMQTT = transport.Choose(f).Commands == transport.MQTT
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Device.Name) < strings.ToLower(out[j].Device.Name)
	})
	return out, nil
}

// shownHealth is the health the device list, its chips, its counts and the dashboard show (design v2,
// P2): a device that never answered stays "Unknown" after its polls fail; "Offline" means it
// answered once and stopped. "Answered" is neverAnswered, the one definition: this run saw it, or
// an earlier run stored its identity. A version read over MQTT is not an answer (it sets Version,
// never DetectedAt), so it counts as never answered, on the badge, in ?health= and on the tiles
// alike (#1132). The health tracker itself is unchanged (alerts, bulk skips).
func shownHealth(d model.Device, hl model.Health) model.Health {
	if hl.State == model.HealthOffline && neverAnswered(d, hl) {
		hl.State = model.HealthUnknown
	}
	if hl.State == model.HealthOffline {
		hl.LastSeen = lastContact(d, hl)
	}
	return hl
}

// ShownHealth is shownHealth for the status of the fleet (#1343), so a location counts a device as the list shows it.
func ShownHealth(d model.Device, hl model.Health) model.Health { return shownHealth(d, hl) }

func vitalsOf(h model.Health) vitals {
	v := vitals{RSSI: h.RSSI, Restart: restartAt(h), Seen: h.LastSeen,
		Down: h.State == model.HealthOffline || h.State == model.HealthAuthFailed}
	if h.UptimeSec > 0 {
		v.Uptime = humanDuration(time.Duration(h.UptimeSec) * time.Second)
	}
	if h.RSSI > 0 {
		v.DBm = h.RSSI/2 - 100 // Tasmota maps -100..-50 dBm to 0..100 %
		v.Bars = min(4, (h.RSSI+24)/25)
		pct := max(6, min(100, int(math.Round(float64(v.DBm+92)*1.9))))
		v.WifiW = int(math.Round(float64(pct) * 34 / 100))
		v.WifiOK = v.DBm > -70
	}
	return v
}

// barFilter is the part of a device list's filter that the shared filter bar (listfilter.templ) holds: the search,
// the Chip, the Environment (#1335), the Location (#1341) and the Tag. It matches a stored device, so the device list and Device backups narrow
// by one rule.
type barFilter struct {
	Q, Family, Tag string
	Env            model.Environment // one of model.Environments or "" (envOf)
	Loc            model.LocationID  // 0 for All
}

func barFilterOf(q url.Values) barFilter {
	loc, _ := locID(q.Get("location")) // no id reads as All; an id no location has: knownLocation
	return barFilter{Q: strings.TrimSpace(q.Get("q")), Family: q.Get("family"), Tag: q.Get("tag"), Env: envOf(q.Get("environment")), Loc: loc}
}

// On says whether the bar narrows anything.
func (b barFilter) On() bool { return b != barFilter{} }

func (b barFilter) match(d model.Device) bool {
	if b.Q != "" {
		needle := strings.ToLower(b.Q)
		// every group topic too (#1005): the devices that listen on a group are found by its name
		hay := strings.ToLower(d.Name + " " + d.Address + " " + d.MAC + " " + d.Topic + " " + strings.Join(d.GroupTopics(), " "))
		if !strings.Contains(hay, needle) {
			return false
		}
	}
	if b.Family != "" && string(d.Identity.Family) != b.Family {
		return false
	}
	if b.Env != "" && d.Environment != b.Env {
		return false
	}
	if b.Loc != 0 && d.LocationID != b.Loc {
		return false
	}
	return b.Tag == "" || slices.Contains(d.Tags, b.Tag)
}

// values are the bar's parameters as they stand in an address.
func (b barFilter) values() url.Values {
	v := url.Values{}
	for k, s := range map[string]string{"q": b.Q, "family": b.Family, "tag": b.Tag, "environment": string(b.Env), "location": locParam(b.Loc)} {
		if s != "" {
			v.Set(k, s)
		}
	}
	return v
}

// facetCount tallies the options of the bar's Chip, Environment, Location and Tag selects, one device at a time: the device list and
// Device backups count the same way, over the same stored devices.
type facetCount struct {
	fams, tags map[string]int
	envs       map[model.Environment]int
	locs       map[model.LocationID]int
}

func newFacetCount() *facetCount {
	return &facetCount{fams: map[string]int{}, tags: map[string]int{}, envs: map[model.Environment]int{}, locs: map[model.LocationID]int{}}
}

func (c *facetCount) add(d model.Device) {
	if d.Identity.Family != model.ChipUnknown {
		c.fams[string(d.Identity.Family)]++
	}
	for _, t := range d.Tags {
		c.tags[t]++
	}
	if d.Environment.Valid() {
		c.envs[d.Environment]++
	}
	c.locs[d.LocationID]++
}

// options are the selects' options. Chip and Tag are sorted by value; the environments keep their display order
// (production, development, lab), the meaning order the Edit page and the column sort use, and only the ones a device has.
func (c *facetCount) options() (fams, tags, envs []facet) {
	for _, e := range model.Environments() {
		if n := c.envs[e]; n > 0 {
			envs = append(envs, facet{Value: string(e), Label: environmentLabel(e), N: n})
		}
	}
	return facets(c.fams, func(v string) string { return chipLabel(model.ChipFamily(v)) }), facets(c.tags, func(v string) string { return v }), envs
}

// locations is the options of the Location select (#1341): every location, also an empty one, in the order of the
// Locations page with its device count. None, and with it no select, while the home base is the only one and no location
// is asked for: a fleet in one place sees the bar it always had.
func (c *facetCount) locations(locs []model.Location, chosen model.LocationID) []facet {
	if len(locs) < 2 && chosen == 0 {
		return nil
	}
	out := make([]facet, 0, len(locs))
	for _, l := range locs {
		out = append(out, facet{Value: locIDText(l.ID), Label: l.Name, N: c.locs[l.ID]})
	}
	return out
}

func filterOf(q url.Values) deviceFilter {
	chip := q.Get("chip")
	// a chip that does not exist (an old ?chip=down link) reads as All, so All is marked and the stale key does not
	// travel with every later search
	if !slices.ContainsFunc(deviceChips, func(c chipCount) bool { return c.Key == chip }) {
		chip = ""
	}
	b := barFilterOf(q)
	return deviceFilter{Q: b.Q, Health: q.Get("health"), Family: b.Family, Tag: b.Tag, Env: b.Env, Loc: b.Loc, Chip: chip, Group: groupOf(q.Get("group"))}
}

func (f deviceFilter) match(r deviceRow) bool {
	if !(barFilter{Q: f.Q, Family: f.Family, Tag: f.Tag, Env: f.Env, Loc: f.Loc}).match(r.Device) {
		return false
	}
	if f.Health != "" && string(r.Health.State) != f.Health {
		return false
	}
	return chipMatch(f.Chip, r)
}

func (f deviceFilter) values() url.Values {
	v := url.Values{}
	for k, s := range map[string]string{"q": f.Q, "health": f.Health, "family": f.Family, "tag": f.Tag, "environment": string(f.Env), "location": locParam(f.Loc), "chip": f.Chip, "group": f.Group} {
		if s != "" {
			v.Set(k, s)
		}
	}
	return v
}

func (h *handler) devicesPageData(r *http.Request, v view) (devicesPage, error) {
	base := v.Base
	rows, err := h.rows(r.Context())
	if err != nil {
		return devicesPage{}, err
	}
	locs, err := h.locations(r.Context())
	if err != nil {
		return devicesPage{}, err
	}
	f := filterOf(r.URL.Query())
	f.Loc = filterLocation(r, locs, f.Loc)
	if len(locs) < 2 { // one place is no grouping: the select is not offered, and an old link does not travel on
		f.Group = ""
	}
	facts := h.fleetFacts(r.Context())
	facts.annotate(rows)
	h.annotateStability(r.Context(), rows)
	if err := h.annotateBackups(r.Context(), rows); err != nil {
		return devicesPage{}, err
	}
	if !v.Simple || f.Chip == chipRaised {
		if err := h.annotateStatus(r.Context(), rows, locs, facts); err != nil {
			if f.Chip == chipRaised { // the filter would show an empty list, as if all were well
				return devicesPage{}, err
			}
			h.log.WarnContext(r.Context(), "device list: status", "err", err)
		}
	}
	count := newFacetCount()
	var shown []deviceRow
	for _, row := range rows {
		count.add(row.Device)
		row.Location = locationName(locs, row.Device.LocationID)
		if f.match(row) {
			shown = append(shown, row)
		}
	}
	ts := h.sortOf(r, "devices", tableSort{Key: "name", Dir: "asc"})
	sortDevices(shown, ts)
	var groups map[int]ui.GroupData
	if f.Group != "" {
		groups = groupRows(shown, locs)
	}
	p := devicesPage{Groupable: len(locs) >= 2,
		Filter: f, Query: ts.values(f.values()).Encode(), Rows: shown, Sort: ts,
		RowsData: rowsData{Base: base, Select: h.d.DeviceCmd != nil, Rows: shown,
			Admin: v.IsAdmin, Console: h.d.DeviceCmd != nil, Simple: v.Simple, Filter: f, Sort: ts, Groups: groups},
	}
	p.RowsData.None = len(rows) == 0
	p.Summary = h.fleetSummaryFor(r.Context(), v, rows, facts)
	if _, ok := h.d.Backups.(BackupStorage); !ok { // nothing to filter on: no chip that is always 0
		p.Summary.Chips = slices.DeleteFunc(p.Summary.Chips, func(c chipCount) bool { return c.Key == chipNoBackup })
	}
	if p.Filter.Chip != chipRaised { // reached from a location tile: offered only while it is on, so the narrowed list has a visible reason
		p.Summary.Chips = slices.DeleteFunc(p.Summary.Chips, func(c chipCount) bool { return c.Key == chipRaised })
	}
	if v.Simple { // the chip's filter still works by its address (?chip=noncompliant); it is only not offered (#1051), unless it is on: then it stays, Current, so the narrowed list has a visible reason (All clears it)
		p.Summary.Chips = slices.DeleteFunc(p.Summary.Chips, func(c chipCount) bool { return c.Key == chipNonCompliant && p.Filter.Chip != chipNonCompliant })
	}
	if v.IsAdmin {
		p.RowsData.AddHref = base + "/devices/new"
	}
	p.SortBase = base + "/devices"
	if q := f.values().Encode(); q != "" {
		p.SortBase += "?" + q
	}
	p.States = append(p.States, healthStates...)
	p.Families, p.Tags, p.Envs = count.options()
	p.Locs = count.locations(locs, f.Loc)
	if err := h.deviceList(r.Context(), &p); err != nil {
		return devicesPage{}, err
	}
	return p, nil
}

// addDevicesLabel is the Devices list's Add devices button with the discovered devices that wait, in words
// ("Add devices · 5 new", #1106): a bare number does not say what it counts.
func addDevicesLabel(n int) string {
	if n <= 0 {
		return "Add devices"
	}
	return "Add devices · " + strconv.Itoa(n) + " new"
}

// quickStartSteps are the three steps of the empty Devices page (#1050): the broker first, because with it devices
// report at once and every write goes over MQTT; then the devices; then the first backup. Without the settings page
// the broker comes from the environment, and the step says so instead of naming a page that is not there. The
// step reads true whether or not the setup already set the broker, so the handler needs no broker state.
func quickStartSteps(settingsPage bool) []string {
	broker := "Connect your MQTT broker: set MQTT_URL for TasmoFleet, unless it is set."
	if settingsPage {
		broker = "Connect your MQTT broker in System → Settings → MQTT, unless the setup already did."
	}
	return []string{broker, "Add your devices on the Add devices page.", "Back them up with Back up all now on Device backups."}
}

// facets turns value counts into select options, sorted by value.
func facets(n map[string]int, label func(string) string) []facet {
	out := make([]facet, 0, len(n))
	for k, c := range n {
		out = append(out, facet{Value: k, Label: label(k), N: c})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
	return out
}

func (h *handler) devices(w http.ResponseWriter, r *http.Request) {
	v := h.view(r, "Devices", "devices", nil)
	// The page keeps its heading "Devices"; the menu entry and the trail (Trail) say List (#410).
	p, err := h.devicesPageData(r, v)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if v.IsAdmin && h.d.Discovery != nil { // read per page view, for the header only: the table partial has no button
		p.New = h.newDeviceCount(r)
	}
	v.Data, v.Live = p, true
	h.show(w, r, http.StatusOK, "devices", v, devicesContent(v, p))
}

// deviceTable is the HTMX partial that reloads the table (after inventory
// changes or an SSE resync).
func (h *handler) deviceTable(w http.ResponseWriter, r *http.Request) {
	v := h.view(r, "Devices", "devices", nil)
	p, err := h.devicesPageData(r, v)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Data = p
	h.component(w, r, http.StatusOK, devicesTableBody(v, p))
}

type backupData struct {
	Base        string
	ID          model.DeviceID
	Backups     []model.Backup
	CanBackup   bool
	CanDownload bool
	CanRestore  bool // admin and the restore service exists
	CanDelete   bool // admin and the backup service can delete
	CSRF        string
	IsAdmin     bool
	Notice      string
	Error       string
	Blocked     string // why "Back up now" cannot be used now (updating, never answered); empty = usable
}

// DeleteWords is the question of the delete confirmation, with the backup's instant in it as a time element. The
// newest backup of the device gets an extra warning on the confirm page (confirmpages.go).
func (b backupData) DeleteWords(x model.Backup) ui.Stamped {
	return ui.Stamped{Lead: "Delete the backup of ", At: x.TakenAt, Stamp: ui.StampDateTime,
		Tail: "? Its dump, snapshot and decoded copy are removed. This cannot be undone."}
}

// DeleteText is DeleteWords as one string, the text an opener hands to the shared delete dialog (data-dlg-text;
// dialog.js swaps the instant for the browser's own text through data-dlg-at).
func (b backupData) DeleteText(x model.Backup) string { return b.DeleteWords(x).Plain() }

// deviceTabs is the device header and its tabs (devicehead.templ): the pages of one device.
type deviceTabs struct {
	Base     string
	ID       model.DeviceID
	Active   string // overview, settings, console or backups
	Settings bool   // the Settings tab exists (admin, feature on)
	Console  bool   // the Console tab exists (feature on)
	Reason   string // why nothing that needs the device can be used now (running, never answered, offline); empty = usable
	// The reason per action, "" = usable. Without a transport service they all equal Reason; with
	// one, the path TasmoFleet would take decides (deviceconn.go).
	SettingsWhy, ConsoleWhy, BackupWhy, RestoreWhy, UpdateWhy string
	// Limited is the firmware variant the device runs now when that is the safeboot image or the minimal firmware
	// (handler.limitedOf), "" otherwise (#1328). Nothing stores it: it is derived on every request, so it ends when the
	// device reports a regular build again.
	Limited string
	// BackupShort is BackupWhy in a few plain words (transport.Reason.Short) for the one-line note beside Back up; ""
	// when BackupWhy has no shorter wording.
	BackupShort string

	// The device header (devicehead.templ) is the same on every tab.
	Name       string
	Health     model.HealthState
	Env        model.Environment // the tag after the state (#1335), from the stored record
	Location   string            // the device's location in the meta line (#1341); "" while there is only one
	LocHref    string            // the device list narrowed to it
	Updating   bool              // an operation holds the device: it is expected to be silent
	CanReplace bool              // the Replace device tab
	Drift      bool              // the Drift tab (live snapshots can be read)

	CSRF       string
	IsAdmin    bool
	Address    string // host[:port], as the device list shows it
	Hostname   string // what the device calls itself on the network (Status 5), "" when never read
	Chip       string // chip family, "" when unknown
	Version    string // firmware version, "" when unknown
	UpdateTo   string // a newer stable release from the cached feed; "" when current or unknown
	CanRestart bool   // admin and the command service
	// NotYet is the text of the "has not answered yet" banner: set for a device that never answered while no operation
	// holds it (neverAnswered). It takes the slot of the offline banner, so no tab says "Offline" about such a device.
	NotYet       ui.Stamped
	OfflineSince time.Time // the offline banner: when the device went offline; zero when unknown
	// OfflineSinceText is its fallback text (StampRelative) for a page without JavaScript
	OfflineSinceText string
	// OfflineHTTP is what HTTP showed after the device went offline by its last will (offlineHTTPNote), "" when nothing
	OfflineHTTP string
	// APIOff: the device's HTTP API is off (model.Health.APIOff); an action without a path then says so (#447)
	APIOff bool
	// ACL shows the broker ACL notice by the Back up button: this device's backup goes over MQTT, whether or not Back up is usable right now (#853)
	ACL bool
	// Moved is the note that the device reports another address (movedOf, #1333); nil: nothing to say
	Moved *movedNote
}

// tabsFor builds the device tabs for the viewer. Settings and Console are
// disabled, with the reason as a title, while the device is updating or has
// never answered: nothing they do could reach it.
func tabsFor(v view, d model.Device, hl model.Health, running *model.Job, active string) deviceTabs {
	t := deviceTabs{Base: v.Base, ID: d.ID, Active: active,
		Settings: v.IsAdmin && v.Features.Settings, Console: v.Features.DeviceCmd,
		Name: d.Name, Health: pageHealth(d, hl, running).State, Env: d.Environment, Updating: running != nil,
		CSRF: v.CSRF, IsAdmin: v.IsAdmin, Address: d.Address, Hostname: d.Net.Hostname, Chip: chipText(d.Identity.Family), Version: d.Identity.Version,
		CanRestart: v.IsAdmin && v.Features.DeviceCmd}
	if t.Health == "" {
		t.Health = model.HealthUnknown
	}
	if d.Port != 0 && d.Port != 80 {
		t.Address += ":" + strconv.Itoa(d.Port)
	}
	t.Reason = blockReason(d, hl, running)
	if running == nil && neverAnswered(d, hl) {
		t.NotYet = notYetWords(d)
	}
	t.applyPaths(transport.Paths{}, false)
	return t
}

// neverAnswered says the device has never answered: this run saw no contact (LastSeen) and no earlier run read its
// identity (DetectedAt is stored). A device that refused the stored password answered (#409): its badge says "Auth failed"
// and its tiles say "Login refused", so the banner must not say it never answered. It is the one definition: the header, the banner, the tiles, the stability card,
// the buttons' reasons and the dashboard's counts all read it, so they cannot disagree about such a device.
func neverAnswered(d model.Device, hl model.Health) bool {
	return hl.State != model.HealthAuthFailed && hl.LastSeen.IsZero() && d.Identity.DetectedAt.IsZero()
}

// pageHealth is the health the device page shows. The tracker calls a device Offline once its polls fail, also when it
// never answered at all; the list and the dashboard call that Unknown (shownHealth), and so does the page: "Offline since"
// is about a device that went away, and a device that was never there did not. An operation that holds the device keeps
// the tracker's state: its own banner and "Updating" badge say more, and the buttons' reasons key on it.
func pageHealth(d model.Device, hl model.Health, running *model.Job) model.Health {
	if hl.State == model.HealthOffline && running == nil && neverAnswered(d, hl) {
		hl.State = model.HealthUnknown
	}
	return hl
}

// notYetWords is what the "has not answered yet" banner says: when the device was added (a time element) and what
// to check.
func notYetWords(d model.Device) ui.Stamped {
	check := ". Check that it is powered and that its address (" + d.Address + ") is right."
	if d.CreatedAt.IsZero() {
		return ui.Stamped{Lead: "This device has not answered yet" + check}
	}
	return ui.Stamped{Lead: "This device has not answered yet (added ", At: d.CreatedAt, Tail: ")" + check}
}

// notYet reports that the banner "has not answered yet" stands in the offline banner's slot.
func (t deviceTabs) notYet() bool { return t.NotYet.Lead != "" }

// blockReason says why nothing that needs the device (Settings, Console, Back up
// now) can be used right now, or "" when the device can be used. While an
// operation holds the device it is silent on purpose; a device that never
// answered has nothing to talk to.
func blockReason(d model.Device, hl model.Health, running *model.Job) string {
	switch {
	case running != nil:
		return "Unavailable while " + runningPhrase(*running) + "."
	case neverAnswered(d, hl):
		return reasonNotAnswered
	case hl.State == model.HealthOffline:
		return reasonOffline
	}
	return ""
}

// runningPhrase names the operation that holds the device, for the reason sentence.
func runningPhrase(j model.Job) string {
	switch {
	case j.IsCommand():
		return "a command is being sent to the device"
	case j.IsBackup():
		return "a backup of the device is running"
	case j.IsPolicy():
		return "the device is being made compliant with the policy"
	case j.IsTemplate():
		return "a GPIO template is being applied to the device"
	}
	return "the device is being updated"
}

// deviceState reads what blockReason needs: the health and whether an operation
// is running on the device. A failed read only costs the reason; the page renders.
func (h *handler) deviceState(r *http.Request, d model.Device) (model.Health, *model.Job) {
	hl := h.d.Health.Get(d.ID)
	var running *model.Job
	if h.d.Jobs != nil {
		jobs, err := h.d.Jobs.ListJobs(r.Context(), store.JobFilter{DeviceID: d.ID, Limit: 20})
		if err != nil {
			h.log.WarnContext(r.Context(), "device state: jobs unavailable", "err", err)
		}
		for i := range jobs {
			if running == nil && holdsDevice(jobs[i]) { // a plan holds the device against other jobs, not against the person
				running = &jobs[i]
			}
		}
	}
	return hl, running
}

// tabsOf builds the device header and tabs of a sub page (settings, console, drift, backups):
// it reads the health and the running jobs the way the overview does. A read that fails
// only costs the reason; the tabs still render.
func (h *handler) tabsOf(r *http.Request, v view, d model.Device, active string) deviceTabs {
	hl, running := h.deviceState(r, d)
	return h.headOf(r.Context(), v, d, hl, running, active)
}

// canReplace says whether the viewer gets the Replace device link.
func (h *handler) canReplace(v view) bool {
	_, ok := h.d.Restore.(restore.Replacer)
	return ok && v.IsAdmin
}

func (h *handler) deviceID(w http.ResponseWriter, r *http.Request) (model.DeviceID, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		h.notFoundDevice(w, r)
		return 0, false
	}
	return model.DeviceID(n), true
}

// device loads the device or answers 404.
func (h *handler) device(w http.ResponseWriter, r *http.Request) (model.Device, bool) {
	id, ok := h.deviceID(w, r)
	if !ok {
		return model.Device{}, false
	}
	d, err := h.d.Inventory.Get(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		h.notFoundDevice(w, r)
		return d, false
	case err != nil:
		h.fail(w, r, err)
		return d, false
	}
	return d, true
}

// refreshProblem is the sentence under a failed "Refresh identity". ctx is the context the probe ran under, so the log
// line keeps its level when the browser has left.
func (h *handler) refreshProblem(ctx context.Context, err error) string {
	// Another device answered at the stored address (#65): the prober says what and why.
	var refused interface{ Refusal() string }
	if errors.As(err, &refused) {
		return "Identity not refreshed. " + refused.Refusal()
	}
	if msg, ok := deviceProblem(err); ok {
		return "Identity not refreshed. " + msg
	}
	h.log.WarnContext(ctx, "identity probe failed", "err", err)
	return "Identity not refreshed. The device sent an answer that did not fit. The server log has the details."
}

func (h *handler) deviceBackup(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	switch r.PostFormValue("from") {
	case "list": // the row menu of the device list: a one-line result, not the card
		h.deviceBackupFromList(w, r, d)
		return
	case "tab": // Retry on the latest failed attempt (the bk-now form): the page reloads with the new backup, or the reason shows in the status line
		h.deviceBackupFromTab(w, r, d)
		return
	}
	// The header's "Back up" (a plain form on every tab): back to the tab it was pressed on with
	// the result as the flash; a refusal is a message page that names the reason.
	back := devPath(d.ID, headBack(r.PostFormValue("back")))
	refuse := func(status int, msg string) {
		h.message(w, r, status, h.deviceMessageView(r, d, "Backup not taken", messageData{Text: msg, LinkText: "Back to " + d.Name, Link: back}))
	}
	if why := h.apiOffBlock(r.Context(), d.ID, transport.ActBackup); why != "" {
		refuse(http.StatusOK, why)
		return
	}
	if wait := h.backupWait(d.ID); wait != "" {
		refuse(http.StatusTooManyRequests, wait)
		return
	}
	bs, rep, err := h.backupTraced(r, d.ID)
	if err != nil {
		h.backupNotSent(d.ID, err)
		refuse(http.StatusOK, h.backupProblem(err))
		return
	}
	redirect(w, r, back+"?"+backupTakenQuery("backup-taken", bs, rep))
}

// headBack is the tab a header button returns to: one of the device's tabs, never a path the
// form made up.
func headBack(tab string) string {
	switch tab {
	case "/settings", "/console", "/backups", "/drift", "/replace":
		return tab
	}
	return ""
}

// tooManyRequests is the one sentence of a refused manual backup, on the device list, the Backups tab and the
// header's message page (#1132). A refusal is not a failure and the exact wait is no use to the reader, who only
// has to try again a little later, so it carries no timing words.
const tooManyRequests = "Too many requests. Try again in a few seconds."

// backupWait reserves a manual backup slot for the device and returns the refusal sentence
// ("" when the slot is granted) when the last one is too recent. The cooldown keeps repeated
// clicks from evicting restore points, so it counts from the last backup run even when that
// backup was deleted since. Only deleting the device's last backup ends it (backupDeleted):
// nothing is left to evict.
func (h *handler) backupWait(id model.DeviceID) string {
	h.backupMu.Lock()
	defer h.backupMu.Unlock()
	now := h.d.Clock.Now()
	if last, ok := h.lastBackup[id]; ok && now.Sub(last) < h.d.BackupCooldown {
		return tooManyRequests
	}
	h.lastBackup[id] = now
	return ""
}

// refusedBackupFloor is the pause after a backup that was refused before anything was published (no
// usable path or password, see transport.BackupBlockedError): the person fixes the cause and retries
// soon, but a client cannot hammer the endpoint, the store and the router in a loop. Only a backup
// with an attempted transfer starts the full cooldown. A variable so the test need not wait.
var refusedBackupFloor = 5 * time.Second

// backupNotSent shortens the cooldown a refused backup started to refusedBackupFloor.
func (h *handler) backupNotSent(id model.DeviceID, err error) {
	var blocked *transport.BackupBlockedError
	if !errors.As(err, &blocked) || blocked.Attempted || h.d.BackupCooldown <= refusedBackupFloor {
		return
	}
	h.backupMu.Lock()
	h.lastBackup[id] = h.d.Clock.Now().Add(refusedBackupFloor - h.d.BackupCooldown)
	h.backupMu.Unlock()
}

// backupDeleted ends the cooldown of a device whose last backup was just deleted, so the user
// is not locked out of taking a fresh one (#208).
func (h *handler) backupDeleted(d backup.Deletion) {
	if d.Remaining > 0 {
		return
	}
	h.backupMu.Lock()
	delete(h.lastBackup, d.Device)
	h.backupMu.Unlock()
}

// deviceBackupFromTab answers Retry on the latest failed attempt of the Backups tab (the bk-now form, the only
// poster of from=tab): on success the page reloads (the tab lists the new backup), otherwise the sentence
// goes into the status line under the list.
func (h *handler) deviceBackupFromTab(w http.ResponseWriter, r *http.Request, d model.Device) {
	data := notice{}
	status := http.StatusOK
	if why := h.apiOffBlock(r.Context(), d.ID, transport.ActBackup); why != "" {
		data.Error = why
	} else if wait := h.backupWait(d.ID); wait != "" {
		data.Error = wait
		status = http.StatusTooManyRequests
	} else if bs, rep, err := h.backupTraced(r, d.ID); err != nil {
		h.backupNotSent(d.ID, err)
		var href string // the password form is admin only
		if p, _ := auth.FromContext(r.Context()); p.Role >= model.RoleAdmin && h.needBackupPassword(r.Context(), []model.DeviceID{d.ID})[d.ID] {
			href = httpBase(r) + setPasswordPath(d.ID)
		}
		h.component(w, r, status, backupFailedStatus(h.backupProblem(err), href))
		return
	} else {
		redirect(w, r, fmt.Sprintf("/devices/%d/backups?%s", d.ID, backupTakenQuery("backed-up", bs, rep)))
		return
	}
	h.component(w, r, status, listNotice(data))
}

// deviceBackupFromList answers the "Back up now" of the device list with a toast (design v2:
// "Backup of Attic Dimmer saved"; a failure stays until dismissed). The toast region is a live
// region, so screen readers hear it; the swap target above the table is emptied. A refused click
// (the cooldown) is neither: it answers 429 with a warn banner in that target, which the next answer
// from any row replaces, and no toast (#1132).
func (h *handler) deviceBackupFromList(w http.ResponseWriter, r *http.Request, d model.Device) {
	data := struct{ Notice, Error string }{}
	if why := h.apiOffBlock(r.Context(), d.ID, transport.ActBackup); why != "" {
		data.Error = d.Name + ": " + why
	} else if wait := h.backupWait(d.ID); wait != "" {
		w.Header().Set("Cache-Control", "no-store")
		// #list-notice sits above the toolbar and does not stick: bring the answer into view, as the Backups tab
		// does for its status line. Only here: the success and failure answers have no body and must not jump the page.
		w.Header().Set("HX-Reswap", "innerHTML show:#list-notice:top")
		h.component(w, r, http.StatusTooManyRequests, ui.Banner(ui.BannerData{Tone: ui.ToneWarn, Text: wait}))
		return
	} else if _, err := h.d.Backups.Backup(r.Context(), actor(r), d.ID); err != nil {
		h.backupNotSent(d.ID, err)
		msg := h.backupProblem(err)
		data.Error = "Backup of " + d.Name + " failed: " + strings.ToLower(msg[:1]) + msg[1:]
	} else {
		data.Notice = "Backup of " + d.Name + " saved"
	}
	text, tone := data.Notice, "ok"
	if data.Error != "" {
		text, tone = data.Error, "danger"
	}
	setHXTrigger(w, map[string]any{"toast": map[string]string{"text": text, "tone": tone}})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// groupRows orders rows (already sorted) into one block per location, in the order of the Locations page (the home
// base first, then by name), each block keeping the sort (#1732). It returns the headings by the index of the first row
// of their block. A location without a row in the list has no heading; a row whose location is gone comes last.
func groupRows(rows []deviceRow, locs []model.Location) map[int]ui.GroupData {
	place := make(map[model.LocationID]int, len(locs))
	for i, l := range locs {
		place[l.ID] = i
	}
	// every location deleted while the list was built is one block, last
	rank := func(r deviceRow) int {
		if i, ok := place[r.Device.LocationID]; ok {
			return i
		}
		return len(locs)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rank(rows[i]) < rank(rows[j]) })
	out := map[int]ui.GroupData{}
	for i := 0; i < len(rows); {
		j, off := i, 0
		for ; j < len(rows) && rank(rows[j]) == rank(rows[i]); j++ {
			if rows[j].Health.State == model.HealthOffline {
				off++
			}
		}
		name, key := rows[i].Location, locIDText(rows[i].Device.LocationID)
		if rank(rows[i]) == len(locs) {
			name, key = msgGroupLocationGone, "gone"
		}
		out[i] = ui.GroupData{Key: key, Name: name, Count: msgGroupCount(j-i, off)}
		i = j
	}
	return out
}
