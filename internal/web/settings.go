package web

import (
	"context"
	"errors"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"net/http"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// SettingsService is the part of settings.Service the UI uses.
type SettingsService interface {
	Read(ctx context.Context, id model.DeviceID) (map[string]string, error)
	// Last is what the newest successful Read returned, without contacting the device (#599).
	Last(id model.DeviceID) (settings.Snapshot, bool)
	Apply(ctx context.Context, actor string, id model.DeviceID, changes map[string]string) ([]settings.Result, error)
	Save(ctx context.Context, actor string, id model.DeviceID, saveData string) (settings.Result, error)
}

type settingsRow struct {
	Field       settings.Field
	Label, Help string // plain words (settingsWords); the policy catalogue's text is not used here
	// Option is the Tasmota option a plain label stands for ("SetOption19"), shown after it as secondary mono text.
	Option       string
	Value, Orig  string
	Err          string
	NotReporting bool // the device did not report a value
	Focus        bool // the first refused input of the form in page order: it takes the focus
}

// settingsGroup is one card of the form. The cards are listed in reading order, which is also the order of the
// markup: Col only says which of the two column stacks a card is drawn in, so the page reads top to bottom in the
// first stack and then in the second, and a phone reads the list as it is (#1120).
type settingsGroup struct {
	ID, Name, Note string
	Col            int // 0 or 1: the column stack it sits in
	Rows           []settingsRow
	// FoldTitle and FoldRows are the settings kept in a closed fold at the end of the card (the names beyond the
	// device's relays, the Tasmota options). FoldOnly: the card is nothing but that fold and its summary is the title.
	FoldTitle string
	FoldRows  []settingsRow
	FoldOnly  bool
}

// foldOpen says whether the fold must be drawn open: neither a message nor a pending change may sit in a closed fold,
// so it opens while a row in it holds an error, deviates from a policy rule (want is empty in Simple mode, which shows
// no rule) or shows a value that differs from the device's (a refused save puts the posted values back: a change the
// person made there must stay in sight, or a later save would write it unseen; on a GET Value equals Orig).
func (g settingsGroup) foldOpen(want map[string]string) bool {
	for _, r := range g.FoldRows {
		if r.Err != "" || want[r.Field.Key] != "" || r.Value != r.Orig {
			return true
		}
	}
	return false
}

type settingsPage struct {
	Device    model.Device
	Groups    []settingsGroup
	Error     string
	Notice    string // neutral outcome that is not a failure ("Nothing changed.")
	ReadError string
	Results   []settings.Result
	Done      bool
	Saved     string // what happened to the write to flash after the batch
	Tabs      deviceTabs
	// Loading: the tab is drawn without reading the device; its body is fetched from
	// GET /devices/{id}/settings/form (#308), so a slow device never holds the page.
	Loading bool
	// PolicyWant is the value a policy rule expects, by field key, for the settings this device
	// deviates in: the field says so instead of its help.
	PolicyWant map[string]string
	// Age is set when the values come from memory (#599): when they were read, whether a refresh is
	// under way, or why the last refresh failed.
	Age *settingsAge
}

// RefreshFailure is the outcome of the last background refresh of a device's data when it failed (#818): when, why (a
// class, never the error text) and when the next try is due (zero: not known, as when the device is held by a job).
type RefreshFailure struct {
	At, Next time.Time
	Reason   settings.FailReason
}

// backgroundFail is RefreshFailure as the Settings tab words it.
type backgroundFail struct {
	At     time.Time
	Words  string // "12m ago"
	Why    string // "the device did not answer"
	Next   time.Time
	NextOn bool   // a next try is known and still ahead
	Due    bool   // a next try is known and its time has come: the reader has not got to the device yet
	Text   string // the fallback text of Next (a clock time today, else a date)
}

// settingsAge is the line above the form that says how old the shown values are.
type settingsAge struct {
	readAge
	// Refreshing: the page was drawn from memory and fetches the fresh values by itself.
	Refreshing bool
	// Failed: why the refresh did not work ("The device is unreachable."); the values are the old ones.
	Failed string
	// RefreshHref is where the fresh form comes from.
	RefreshHref string
	// Background: why the last background refresh failed, set only while that failure is newer than the values shown.
	Background *backgroundFail
}

// backgroundFailOf is the failure of the last background refresh of id as the line shows it, or nil. It is shown only
// while it is newer than the values on the page (snapAt): a read that worked after it (a person's, or the next try)
// makes it disappear by itself, with no state to clear here.
func (h *handler) backgroundFailOf(id model.DeviceID, snapAt time.Time) *backgroundFail {
	if h.d.RefreshFailure == nil {
		return nil
	}
	f, ok := h.d.RefreshFailure(id)
	if !ok || !f.At.After(snapAt) {
		return nil
	}
	now := h.d.Clock.Now()
	b := &backgroundFail{At: f.At, Words: newReadAge(now, f.At).Words, Why: backgroundFailText(f.Reason), Next: f.Next}
	if !f.Next.IsZero() {
		b.Due = !f.Next.After(now)
		b.NextOn = !b.Due
		b.Text = ui.StampRelativeText(now, f.Next)
	}
	return b
}

// settingsCard says which fields a card of the form holds, in this order, and in which of the two column
// stacks it sits (#367, #1120). The list is the reading order and the order of the markup. A field that no card
// names is not shown, so TestSettingsCardsCoverEveryField keeps this list complete. Fold: the card ends in a closed
// fold with this title that holds the keys of FoldKeys; a card with no Keys is only that fold.
type settingsCard struct {
	ID, Name, Note string
	Col            int
	Keys           []string
	Fold           string
	FoldKeys       []string
}

const (
	namesCardID  = "names"
	friendlyKeys = 4 // FriendlyName1..4: the form has no more
)

var settingsCards = []settingsCard{
	{ID: namesCardID, Name: "Names", Note: "One name per relay or channel, shown in Tasmota, Home Assistant and the device overview.", Col: 0,
		Keys: []string{"FriendlyName1", "FriendlyName2", "FriendlyName3", "FriendlyName4"}, Fold: "Add a name"},
	{ID: "mqtt", Name: "MQTT", Note: "Broker connection and topics.", Col: 0,
		Keys: []string{"Topic", "FullTopic", "MqttHost", "MqttPort", "MqttUser", "MqttPassword"}},
	{ID: "network", Name: "Network", Note: "How the device is named on the network and how often it reports.", Col: 0,
		Keys: []string{"Hostname", "TelePeriod"}},
	{ID: "time", Name: "Time", Note: "Time servers and time zone rules.", Col: 1,
		Keys: []string{"NtpServer1", "NtpServer2", "NtpServer3", "Timezone", "TimeDst", "TimeStd"}},
	{ID: "power", Name: "Power", Note: "What the relay does after power loss, and how often settings are written to flash.", Col: 1,
		Keys: []string{"PowerOnState", "SaveData"}},
	{ID: "advanced", Name: "Advanced Tasmota options", Col: 1,
		Fold: "Advanced Tasmota options", FoldKeys: []string{"SetOption3", "SetOption4", "SetOption19", "SetOption0"}},
}

// settingWords are the plain words of one setting: what the person reads instead of the policy catalogue's
// "SetOption3 (mqtt_enabled): enable MQTT" (internal/settings, which the policy pages show unchanged). Help is one
// sentence that says what the setting does and keeps the consequence the form has no confirmation step for
// (TestSettingsEveryFieldHasPlainWords: no field is left without words).
type settingWords struct{ Label, Help string }

var settingsWords = map[string]settingWords{
	"FriendlyName1": {"Friendly name 1", "Shown in the Tasmota page and in Home Assistant."},
	"FriendlyName2": {"Friendly name 2", "The name of the second relay or channel."},
	"FriendlyName3": {"Friendly name 3", "The name of the third relay or channel."},
	"FriendlyName4": {"Friendly name 4", "The name of the fourth relay or channel."},
	"Hostname":      {"Hostname", "The device's name on your network: letters, digits and '-'."},
	"Topic":         {"MQTT topic", "The device's own MQTT name (letters, digits, '.', '_' and '-'); changing it moves the device to other MQTT topics."},
	"FullTopic":     {"MQTT topic pattern", "How the topics are built, with %topic% or %hostname% and ending in '/'."},
	"TelePeriod":    {"Telemetry interval (seconds)", "How often the device reports its state: 0 turns it off, otherwise 10 to 3600 seconds."},
	"PowerOnState":  {"Relay state after power loss", "What the relay does when the power returns; 3 restores the last saved state and only works while \"Remember relay state\" is on."},
	"SaveData":      {"Save settings every (seconds)", "How often changed settings are written to flash: 0 writes only when you save, otherwise every 1 to 3600 seconds."},
	"MqttHost":      {"MQTT broker", "Host name or IP address of the broker."},
	"MqttPort":      {"MQTT port", "The broker's port, 1 to 65535."},
	"MqttUser":      {"MQTT user", "The login for the broker: no blanks, at most 64 characters."},
	"MqttPassword":  {"MQTT password", "Write-only: leave it empty to keep the stored password."},
	"NtpServer1":    {"Time server 1", "Host name or IP address of an NTP server."},
	"NtpServer2":    {"Time server 2", "Host name or IP address of an NTP server."},
	"NtpServer3":    {"Time server 3", "Host name or IP address of an NTP server."},
	"Timezone":      {"Time zone", "99 uses the daylight saving and standard time rules below; otherwise -13 to 13 or +HH:MM."},
	"TimeDst":       {"Daylight saving rule", "Hemisphere, week, month, day, hour and offset in minutes, separated by commas, e.g. 0,0,3,1,2,120."},
	"TimeStd":       {"Standard time rule", "Hemisphere, week, month, day, hour and offset in minutes, separated by commas, e.g. 0,0,10,1,3,60."},
	"SetOption3":    {"MQTT", "Turning MQTT off means TasmoFleet can no longer reach the device over MQTT."},
	"SetOption4":    {"Reply topic", "On answers a command on a topic named after the command instead of RESULT, which rules and integrations that read replies over MQTT must expect."},
	"SetOption19":   {"Home Assistant discovery", "On (1) stops the announcement to Home Assistant's Tasmota integration; off (0) keeps it."},
	"SetOption0":    {"Remember relay state", "On saves the relay state and uses it after a restart; off saves nothing, so relay state 3 after power loss has no state to use."},
}

// relayCount is how many friendly-name fields the form shows as fields of the card: one per relay the device
// reports, at least one and at most the four the form has (#1120). The count comes from facts already stored: the
// names of the last probe and the relays of the last health reading, whichever knows more, because the probe is
// nil until it has run and health is empty while the device is offline. Nothing is sent to the device.
func relayCount(d model.Device, hl model.Health) int {
	n := len(d.RelayNames)
	for _, r := range relayStates(hl) {
		if r.N > n {
			n = r.N
		}
	}
	return min(max(n, 1), friendlyKeys)
}

// relaysOf is relayCount for a device with whatever health the handler has.
func (h *handler) relaysOf(d model.Device) int {
	var hl model.Health
	if h.d.Health != nil {
		hl = h.d.Health.Get(d.ID)
	}
	return relayCount(d, hl)
}

// buildGroups lays out the form. orig are the values read from the device, cur what the form shows (the posted
// values on a re-render), relays the number of friendly-name fields that sit in the Names card (the rest are in its
// "Add a name" fold). Secret fields never carry a value.
func buildGroups(orig, cur map[string]string, errs map[string]string, relays int) []settingsGroup {
	var out []settingsGroup
	rowOf := func(k string) (settingsRow, bool) {
		f, ok := settings.Lookup(k)
		if !ok {
			return settingsRow{}, false
		}
		w := settingsWords[k]
		row := settingsRow{Field: f, Err: errs[f.Key], Label: w.Label, Help: w.Help}
		if strings.HasPrefix(k, "SetOption") {
			row.Option = k
		}
		if k == "FriendlyName1" && relays == 1 {
			row.Label = "Friendly name"
		}
		if !f.Secret {
			row.Orig = orig[f.Key]
			row.Value = cur[f.Key]
			_, reported := orig[f.Key]
			row.NotReporting = !reported
		}
		return row, true
	}
	for _, c := range settingsCards {
		grp := settingsGroup{ID: c.ID, Name: c.Name, Note: c.Note, Col: c.Col, FoldTitle: c.Fold, FoldOnly: len(c.Keys) == 0}
		for i, k := range c.Keys {
			row, ok := rowOf(k)
			if !ok {
				continue
			}
			if c.ID == namesCardID && i >= relays {
				grp.FoldRows = append(grp.FoldRows, row)
				continue
			}
			grp.Rows = append(grp.Rows, row)
		}
		for _, k := range c.FoldKeys {
			if row, ok := rowOf(k); ok {
				grp.FoldRows = append(grp.FoldRows, row)
			}
		}
		out = append(out, grp)
	}
	focusFirstRefused(out)
	return out
}

// focusFirstRefused gives the focus to the first refused input in page order, so the browser scrolls it into view
// after the refusal (a full page render). The form draws the first stack and then the second, each from top to
// bottom, and inside a card the fields before its fold.
func focusFirstRefused(groups []settingsGroup) {
	for col := 0; col < 2; col++ {
		for gi := range groups {
			if groups[gi].Col != col {
				continue
			}
			for _, rows := range [][]settingsRow{groups[gi].Rows, groups[gi].FoldRows} {
				for ri := range rows {
					if rows[ri].Err != "" {
						rows[ri].Focus = true
						return
					}
				}
			}
		}
	}
}

// settingsErrorCount is how many settings of the form carry an error message (the summary's number). Every
// field sits in a card (TestSettingsCardsCoverEveryField), so it is the number of settings the device refused.
func settingsErrorCount(groups []settingsGroup) int {
	n := 0
	for _, g := range groups {
		for _, rows := range [][]settingsRow{g.Rows, g.FoldRows} {
			for _, r := range rows {
				if r.Err != "" {
					n++
				}
			}
		}
	}
	return n
}

func (h *handler) registerSettings(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.Settings == nil {
		return
	}
	route("GET /devices/{id}/settings", adm, h.settingsTabPage)
	route("GET /devices/{id}/settings/form", adm, h.settingsForm)
	route("POST /devices/{id}/settings", adm, h.settingsApply)
}

func (h *handler) renderSettings(w http.ResponseWriter, r *http.Request, status int, p settingsPage) {
	v := h.view(r, "Settings of "+p.Device.Name, "device", nil)
	p.Tabs = h.tabsOf(r, v, p.Device, "settings")
	if len(p.Groups) > 0 {
		p.PolicyWant = h.policyWants(r, p.Device.ID)
	}
	h.headPage(w, r, status, "settings", v, p.Device, settingsTab(p, v.Base, v.CSRF))
}

// policyWants reads the device's deviations from the policy report (values already read;
// nothing is sent): setting key -> the value the rule expects.
func (h *handler) policyWants(r *http.Request, id model.DeviceID) map[string]string {
	if h.d.Policy == nil || h.simpleMode(r) { // Simple mode (#1051): no "Policy expects" hint
		return nil
	}
	rep, err := h.d.Policy.Report(r.Context(), actor(r), false)
	if err != nil {
		h.log.WarnContext(r.Context(), "device settings: policy report", "err", err)
		return nil
	}
	out := map[string]string{}
	for _, f := range rep.Findings {
		if f.DeviceID != id || f.Unknown {
			continue
		}
		for _, fld := range settings.Fields {
			if strings.EqualFold(fld.Key, f.Rule.Command) {
				out[fld.Key] = f.Rule.Want
			}
		}
	}
	return out
}

// failSentences is the one table of the words for a failed read, by class (settings.FailReason): Live is the
// sentence of a read the person just made, Background the clause after "Last background refresh failed ...: " (#818).
// Both are written here and never quote the error, so the device's own text cannot reach the page (safety rule 4).
var failSentences = map[settings.FailReason]struct{ Live, Background string }{
	settings.FailNoMAC:       {"The device runs minimal firmware (an update is in progress); its settings can be read after the update.", "the device runs minimal firmware (an update is in progress)"},
	settings.FailAuth:        {"The device refused the stored credentials.", "the device refused the stored credentials"},
	settings.FailAPIRefused:  {reasonAPIOff, "the device's HTTP API is off"},
	settings.FailUnreachable: {"The device is unreachable.", "the device was unreachable"},
	settings.FailWentOffline: {"The device went offline before it answered.", "the device went offline before it answered"},
	settings.FailTimeout:     {"The device did not answer in time.", "the device did not answer"},
	settings.FailOtherDevice: {"Another device answers there.", "another device answered where this one was asked, so nothing was read"},
}

// readErrorText keeps device output out of the page.
func readErrorText(err error) string {
	if s, ok := failSentences[settings.ClassifyRead(err)]; ok {
		return s.Live
	}
	return "The device could not be read."
}

// backgroundFailText is the clause that says why the last background refresh failed.
func backgroundFailText(r settings.FailReason) string {
	if s, ok := failSentences[r]; ok {
		return s.Background
	}
	return "the device could not be read"
}

// logReadFailure writes the one line that tells the operator which query of which device failed
// and why (#712); the page keeps its fixed sentence. The command is a name from the curated list,
// the reason a class: no value and no credential can reach the log (safety rule 4). A cancelled
// request is the person leaving, not a failing device.
func (h *handler) logReadFailure(r *http.Request, id model.DeviceID, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	attrs := []any{"device", id, "reason", string(settings.ClassifyRead(err))}
	var re *settings.ReadError
	if errors.As(err, &re) {
		attrs = append(attrs, "cmd", re.Cmd)
	}
	h.log.WarnContext(r.Context(), "device settings: read failed", attrs...)
}

// settingsTabPage is GET /devices/{id}/settings: the tab with its header at once. With values
// remembered from an earlier read it shows them with their age and fetches fresh ones in the
// background (#599); without, a loading state. The device is read by settingsForm, which the page
// fetches into it (#308).
func (h *handler) settingsTabPage(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	if h.refuseLimited(w, r, d, "Settings not available", "Nothing was read.") {
		return
	}
	snap, known := h.d.Settings.Last(d.ID)
	if !known {
		h.renderSettings(w, r, http.StatusOK, settingsPage{Device: d, Loading: true})
		return
	}
	v := h.view(r, "", "", nil)
	p := settingsPage{Device: d, Groups: buildGroups(snap.Values, snap.Values, nil, h.relaysOf(d))}
	p.Age = &settingsAge{readAge: newReadAge(h.d.Clock.Now(), snap.At), Refreshing: true, RefreshHref: v.Base + devPath(d.ID, "/settings/form"), Background: h.backgroundFailOf(d.ID, snap.At)}
	h.renderSettings(w, r, http.StatusOK, p)
}

// settingsForm is GET /devices/{id}/settings/form: the body of the tab, read from the device.
// When the read fails and an earlier one is remembered, that one stays on the page with its age and
// the reason (#599): the person keeps what they were looking at.
func (h *handler) settingsForm(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	if h.refuseLimited(w, r, d, "Settings not available", "Nothing was read.") {
		return
	}
	cur, err := h.d.Settings.Read(r.Context(), d.ID)
	if err != nil {
		h.logReadFailure(r, d.ID, err)
	}
	p := settingsPage{Device: d}
	status := http.StatusOK
	now := h.d.Clock.Now()
	switch snap, known := h.d.Settings.Last(d.ID); {
	case err == nil:
		p.Groups = buildGroups(cur, cur, nil, h.relaysOf(d))
		p.PolicyWant = h.policyWants(r, d.ID)
		at := now
		if known {
			at = snap.At
		}
		p.Age = &settingsAge{readAge: newReadAge(now, at)}
	case known:
		p.Groups = buildGroups(snap.Values, snap.Values, nil, h.relaysOf(d))
		p.PolicyWant = h.policyWants(r, d.ID)
		p.Age = &settingsAge{readAge: newReadAge(now, snap.At), Failed: readErrorText(err), Background: h.backgroundFailOf(d.ID, snap.At)}
	default:
		// Show nothing editable: a form built from a partial read would make
		// every missing field look like a change.
		p.ReadError = readErrorText(err)
		status = http.StatusBadGateway
	}
	v := h.view(r, "", "", nil)
	h.component(w, r, status, settingsBody(p, v.Base, v.CSRF))
}

// formKeys are the posted names besides the field values.
const (
	origPrefix = "orig."
)

func (h *handler) settingsApply(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	// before the form is parsed and before the rerender below reads the device: no change reaches limited firmware
	if h.refuseLimited(w, r, d, "Settings not written", "Nothing was written.") {
		return
	}
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	// A crafted POST with a key outside the curated list is refused before
	// anything is sent.
	for k := range r.PostForm {
		if k == "csrf" {
			continue
		}
		if f, ok := settings.Lookup(strings.TrimPrefix(k, origPrefix)); !ok || f.PolicyOnly {
			http.Error(w, "unknown field", http.StatusBadRequest)
			return
		}
	}
	orig, cur, changes := map[string]string{}, map[string]string{}, map[string]string{}
	for _, f := range settings.Fields {
		v, o := r.PostFormValue(f.Key), r.PostFormValue(origPrefix+f.Key)
		if f.Secret {
			if v != "" {
				changes[f.Key] = v
			}
			continue
		}
		orig[f.Key], cur[f.Key] = o, v
		if v != o {
			changes[f.Key] = v
		}
	}
	page := settingsPage{Device: d}
	// rerender shows the form again. The posted original values cannot say which
	// fields the device did not report (every key is posted), so the baseline is
	// read from the device again: unreported fields keep their "not reported"
	// state and the change counter starts at zero. If that read fails the posted
	// values are the best there is.
	rerender := func(status int, msg string, errs map[string]string, keepTyped bool) {
		page.Error = msg
		base, cur2 := orig, cur
		if dev, err := h.d.Settings.Read(r.Context(), d.ID); err == nil {
			base = dev
			if !keepTyped {
				cur2 = dev
			}
		}
		page.Groups = buildGroups(base, cur2, errs, h.relaysOf(d))
		h.renderSettings(w, r, status, page)
	}
	switch {
	case len(changes) == 0:
		// Not a failure: the form matches the device, so there is nothing to send.
		page.Notice = "Nothing changed."
		rerender(http.StatusOK, "", nil, false)
		return
	}
	if why := h.apiOffBlock(r.Context(), d.ID, transport.ActWrites); why != "" {
		h.refuseAPIOff(w, r, h.deviceMessageView(r, d, "Settings not written", "Nothing was written. "+why))
		return
	}
	results, err := h.d.Settings.Apply(r.Context(), actor(r), d.ID, changes)
	var ve *settings.ValidationError
	switch {
	case errors.As(err, &ve):
		rerender(http.StatusUnprocessableEntity, "", ve.Fields, true) // each message sits at its input; the form's summary counts them
	case errors.Is(err, settings.ErrUnknownField):
		http.Error(w, "unknown field", http.StatusBadRequest)
	case errors.Is(err, devlock.ErrBusy):
		h.message(w, r, http.StatusConflict, h.deviceMessageView(r, d, "Device busy",
			"Nothing was written. Another operation on this device is running ("+busyHolder(err)+"). Try again when it has finished."))
	case err != nil:
		h.fail(w, r, err)
	default:
		page.Results, page.Done = results, true
		page.Saved = h.persist(r, d.ID, orig["SaveData"], changes, results)
		h.renderSettings(w, r, http.StatusOK, page)
	}
}

// persist writes the applied settings to flash once, after every batch. With
// SaveData 0 nothing else does. A restart (Hostname, Topic, Mqtt*) saves by
// itself, and changing SaveData itself saves too.
func (h *handler) persist(r *http.Request, id model.DeviceID, saveData string, changes map[string]string, results []settings.Result) string {
	applied := false
	for _, res := range results {
		if !res.OK() {
			continue
		}
		applied = true
		if res.Key == "SaveData" {
			return "Written to flash by the SaveData change."
		}
		if settings.RestartsDevice(res.Key, changes[res.Key]) {
			return "The device restarts after this change, which writes all settings to flash."
		}
	}
	switch {
	case !applied:
		return "Nothing was applied, so nothing was written to flash."
	}
	if saveData == "" { // the form had no SaveData value: ask the device, never guess
		cur, err := h.d.Settings.Read(r.Context(), id)
		if saveData = cur["SaveData"]; err != nil || saveData == "" {
			return "Not written to flash: the device did not report its SaveData value. The changes are held in memory until the device saves or restarts."
		}
	}
	res, err := h.d.Settings.Save(r.Context(), actor(r), id, saveData)
	if err != nil || !res.OK() {
		return "Writing to flash failed. The changes are held in memory until the device saves or restarts."
	}
	return "Written to flash with one SaveData " + saveData + " command."
}
