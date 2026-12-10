package web

import (
	"context"
	"errors"
	"fmt"
	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// updateOption is one row of the device picker. Blocked says why a device
// cannot be selected (empty when it can); Update marks devices whose
// firmware is older than the release the form starts with.
type updateOption struct {
	Device   model.Device
	Health   model.HealthState
	Selected bool
	Blocked  string
	Update   bool
	Status   string  // the health as a word ("Offline"): a block reason that only repeats it is not printed
	Dot      ui.Tone // the status dot
	File     string  // the upstream file the release would install (for the plan's file count), "" unknown
}

// ChipVersion is the row's right-hand side: "ESP32-C3 · 14.2.0".
func (o updateOption) ChipVersion() string {
	var parts []string
	if f := o.Device.Identity.Family; f != model.ChipUnknown {
		parts = append(parts, chipName(f))
	}
	if v := o.Device.Identity.Version; v != "" {
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		if o.Blocked == "Never answered" {
			return "" // the row's reason says it; "Unknown" beside it would say it twice
		}
		return "Unknown"
	}
	return strings.Join(parts, " · ")
}

// familyGroup is a quick selector for all devices of one chip family.
type familyGroup struct {
	Family string
	Count  int
}

type updateForm struct {
	Options    []updateOption
	Families   []familyGroup
	Filter     string // query string of the device filter (the quick-select links do not carry it)
	Releases   []string
	Customs    []customOption // uploaded images, offered after the upstream releases, never preselected
	Release    string
	Policy     string
	Variant    string
	SkipBackup bool
	// Delivery is the "How devices get the file" choice: empty (every device
	// downloads the image, default) or "push" (push where possible: tasmofleet
	// uploads it to each ESP32 that can take it, the others download).
	Delivery string
	Error    string
	Notice   string
	// CannotUpdate sums up the disabled rows by reason ("8 can't be updated: 5 Offline, 3 In a running job"), "" when
	// there are none (#1146).
	CannotUpdate string

	Base      string
	RelOpts   []ui.Option // the release cards: the newest two upstream releases and the uploads
	OlderRels []ui.Option // the other upstream releases, folded
	Parallel  int         // devices updated at a time (the fleet-wide limit)
}

// SelectedN is the number of preselected devices (the plan's "Devices" without JavaScript).
func (f updateForm) SelectedN() int {
	n := 0
	for _, o := range f.Options {
		if o.Selected {
			n++
		}
	}
	return n
}

// FileCount is the number of different firmware files the preselected devices need.
func (f updateForm) FileCount() int {
	files := map[string]bool{}
	for _, o := range f.Options {
		if o.Selected && o.File != "" {
			files[o.File] = true
		}
	}
	return len(files)
}

// policyDowngradeLabel is the Advanced choice that allows a downgrade; a skipped newer device's row names it.
const policyDowngradeLabel = "Also devices on a newer version (downgrade)"

// PolicyOpts and DeliveryOpts are the choices of the Advanced fold ("Which devices" and "How devices get the file"),
// the current one checked. Their texts are shown as help lines under the field, never as a hover text (#1134):
// the labels say which devices are flashed, not the name the engine gives the policy. The three values are
// the engine's; each label names what the policy adds to "only devices on an older version".
func (f updateForm) PolicyOpts() []ui.Option {
	return checked(f.Policy, string(model.PolicyOnlyNewer), []ui.Option{
		{Value: string(model.PolicyOnlyNewer), Label: "Only devices on an older version", Text: "Devices already on the release or a newer one are left alone."},
		{Value: string(model.PolicyReinstall), Label: "Also devices already on this version", Text: "Flash the release again on a device that already runs it. Devices on a newer version are still left alone."},
		{Value: string(model.PolicyAllowDowngrade), Label: policyDowngradeLabel, Text: "Install this release on a device that runs a newer one. Devices already on this version are still left alone."},
	})
}

func (f updateForm) DeliveryOpts() []ui.Option {
	return checked(f.Delivery, "", []ui.Option{
		{Value: "", Label: "Download from TasmoFleet", Text: "Every device downloads the file from TasmoFleet."},
		{Value: string(model.DeliveryPush), Label: "Push when possible", Text: "TasmoFleet uploads the file to each ESP32 that can take it. The other devices download it."},
	})
}

// AdvancedOpen says whether the Advanced fold is drawn open: a choice off its default is never hidden in a closed
// fold (the page comes back from the preview's Change with the posted options).
func (f updateForm) AdvancedOpen() bool {
	return (f.Policy != "" && f.Policy != string(model.PolicyOnlyNewer)) || f.Delivery != "" || f.Variant != ""
}

// QuickHref is the link of a quick-select item: this page with the choice in the query (the GET the no-JS
// selection makes; select.js picks in the page instead when it runs).
func (f updateForm) QuickHref(mode string) string {
	return f.Base + "/updates/new?select=" + url.QueryEscape(mode)
}

// checked marks the option whose value is v (def when v matches none).
func checked(v, def string, opts []ui.Option) []ui.Option {
	found := false
	for i := range opts {
		if opts[i].Value == v {
			opts[i].Checked, found = true, true
		}
	}
	if !found {
		for i := range opts {
			opts[i].Checked = opts[i].Value == def
		}
	}
	return opts
}

// formDevices returns the devices of the posted/queried "id" values.
func (h *handler) formIDs(r *http.Request) []model.DeviceID {
	vals := r.URL.Query()["id"]
	if r.Method == http.MethodPost {
		vals = r.PostForm["id"]
	}
	var out []model.DeviceID
	seen := map[model.DeviceID]bool{}
	for _, v := range vals {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 && !seen[model.DeviceID(n)] {
			seen[model.DeviceID(n)] = true
			out = append(out, model.DeviceID(n))
		}
	}
	return out
}

// pickMode names a server-side selection, used by the no-JS buttons of the
// picker (and the "update all matching" link of the device list): "all",
// "none", "update" (firmware older than the release) or "family:<chip>".
type pickMode string

func (m pickMode) picks(o updateOption) bool {
	if o.Blocked != "" {
		return false
	}
	switch {
	case m == "all":
		return true
	case m == "update":
		return o.Update
	case strings.HasPrefix(string(m), "family:"):
		return string(o.Device.Identity.Family) == strings.TrimPrefix(string(m), "family:")
	}
	return false
}

// blockedReason says why a device cannot be updated right now.
func blockedReason(d model.Device, st model.HealthState) string {
	switch {
	case d.OTAExcluded:
		return "Excluded from updates"
	case st == model.HealthOffline:
		return "Offline"
	case st == model.HealthUnknown && d.Identity.Version == "":
		return "Never answered" // listed as Unknown (shownHealth); its hardware is not known either
	case st == model.HealthAuthFailed:
		return "Login to the device failed"
	}
	return ""
}

func (h *handler) updateFormData(r *http.Request, selected []model.DeviceID, mode pickMode, filter deviceFilter) (updateForm, error) {
	f := updateForm{Policy: string(model.PolicyOnlyNewer), Filter: filter.values().Encode()}
	rows, err := h.rows(r.Context())
	if err != nil {
		return f, err
	}
	rels, err := h.d.Firmware.Releases(r.Context())
	if err != nil {
		f.Error = "The firmware index could not be loaded: " + err.Error()
	}
	for _, rel := range rels {
		f.Releases = append(f.Releases, rel.Version)
	}
	if len(f.Releases) > 0 {
		f.Release = f.Releases[0]
	}
	var uploaded []firmware.CustomImage
	if cu, ok := h.customService(); ok {
		imgs, cerr := cu.CustomImages(r.Context())
		if cerr != nil {
			f.Error = "The uploaded images could not be listed: " + cerr.Error()
		}
		for _, img := range imgs {
			if img.Artifact.Source == firmware.CustomSource {
				f.Customs = append(f.Customs, customOption{Key: img.Artifact.Custom, Version: img.Artifact.Release, Label: img.Label})
				uploaded = append(uploaded, img)
			}
		}
	}
	// "Start update" on the firmware page names a release; the way back from the preview names
	// any choice, an upload too.
	if want := r.FormValue("release"); want != "" && (slices.Contains(f.Releases, want) || slices.ContainsFunc(f.Customs, func(c customOption) bool { return customReleasePrefix+c.Key == want })) {
		f.Release = want
	}
	f.RelOpts, f.OlderRels = releaseOptions(rels, uploaded, f.Release)
	f.Parallel = h.otaParallel()
	sel := map[model.DeviceID]bool{}
	for _, id := range selected {
		sel[id] = true
	}
	blocks := h.updateBlocks(r.Context(), rows)
	// Which devices an update to the release would take: the one rule the Firmware page counts with too (#1146). An
	// uploaded image is no release to compare against, so it preselects nothing.
	var needs map[model.DeviceID]firmware.DeviceNeed
	if f.Release != "" && !strings.HasPrefix(f.Release, customReleasePrefix) {
		devs := make([]model.Device, len(rows))
		for i, row := range rows {
			devs[i] = row.Device
		}
		needs = map[model.DeviceID]firmware.DeviceNeed{}
		for _, n := range firmware.FleetNeeds(firmware.Release{Version: f.Release}, devs).Devices {
			needs[n.DeviceID] = n
		}
	}
	fams := map[string]int{}
	whyNot := map[string]int{}
	for _, row := range rows {
		d := row.Device
		blocked := blocks[d.ID]
		n, known := needs[d.ID]
		o := updateOption{Device: d, Health: row.Health.State, Blocked: blocked,
			Update: known && updatableNow(n, blocked),
			Status: label(row.Health.State), Dot: healthDot(row.Health.State), File: upstreamFile(d.Identity, f.Release)}
		o.Selected = o.Blocked == "" && (sel[d.ID] || (mode != "" && filter.match(row) && mode.picks(o)))
		f.Options = append(f.Options, o)
		if d.Identity.Family != model.ChipUnknown && o.Blocked == "" {
			fams[string(d.Identity.Family)]++
		}
		if blocked != "" {
			whyNot[blockedGroup(blocked)]++
		}
	}
	f.RelOpts = linkedFirst(f.RelOpts, uploaded, h.linkedProfiles(r.Context(), f.Options))
	f.CannotUpdate = cannotUpdateSummary(whyNot)
	for fam, n := range fams {
		f.Families = append(f.Families, familyGroup{Family: fam, Count: n})
	}
	sort.Slice(f.Families, func(i, j int) bool { return f.Families[i].Family < f.Families[j].Family })
	return f, nil
}

// linkedProfiles are the build profiles the devices the server selected run (#897): the update page lists the newest
// build of each first. A selection changed in the browser does not reorder the cards. Nil without a link store, or
// when the links cannot be read (then only the order is lost; the offer is the same).
func (h *handler) linkedProfiles(ctx context.Context, opts []updateOption) map[model.BuildProfileID]bool {
	if h.d.BuildLinks == nil {
		return nil
	}
	links, err := h.d.BuildLinks.DeviceBuildLinks(ctx)
	if err != nil {
		h.log.WarnContext(ctx, "new update: build profiles of the devices", "err", err)
		return nil
	}
	var out map[model.BuildProfileID]bool
	for _, o := range opts {
		if l, ok := links[o.Device.ID]; ok && o.Selected {
			if out == nil {
				out = map[model.BuildProfileID]bool{}
			}
			out[l.ProfileID] = true
		}
	}
	return out
}

// updateBlocks says per device why it cannot be updated right now, "" when it can. It is the one block rule of the
// New update picker and of the Firmware page's "Update N devices" count (#1146): a count that two pages work out
// separately drifts, and the person sees two numbers for the same thing. Everything it reads is the stored device
// record, the health tracker through rows (shownHealth) and the job lists; nothing is cached, so a restart or a removed
// device shows on the next request. A job list that cannot be read blocks nothing (the engine refuses a busy device
// itself; this only says so up front).
func (h *handler) updateBlocks(ctx context.Context, rows []deviceRow) map[model.DeviceID]string {
	// A device in a running transaction is refused by the engine; the picker says so up front.
	busy := map[model.DeviceID]bool{}
	planned := map[model.DeviceID]model.BatchID{} // a plan holds its device too (#604), but it is not "running"
	if h.d.Jobs != nil {
		if act, err := h.d.Jobs.ListJobs(ctx, store.JobFilter{States: activeJobStates}); err == nil {
			for _, j := range act {
				busy[j.DeviceID] = true
			}
		}
		if act, err := h.d.Jobs.ListJobs(ctx, store.JobFilter{States: []model.JobState{model.JobScheduled}}); err == nil {
			for _, j := range act {
				planned[j.DeviceID] = j.BatchID
			}
		}
	}
	out := make(map[model.DeviceID]string, len(rows))
	for _, row := range rows {
		d := row.Device
		blocked := blockedReason(d, row.Health.State)
		if blocked == "" && row.PollsFailed { // shown Unknown, tracker Offline: a version read over MQTT is no answer (#1132)
			blocked = "Never answered"
		}
		if blocked == "" && row.Health.APIOff() {
			blocked = h.apiOffBlock(ctx, d.ID, transport.ActUpdate) // online, but its HTTP API is off and MQTT cannot update it (#447)
		}
		if blocked == "" && busy[d.ID] {
			blocked = "In a running job"
		}
		if b, ok := planned[d.ID]; blocked == "" && ok {
			blocked = "Planned in " + b.TxID()
		}
		if blocked != "" {
			out[d.ID] = blocked
		}
	}
	return out
}

// updatableNow is the one rule for "an update to this release would take this device now" (#1146): it runs an older
// version, it is not blocked (updateBlocks) and a build can be chosen. A device that only needs a choice counts: the
// preview asks for the language or the build of an ESP32-S2 (#686). Unknown hardware does not: nothing can be chosen
// for it until the person names a build (Build override), so it is selectable but never preselected or counted.
func updatableNow(n firmware.DeviceNeed, blocked string) bool {
	return blocked == "" && n.Position == firmware.PosBelow && (n.Skip == "" || n.NeedsChoice)
}

// blockedGroup is the key under which a block reason is counted in the picker's summary: the plan a device is
// planned in does not split the line.
func blockedGroup(reason string) string {
	if strings.HasPrefix(reason, "Planned in ") {
		return "Planned in an update"
	}
	if reason == reasonAPIOff {
		return apiOffName // the row carries the fix text; a two-sentence reason does not belong in a comma list
	}
	return reason
}

// cannotUpdateSummary is "8 can't be updated: 5 Offline, 3 In a running job" for the picker, "" when every device is
// selectable. The most common reason comes first.
func cannotUpdateSummary(byReason map[string]int) string {
	type kv struct {
		why string
		n   int
	}
	var list []kv
	total := 0
	for why, n := range byReason {
		list = append(list, kv{why, n})
		total += n
	}
	if total == 0 {
		return ""
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].why < list[j].why
	})
	parts := make([]string, len(list))
	for i, e := range list {
		parts[i] = strconv.Itoa(e.n) + " " + e.why
	}
	return strconv.Itoa(total) + " can't be updated: " + strings.Join(parts, ", ")
}

// updateForm is the new-transaction page. GET takes a preselection from the query (links), POST
// from the form body (Update firmware in the device list's bulk bar, which posts the selection
// with the other bulk actions; a GET would carry the form's CSRF token into the URL).
func (h *handler) updateForm(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	_ = r.ParseForm() // a broken body only loses the preselection: the page itself still renders
	q := r.URL.Query()
	ids, mode := h.formIDs(r), pickMode(q.Get("select"))
	if len(ids) == 0 && mode == "" && r.Method == http.MethodGet {
		mode = "update" // a fresh page starts with every device that has an update (the prototype's default)
	}
	f, err := h.updateFormData(r, ids, mode, filterOf(q))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if r.Method == http.MethodPost { // the way back from the preview keeps the options
		f.formChoices(r)
	}
	h.showUpdateForm(w, r, http.StatusOK, f)
}

// formChoices takes the options the user chose from the posted form (the preview's "Change").
func (f *updateForm) formChoices(r *http.Request) {
	if v := r.PostFormValue("policy"); v != "" {
		f.Policy = v
	}
	f.Variant, f.Delivery = r.PostFormValue("variant"), r.PostFormValue("delivery")
	f.SkipBackup = skipBackup(r)
}

// skipBackup reads the backup choice. The picker's checkbox says "Back up each device" (it posts
// backup=1 when ticked, next to backup_shown=1); the preview's hidden fields carry skip_backup=1.
func skipBackup(r *http.Request) bool {
	if r.PostFormValue("backup_shown") == "1" {
		return r.PostFormValue("backup") != "1"
	}
	return r.PostFormValue("skip_backup") == "1"
}

func (h *handler) showUpdateForm(w http.ResponseWriter, r *http.Request, status int, f updateForm) {
	f.Base = httpBase(r)
	v := h.view(r, "New update", "updates", nil)
	h.show(w, r, status, "updates_new", v, updateNewPage(f, v.CSRF))
}

// requests builds one ota.Request per posted device. A device that runs
// minimal firmware has no variant of its own, so it gets the default
// "tasmota" build, with the variant change allowed explicitly (the preview
// says so); the user's variant override applies to everyone.
func (h *handler) requests(r *http.Request, ids []model.DeviceID) ([]ota.Request, error) {
	release := strings.TrimSpace(r.PostFormValue("release"))
	if release == "" {
		return nil, errors.New("choose a release")
	}
	// "custom:<key>" names an uploaded image; its release is the image's version.
	var custom string
	if key, ok := strings.CutPrefix(release, customReleasePrefix); ok {
		var err error
		if release, err = h.customRelease(r.Context(), key); err != nil {
			return nil, err
		}
		custom = key
	}
	variant := strings.TrimSpace(r.PostFormValue("variant"))
	delivery := model.Delivery(r.PostFormValue("delivery"))
	if delivery != model.DeliveryPull && delivery != model.DeliveryPush {
		return nil, errors.New("unknown delivery")
	}
	policy := model.UpdatePolicy(r.PostFormValue("policy"))
	switch policy {
	case model.PolicyOnlyNewer, model.PolicyReinstall, model.PolicyAllowDowngrade:
	default:
		return nil, errors.New("unknown update policy")
	}
	var reqs []ota.Request
	for _, id := range ids {
		if l := strings.TrimSpace(r.PostFormValue("language_" + strconv.FormatInt(int64(id), 10))); l != "" && !slices.ContainsFunc(languageOptions, func(o struct{ Value, Label string }) bool { return o.Value == strings.ToUpper(l) }) {
			return nil, fmt.Errorf("unknown language %q", l)
		}
		d, err := h.d.Inventory.Get(r.Context(), id)
		if err != nil {
			return nil, fmt.Errorf("device %d: %w", id, err)
		}
		q := ota.Request{DeviceID: id, Release: release, Custom: custom, Delivery: delivery, Variant: variant, AllowVariantChange: variant != "",
			Policy: policy, SkipBackup: skipBackup(r),
			// The chip build of a device that has two (ESP32-S2) is chosen per device in the preview; the engine
			// refuses a build that does not belong to the device.
			Build: strings.TrimSpace(r.PostFormValue("build_" + strconv.FormatInt(int64(id), 10))),
			// The language build of a device that reports none TasmoFleet knows (its Status 4 locale, #686); the person says it (D10).
			Language: strings.TrimSpace(r.PostFormValue("language_" + strconv.FormatInt(int64(id), 10)))}
		if q.Variant == "" && (d.Identity.Variant == "minimal" || d.Identity.Variant == "safeboot") {
			q.Variant, q.AllowVariantChange = "tasmota", true
		}
		reqs = append(reqs, q)
	}
	return reqs, nil
}

// buildAnswers handles the two buttons of a remembered row in the preview: forget_build=<device id>
// clears the memory, change_build=<device id> only asks again for this request. Either way the build the
// form carries for that device is dropped, so the device is back to "choose a build" (the choice radios
// appear, and Start ignores the row until one is chosen and rechecked). It returns the devices that must
// not get their memory applied in this request. False: the answer was written.
func (h *handler) buildAnswers(w http.ResponseWriter, r *http.Request, ids []model.DeviceID) (map[model.DeviceID]bool, bool) {
	skip := map[model.DeviceID]bool{}
	for _, field := range []string{"change_build", "forget_build"} {
		raw := strings.TrimSpace(r.PostFormValue(field))
		if raw == "" {
			continue
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		id := model.DeviceID(n)
		if err != nil || !slices.Contains(ids, id) {
			h.fail(w, r, errors.New("that device is not part of this update"))
			return nil, false
		}
		if field == "forget_build" {
			if h.d.BuildMemory == nil {
				h.fail(w, r, errors.New("nothing to forget"))
				return nil, false
			}
			d, err := h.d.Inventory.Get(r.Context(), id)
			if err != nil {
				h.fail(w, r, err)
				return nil, false
			}
			if d.BuildMemory != "" {
				if err := h.d.BuildMemory.SetBuildMemory(r.Context(), id, ""); err != nil {
					h.fail(w, r, err)
					return nil, false
				}
				h.recordFirmware(r, "device.build_forgotten", "device:"+raw, map[string]any{"build": d.BuildMemory}, "ok")
			}
		}
		skip[id] = true
		r.PostForm.Del("build_" + raw)
		r.Form.Del("build_" + raw)
	}
	return skip, true
}

// applyRememberedBuilds fills Request.Build from the device's memory for every device the person has
// not given a build in this form. It is an ordinary explicit build from there on: the engine and
// fwselect.Guard check it like a posted one, and a build the chip does not have is never applied.
// The result maps the device ids it filled to the build.
func (h *handler) applyRememberedBuilds(r *http.Request, reqs []ota.Request, skip map[model.DeviceID]bool) map[model.DeviceID]string {
	if h.d.BuildMemory == nil {
		return nil
	}
	out := map[model.DeviceID]string{}
	for i := range reqs {
		q := &reqs[i]
		if q.Build != "" || skip[q.DeviceID] {
			continue
		}
		d, err := h.d.Inventory.Get(r.Context(), q.DeviceID)
		if err != nil || d.BuildMemory == "" || !slices.Contains(fwselect.BuildOptions(d.Identity), d.BuildMemory) {
			continue
		}
		q.Build = d.BuildMemory
		out[q.DeviceID] = d.BuildMemory
	}
	return out
}

// rememberBuilds stores the build of every device an update was just started with (#186). Starting is
// the person's confirmation; a failure here is logged, the update is already running. The write does not
// depend on the browser still waiting: a request that ended must not lose the choice.
func (h *handler) rememberBuilds(r *http.Request, reqs []ota.Request) {
	if h.d.BuildMemory == nil {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	for _, q := range reqs {
		if q.Build != "s2" && q.Build != "s2cdc" { // only the ESP32-S2 builds are remembered
			continue
		}
		if err := h.d.BuildMemory.SetBuildMemory(ctx, q.DeviceID, q.Build); err != nil {
			h.log.WarnContext(ctx, "remember chip build", "device", q.DeviceID, "err", err)
		}
	}
}

type previewRow struct {
	Device   model.Device
	Item     ota.PreviewItem
	Go       bool
	Note     string
	From, To string // the version now and after the update
	Size     int64  // the file's size, 0 unknown
	Push     bool   // "push where possible" was chosen: the row says its delivery
	// BuildOptions are the builds to choose from when the device is refused only because its chip has
	// two builds (ESP32-S2); Build is the one the user chose (the row then goes ahead).
	BuildOptions []buildOption
	Build        string
	// Remembered: Build comes from the device's memory (#186), not from the person's pick in this form.
	// The row shows it with Change and Forget, no radios: what the screen says is what Start takes.
	Remembered bool
	// LanguageChoice: the row waits for the language build of the device (its Status 4 locale names none TasmoFleet knows, #686);
	// Language is the one chosen, "" before the choice.
	LanguageChoice bool
	Language       string
}

// StepOffered: the device is refused only because its firmware is too old for the release (#892); the step
// release (Item.StepRelease) is offered for it as a preview of its own.
func (r previewRow) StepOffered() bool { return !r.Go && r.Item.StepRelease != "" }

// WhyText is the reason line of a row that is not updated. A device that runs a newer version than the
// release is skipped because the policy does not allow a downgrade, and the line says which choice does (#1586).
func (r previewRow) WhyText() string {
	t := humanReason(r.Item.Reason)
	if r.Item.SkipNewer {
		t = sentence(t) + " To install it anyway, go Back, open Advanced and choose \u201c" + policyDowngradeLabel + "\u201d."
	}
	return t
}

// languageOptions are the upstream language builds a person can say a device runs: English, then
// the builds of the fwselect language table, the one list the detection uses too (#509).
var languageOptions = func() []struct{ Value, Label string } {
	opts := []struct{ Value, Label string }{{fwselect.LanguageEnglish, "English"}}
	for _, l := range fwselect.Languages() {
		opts = append(opts, struct{ Value, Label string }{l.Suffix, l.Name})
	}
	return opts
}()

// LanguageName is the field name of the select that chooses the language build of the device.
func (r previewRow) LanguageName() string {
	return "language_" + strconv.FormatInt(int64(r.Device.ID), 10)
}

// VariantChoiceText explains a refusal that only the build override lifts (fwselect.ErrVariantChoiceNeeded):
// the device runs a firmware TasmoFleet does not replace unasked, in the words the Firmware page uses for it
// (firmware.ErrCustomFirmware). Only a chip with build options also needs the build chosen.
func (r previewRow) VariantChoiceText() string {
	t := "This device " + firmware.ErrCustomFirmware.Error() + `: go Back, open Advanced and enter "tasmota" as the build override`
	if len(r.BuildOptions) > 0 {
		t += ", then choose the build"
	}
	return t + "."
}

// PathText says how the update reaches the device: the chooser's sentence for its path, the same text the device page
// shows for the same facts (#987). A row without a path keeps the chooser's reason as it is; the row's refusal shows it too.
func (r previewRow) PathText() string {
	if r.Item.Path == transport.None {
		return r.Item.PathText
	}
	return sentence(r.Item.PathText)
}

// buildOption is one chip build the user may choose for a device.
type buildOption struct {
	Value, Label, Text string
}

// buildTexts say, in one line each, what the S2 builds are for (Tasmota's own docs: s2 is the
// standard build, s2cdc is for boards whose USB port is the chip's native USB with the CDC console).
var buildTexts = map[string][2]string{
	"s2":    {"s2: standard", "USB serial via a UART bridge"},
	"s2cdc": {"s2cdc", "for boards whose USB port is the chip's native USB (CDC console)"},
}

func buildOptionsFor(id model.Identity) []buildOption {
	var out []buildOption
	for _, b := range fwselect.BuildOptions(id) {
		t := buildTexts[b]
		out = append(out, buildOption{Value: b, Label: t[0], Text: t[1]})
	}
	return out
}

// BuildName is the field name of the radio group that chooses the build of the device.
func (r previewRow) BuildName() string { return "build_" + strconv.FormatInt(int64(r.Device.ID), 10) }

// DeliveryText says how a device that is updated gets its file when push
// where possible was chosen; "" for the download delivery.
func (r previewRow) DeliveryText() string {
	switch {
	case !r.Go || !r.Push:
		return ""
	case r.Item.Delivery == model.DeliveryPush && r.Item.ViaSafeboot:
		return "Push upload through safeboot (the device restarts into its safeboot partition first)."
	case r.Item.Delivery == model.DeliveryPush:
		return "Push upload."
	case r.Item.DeliveryNote != "":
		return "Downloads instead: " + r.Item.DeliveryNote + "."
	}
	return "Downloads instead."
}

// FileText is the file a device gets and its size: "tasmota32.bin · 1.9 MiB".
func (r previewRow) FileText() string {
	if r.Size > 0 {
		return r.Item.Filename + " · " + humanBytes(r.Size)
	}
	return r.Item.Filename
}

// Tone is the badge colour of a device that is not updated: refused is a block, skip is neutral.
func (r previewRow) Tone() ui.Tone {
	if r.Item.Decision == "refuse" {
		return ui.ToneDanger
	}
	return ui.ToneNeutral
}

// Upgrades is the number of devices the update would start on.
func (p previewPage) Upgrades() int {
	n := 0
	for _, r := range p.Rows {
		if r.Go {
			n++
		}
	}
	return n
}

// Refused counts the rows the engine refuses: they are blocked, not just left alone. A device
// that waits for the user's build choice is counted by ChoosingBuilds instead.
func (p previewPage) Refused() int {
	n := 0
	for _, r := range p.Rows {
		if r.Item.Decision == "refuse" && len(r.BuildOptions) == 0 && !r.LanguageChoice && !r.StepOffered() {
			n++
		}
	}
	return n
}

// ChoosingLanguages counts the devices that wait for the user to say their language build.
func (p previewPage) ChoosingLanguages() int {
	n := 0
	for _, r := range p.Rows {
		if r.LanguageChoice {
			n++
		}
	}
	return n
}

// StepIDs are the devices that are offered the settings-migration step (#892): the action "Preview Tasmota
// 16.0.0" opens an ordinary preview of the step release for exactly these devices.
func (p previewPage) StepIDs() []string {
	var ids []string
	for _, r := range p.Rows {
		if r.StepOffered() {
			ids = append(ids, strconv.FormatInt(int64(r.Device.ID), 10))
		}
	}
	return ids
}

// StepActionText is the label of the step action.
func (p previewPage) StepActionText() string {
	if n := len(p.StepIDs()); n != 1 {
		return "Preview Tasmota " + fwselect.StepRelease + " for these " + strconv.Itoa(n) + " devices"
	}
	return "Preview Tasmota " + fwselect.StepRelease + " for this device"
}

// ChoosingBuilds counts the devices that wait for the user to choose a chip build.
func (p previewPage) ChoosingBuilds() int {
	n := 0
	for _, r := range p.Rows {
		if len(r.BuildOptions) > 0 {
			n++
		}
	}
	return n
}

// Skips counts the devices that need nothing (already at the target); a refused device is not one of them.
func (p previewPage) Skips() int {
	return len(p.Rows) - p.Upgrades() - p.Refused() - p.ChoosingBuilds() - p.ChoosingLanguages() - len(p.StepIDs())
}

type previewPage struct {
	ReleaseText string // the release as the user chose it, "custom: label (version)" for an upload
	Form        updateForm
	Rows        []previewRow
	Builds      map[string]string // device id -> the build the user chose (rows that go ahead only)
	// RememberedIDs are the devices whose entry in Builds comes from the memory (not from the person).
	RememberedIDs map[string]bool
	Languages     map[string]string // device id -> the language build the user said (rows that go ahead only)
	When          whenState         // the "When" card and the plan's "Starts" row
	IDs           []string          // the devices the update starts on
	Picked        []string          // every device the user picked (the way back to the picker)
	Error         string

	Base     string
	Parallel int      // devices updated at a time
	Files    []string // the different files the devices get, in row order
	Bytes    int64    // what is sent to the devices in total (0 unknown)
	FwDir    string   // the directory the devices fetch from (pull), "" unknown
}

// SharedPath is the update path sentence that most rows going ahead share (the first of them wins a tie), "" when no
// row goes ahead. The preview says it once in the Summary and a row prints its own only where it differs (#1134), so
// 18 devices on one path do not read it 18 times. The wording stays the chooser's (#987): this only groups it.
func (p previewPage) SharedPath() string {
	count, first := map[string]int{}, map[string]int{}
	for i, r := range p.Rows {
		if t := r.PathText(); r.Go && t != "" {
			if count[t] == 0 {
				first[t] = i
			}
			count[t]++
		}
	}
	best := ""
	for t, n := range count {
		if best == "" || n > count[best] || (n == count[best] && first[t] < first[best]) {
			best = t
		}
	}
	return best
}

// Delivery says how the files reach the devices: the text before the address the devices fetch
// from, that address ("" for a push upload or when it is unknown), and the text after it.
func (p previewPage) Delivery() (lead, url, tail string) {
	pushed, pulled := 0, 0
	for _, r := range p.Rows {
		switch {
		case !r.Go:
		case r.Item.Delivery == model.DeliveryPush:
			pushed++
		default:
			pulled++
		}
	}
	switch {
	case pushed > 0 && pulled == 0:
		lead = "TasmoFleet uploads each file to its device"
	case pushed > 0 && p.FwDir != "":
		lead, url = "TasmoFleet uploads the file to "+plural(pushed, "device")+"; the others fetch theirs from ", p.FwDir
	case pushed > 0:
		lead = "TasmoFleet uploads the file to " + plural(pushed, "device") + "; the others fetch theirs from TasmoFleet"
	case p.FwDir != "":
		lead, url = "Each device fetches its file from ", p.FwDir
	default:
		lead = "Each device fetches its file from TasmoFleet"
	}
	tail = " · " + strconv.Itoa(p.Parallel) + " at a time"
	if p.Form.SkipBackup {
		return lead, url, tail + " · no backup"
	}
	return lead, url, tail + " · backup first"
}

func (h *handler) updatePreview(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	when := parseStart(nil, h.d.Clock.Now())
	if r.PostFormValue("when") == "at" {
		when = planAgainStart(r.PostForm, h.d.Clock.Now()) // "Plan again…": the time choice of the plan
	}
	h.showPreview(w, r, when, http.StatusOK)
}

// showPreview answers with the preview of the posted devices and options (r is parsed). when is the state of
// the "When" card: the default "Start now" for a fresh preview, or the refused choice of "Start update".
func (h *handler) showPreview(w http.ResponseWriter, r *http.Request, when whenState, status int) {
	ids := h.formIDs(r)
	skipMemory, ok := h.buildAnswers(w, r, ids)
	if !ok {
		return
	}
	apiOff := h.updateAPIOff(r.Context(), ids)
	redo := func(msg string) {
		f, err := h.updateFormData(r, ids, "", deviceFilter{})
		if err != nil {
			h.fail(w, r, err)
			return
		}
		f.Error = msg
		f.Release = r.PostFormValue("release")
		f.formChoices(r)
		f.RelOpts = checked(f.Release, "", f.RelOpts)
		for i := range f.OlderRels {
			f.OlderRels[i].Checked = f.OlderRels[i].Value == f.Release
		}
		h.showUpdateForm(w, r, http.StatusUnprocessableEntity, f)
	}
	if len(ids) == 0 {
		redo("Select at least one device.")
		return
	}
	if apiOff != "" {
		redo(apiOff)
		return
	}
	reqs, err := h.requests(r, ids)
	if err != nil {
		redo(err.Error())
		return
	}
	remembered := h.applyRememberedBuilds(r, reqs, skipMemory)
	items, err := h.d.OTA.Preview(r.Context(), reqs)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	p := previewPage{Form: updateForm{
		Release: strings.TrimSpace(r.PostFormValue("release")), Policy: string(reqs[0].Policy), Variant: r.PostFormValue("variant"),
		SkipBackup: skipBackup(r),
		Delivery:   r.PostFormValue("delivery"),
	}}
	p.ReleaseText = "Tasmota " + reqs[0].Release
	if reqs[0].Custom != "" {
		p.ReleaseText = h.customText(r.Context(), reqs[0].Custom, reqs[0].Release)
	}
	byID := map[model.DeviceID]ota.Request{}
	for _, q := range reqs {
		byID[q.DeviceID] = q
		p.Picked = append(p.Picked, strconv.FormatInt(int64(q.DeviceID), 10))
	}
	p.Base, p.Parallel = httpBase(r), h.otaParallel()
	files := map[string]bool{}
	for _, it := range items {
		d, _ := h.d.Inventory.Get(r.Context(), it.DeviceID) // a vanished device shows as an empty name
		q := byID[it.DeviceID]
		row := previewRow{Device: d, Item: it, Go: it.Decision != "refuse" && it.Decision != "skip",
			From: d.Identity.Version, To: q.Release, Push: q.Delivery == model.DeliveryPush}
		if it.BuildChoice {
			row.BuildOptions = buildOptionsFor(d.Identity)
		}
		row.Build = q.Build
		if row.Go && remembered[it.DeviceID] != "" && q.Build == remembered[it.DeviceID] {
			row.Remembered = true
			row.BuildOptions = nil
		}
		row.LanguageChoice, row.Language = it.LanguageChoice, q.Language
		if row.Go && q.Language != "" {
			if p.Languages == nil {
				p.Languages = map[string]string{}
			}
			p.Languages[strconv.FormatInt(int64(it.DeviceID), 10)] = q.Language
		}
		if row.Go && row.Remembered {
			if p.RememberedIDs == nil {
				p.RememberedIDs = map[string]bool{}
			}
			p.RememberedIDs[strconv.FormatInt(int64(it.DeviceID), 10)] = true
			if p.Builds == nil {
				p.Builds = map[string]string{}
			}
			p.Builds[strconv.FormatInt(int64(it.DeviceID), 10)] = q.Build
		} else if row.Go && q.Build != "" {
			row.Note = "Build " + q.Build + ", chosen by you."
			if p.Builds == nil {
				p.Builds = map[string]string{}
			}
			p.Builds[strconv.FormatInt(int64(it.DeviceID), 10)] = q.Build
		} else if q.AllowVariantChange && r.PostFormValue("variant") == "" {
			row.Note = "Runs " + d.Identity.Variant + ": installs the default tasmota build."
		}
		if row.Go {
			p.IDs = append(p.IDs, strconv.FormatInt(int64(it.DeviceID), 10))
			if q.Custom == "" && it.Filename != "" {
				// The preview has just put the file into the cache, so this is a lookup.
				if a, err := h.d.Firmware.Ensure(r.Context(), q.Release, it.Filename); err == nil {
					row.Size = a.Size
					if it.Delivery != model.DeliveryPush {
						p.FwDir = strings.TrimSuffix(h.d.Firmware.URLFor(a), a.Filename)
					}
				}
			}
			p.Bytes += row.Size
			if it.Filename != "" && !files[it.Filename] {
				files[it.Filename] = true
				p.Files = append(p.Files, it.Filename)
			}
		}
		p.Rows = append(p.Rows, row)
	}
	p.When = when
	p.When.Picks = h.startPicksFor(r, when.Now)
	v := h.view(r, "New update", "updates", nil)
	h.show(w, r, status, "updates_preview", v, updatePreviewPage(p, v.CSRF))
}

// startPicksFor are the quick picks for this person: "Like last time" repeats the weekday and time of the start
// they chose last, taken from their own newest job that was given a start time.
func (h *handler) startPicksFor(r *http.Request, now time.Time) []startPick {
	var last time.Time
	if h.d.Jobs != nil {
		jobs, err := h.d.Jobs.ListJobs(r.Context(), store.JobFilter{CreatedBy: actor(r), Scheduled: true, Limit: 1})
		if err != nil {
			h.log.WarnContext(r.Context(), "last scheduled start for the quick picks", "err", err) // no suggestion; the other picks stay
		} else if len(jobs) > 0 {
			last = jobs[0].StartAt
		}
	}
	return startPicks(now, last)
}

// updateAPIOff names the selected devices whose HTTP API is off and which nothing else can update (#447), with
// the reason; "" when none. They are refused before anything starts, as the picker already greys them out. The
// delivery asked for does not change that: with the API off only a download started over MQTT can update a device,
// for pull and push alike, because the upload over MQTT is not offered (#262 was not shipped: no request allows it,
// and the engine refuses that path).
func (h *handler) updateAPIOff(ctx context.Context, ids []model.DeviceID) string {
	var b strings.Builder
	for _, id := range ids {
		if why := h.apiOffBlock(ctx, id, transport.ActUpdate); why != "" {
			d, _ := h.d.Inventory.Get(ctx, id) // a vanished device shows as an empty name
			fmt.Fprintf(&b, "%s: %s ", d.Name, why)
		}
	}
	return strings.TrimSpace(b.String())
}

func (h *handler) updateSubmit(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	if apiOff := h.updateAPIOff(r.Context(), h.formIDs(r)); apiOff != "" {
		h.message(w, r, http.StatusConflict, h.view(r, "Update refused", "updates", "Nothing was started. "+apiOff))
		return
	}
	when := parseStart(r.PostForm, h.d.Clock.Now())
	if when.Err != "" {
		// Nothing starts on a time the person did not mean: the preview comes back with their choice kept.
		if picked := r.PostForm["picked"]; len(picked) > 0 {
			r.PostForm["id"] = picked // the devices the preview showed, also those it did not take along
		}
		// Start posts a remembered build only so that it flashes what the screen showed. Drawn again, that echo is
		// not the person's own pick: without it the row stays remembered, with Change and Forget (#186).
		for _, id := range h.formIDs(r) {
			k := "build_" + strconv.FormatInt(int64(id), 10)
			if d, err := h.d.Inventory.Get(r.Context(), id); err == nil && d.BuildMemory != "" && r.PostForm.Get(k) == d.BuildMemory {
				delete(r.PostForm, k)
			}
		}
		h.showPreview(w, r, when, http.StatusUnprocessableEntity)
		return
	}
	reqs, err := h.requests(r, h.formIDs(r))
	if err == nil && len(reqs) == 0 {
		err = errors.New("nothing to update")
	}
	for i := range reqs {
		reqs[i].StartAt = when.Start // one start for the whole transaction; zero starts at once
	}
	var id model.BatchID
	if err == nil {
		id, err = h.d.OTA.Submit(r.Context(), actor(r), reqs)
	}
	var refused *ota.RefusedError
	switch {
	case errors.As(err, &refused):
		var b strings.Builder
		for _, x := range refused.Refused {
			d, _ := h.d.Inventory.Get(r.Context(), x.DeviceID) // a vanished device shows as an empty name
			fmt.Fprintf(&b, "%s: %s. ", d.Name, x.Reason)
		}
		v := h.view(r, "Update refused", "updates", "Nothing was started. "+b.String())
		h.message(w, r, http.StatusConflict, v)
	case errors.Is(err, devlock.ErrBusy):
		h.message(w, r, http.StatusConflict, h.view(r, "Update not started", "updates",
			"Nothing was started. Another operation on a selected device is running ("+busyHolder(err)+")."))
	case err != nil:
		h.message(w, r, http.StatusUnprocessableEntity, h.view(r, "Update not started", "updates", err.Error()))
	default:
		detail := map[string]any{
			"devices": len(reqs), "release": reqs[0].Release, "variant": reqs[0].Variant, "policy": string(reqs[0].Policy),
		}
		if !when.Start.IsZero() {
			detail["start_at"] = when.Start.UTC().Format(time.RFC3339)
		}
		h.recordFirmware(r, "transaction.start", "transaction:"+strconv.FormatInt(int64(id), 10), detail, "ok")
		h.auditCustomUse(r, id, reqs)
		h.rememberBuilds(r, reqs)
		redirect(w, r, "/transactions/"+strconv.FormatInt(int64(id), 10))
	}
}

type jobView struct {
	Job         model.Job
	Device      string
	FromVersion string // the device's version now (a queued job has not detected it yet)
	Active      bool
	Base        string
	CanRetry    bool   // a finished failed or cancelled job: offer "Retry"
	NeverRan    bool   // ended without ever starting (not started, or its plan was cancelled): "Plan again…", never Retry
	Step        int    // 0..jobSteps, drives the progress bar
	StepLabel   string // what the device is doing now
	Log         []logLine
	// The story of a planned job (#604), read from its events: when it started (start_due), when TasmoFleet came
	// back and found it too late (not_started), and who cancelled it before its start and when.
	StartedAt, NotStartedAt, CancelledAt time.Time
	CancelledBy                          string
	// A policy job's read-back (#947): the detail of its done event and the lines its Apply left out.
	PolicyDone    string
	PolicySkipped []string
}

// logLine is one line of the per-device update log (a persisted job event).
type logLine struct {
	At   time.Time
	Text string
	Err  bool // the event reports a failure
	// To and Detail are the event's own target state and detail, as stored: the log of a failed device drops the
	// ending event that only says again what its error line says (selectedLog), judged on these, never on the text.
	To     model.JobState
	Detail string
}

type batchPage struct {
	Batch  model.BatchID
	Jobs   []jobView
	Active bool
	Base   string
	// summary bar
	Total, Done, Running, Queued, Failed int
	RetryOf                              model.BatchID   // this job retries that one (0: not a retry)
	RetriedBy                            []model.BatchID // retries of this job, oldest first
	Canceled                             int
	CancelPending                        int    // still running, but a cancel was requested: it stops after the current step
	By                                   string // who started it
	// Planned jobs wait for their start (#604). NotStarted and Early are cancelled jobs that never ran: the
	// start passed while TasmoFleet was down, or a person cancelled the plan.
	Planned, NotStarted, Early int
}

func (h *handler) jobViews(r *http.Request, f store.JobFilter) ([]jobView, bool, error) {
	jobs, err := h.d.Jobs.ListJobs(r.Context(), f)
	if err != nil {
		return nil, false, err
	}
	names, versions := map[model.DeviceID]string{}, map[model.DeviceID]string{}
	if devs, err := h.d.Inventory.List(r.Context()); err == nil {
		for _, d := range devs {
			names[d.ID], versions[d.ID] = d.Name, d.Identity.Version
		}
	}
	var out []jobView
	any := false
	for _, j := range jobs {
		v := jobView{Job: j, Device: names[j.DeviceID], FromVersion: versions[j.DeviceID], Active: !j.State.Terminal(), Base: httpBase(r)}
		v.Step, v.StepLabel = jobStep(j.State, j.Stage)
		if j.NotStarted {
			v.StepLabel = "Not started" // nobody cancelled it: its start time passed while TasmoFleet was down (#603)
		}
		switch {
		case j.IsPolicy(), j.IsTemplate():
			v.Step, v.StepLabel = policyStep(j.State)
		case j.IsCommand():
			v.Step, v.StepLabel = commandStep(j.State)
		case j.IsBackup():
			v.Step, v.StepLabel = backupStep(j.State)
		}
		if v.Active && j.CancelRequested {
			v.StepLabel = msgStepCancelRequested(v.StepLabel) // a flash cannot be stopped: the job ends after this step
		}
		if evs, err := h.d.Jobs.JobEvents(r.Context(), j.ID); err == nil {
			if j.IsPolicy() {
				v.PolicyDone, v.PolicySkipped = policyDoneDetail(evs), policySkipped(evs)
			}
			for i, e := range evs {
				loader := eventLoader(evs, i)
				text := eventText(e, j, h.pr, eventStageMinimal(evs, i, j) || loader == "minimal")
				if t, ok := loaderText(e); ok && loader == "safeboot" {
					text = t
				}
				if t, ok := oldImageLegText(e, j, eventStageMinimal(evs, i, j)); ok && loader == legOldImage {
					text = t
				}
				v.Log = append(v.Log, logLine{At: e.At, Text: text, Err: errEvents[e.Event] || e.To == model.JobFailed, To: e.To, Detail: e.Detail})
				switch {
				case e.Event == "start_due":
					v.StartedAt = e.At
				case e.Event == "not_started":
					v.NotStartedAt = e.At
				case e.Event == "cancel" && e.From == model.JobScheduled && e.To == model.JobCancelled:
					v.CancelledAt = e.At
					v.CancelledBy, _ = strings.CutPrefix(e.Detail, "cancelled by ")
				}
			}
		}
		// A job that never ran (its start passed while TasmoFleet was down, or a person cancelled the plan) is not
		// retried: a retry starts at once, which is not what was planned. "Plan again…" is the way on. The
		// deciding fact is the cancel out of the scheduled state, whenever it came: after the start time too, while
		// the engine was still retrying a device that refused (#792). The times are the answer where it is missing.
		v.NeverRan = neverRan(j) || (j.State == model.JobCancelled && !v.CancelledAt.IsZero())
		v.CanRetry = (j.State == model.JobFailed || j.State == model.JobCancelled) && !v.NeverRan
		any = any || v.Active
		out = append(out, v)
	}
	return out, any, nil
}

func (h *handler) batchID(w http.ResponseWriter, r *http.Request) (model.BatchID, bool) {
	n, err := strconv.ParseInt(r.PathValue("batch"), 10, 64)
	if err != nil || n <= 0 {
		h.notFoundBatch(w, r)
		return 0, false
	}
	return model.BatchID(n), true
}

func (h *handler) batchData(w http.ResponseWriter, r *http.Request) (batchPage, bool) {
	id, ok := h.batchID(w, r)
	if !ok {
		return batchPage{}, false
	}
	jobs, active, err := h.jobViews(r, store.JobFilter{BatchID: id})
	if err != nil {
		h.fail(w, r, err)
		return batchPage{}, false
	}
	if len(jobs) == 0 {
		h.notFoundBatch(w, r)
		return batchPage{}, false
	}
	p := batchPage{Batch: id, Jobs: jobs, Active: active, Base: httpBase(r), Total: len(jobs)}
	for _, j := range jobs {
		if j.Active && j.Job.CancelRequested {
			p.CancelPending++
		}
		switch j.Job.State { //nolint:exhaustive // every other state counts as running
		case model.JobSucceeded:
			p.Done++
		case model.JobFailed:
			p.Failed++
		case model.JobCancelled:
			p.Canceled++
			if j.Job.NotStarted {
				p.NotStarted++
			} else if j.NeverRan {
				p.Early++
			}
		case model.JobQueued:
			p.Queued++
		case model.JobScheduled:
			p.Planned++
		default:
			p.Running++
		}
	}
	p.By = jobs[0].Job.CreatedBy
	if h.d.Batches != nil {
		if b, err := h.d.Batches.GetBatch(r.Context(), id); err == nil {
			p.RetryOf = b.RetryOf
		}
		if rs, err := h.d.Batches.BatchRetries(r.Context(), id); err == nil {
			for _, b := range rs {
				p.RetriedBy = append(p.RetriedBy, b.ID)
			}
		}
	}
	return p, true
}

// batchLive is the transaction page's body for its own refresh (job events, every 3 s while
// it runs), with the same device's log open (?job=).
func (h *handler) batchLive(w http.ResponseWriter, r *http.Request) {
	p, ok := h.txnPageData(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := txnLiveBody(p).Render(r.Context(), w); err != nil {
		h.log.WarnContext(r.Context(), "render transaction", "err", err)
	}
}

func (h *handler) batchPage(w http.ResponseWriter, r *http.Request) {
	p, ok := h.txnPageData(w, r)
	if !ok {
		return
	}
	// A job lives on the Activity tab, whoever started it (#1000): the trail tells where the page is,
	// not where the person came from. A "Make compliant" or template run is in that list like any other.
	v := h.view(r, p.ID, "transactions", nil)
	v.Live = true
	p.CSRF = v.CSRF
	h.show(w, r, http.StatusOK, "update_batch", v, batchPageView(p))
}

// txnPageData builds one transaction's page from its jobs.
func (h *handler) txnPageData(w http.ResponseWriter, r *http.Request) (txnPage, bool) {
	b, ok := h.batchData(w, r)
	if !ok {
		return txnPage{}, false
	}
	// devices in the order they were added to the transaction (the store lists the newest first)
	sort.SliceStable(b.Jobs, func(i, j int) bool { return b.Jobs[i].Job.ID < b.Jobs[j].Job.ID })
	first := b.Jobs[0].Job
	p := txnPage{CSRF: h.d.Guard.CSRFToken(r), Base: b.Base, Batch: b.Batch, ID: b.Batch.TxID(), Title: txTitle(first, b.Total), Policy: first.IsPolicy(), Active: b.Active,
		Total: b.Total, Done: b.Done, Running: b.Running, Queued: b.Queued, Failed: b.Failed, Canceled: b.Canceled, CancelPending: b.CancelPending,
		RetryOf: b.RetryOf, RetriedBy: b.RetriedBy, HideFullLinks: h.simpleMode(r)}
	p.State, p.StateTone = txResult(b.Done, b.Running, b.Queued, b.Failed, b.Canceled)
	p.State, p.StateTone = schedResult(p.State, p.StateTone, schedCounts{Total: b.Total, Planned: b.Planned, Running: b.Running, Queued: b.Queued, NotStarted: b.NotStarted, Early: b.Early})
	p.Planned = b.Planned
	// Nothing of it has run: a plan that waits, or one that ended without starting.
	p.Waiting = b.Planned > 0 && b.Running+b.Queued+b.Done == 0
	p.NeverRan = b.NotStarted+b.Early == b.Total
	if p.NeverRan && b.Early == b.Total {
		p.State, p.StateTone = "Cancelled before start", ui.ToneNeutral
	}
	p.Bar = ui.TxnData{OK: b.Done, Failed: b.Failed, Active: b.Running, Total: b.Total}
	if p.NeverRan {
		p.Bar.Stopped = b.Total // drawn grey: nobody failed, nothing ran
	}
	p.RetryN = b.Failed
	if !b.Active {
		p.RetryN += b.Canceled - b.NotStarted - b.Early // what never ran is planned again, not retried
	}
	p.CancelText = msgCancelRemaining(b.Queued)
	who := h.pr.Text(b.By)
	switch {
	case first.IsTemplate():
		p.Template, p.Policy = true, false
		p.Title = "Apply GPIO template"
		p.SubPre, p.SubAt = "started from GPIO templates by "+who+" on ", first.CreatedAt
		p.SubPost = " · " + h.templateFacts(r, b.Batch) + plural(b.Total, "device") + ", one at a time"
		p.Bar.Stopped = b.Canceled
		p.CancelText = msgCancelRemainingTemplate(b.Queued)
		// A failed template is not re-run: the person checks the devices again and gets a fresh preview.
		p.RetryN = 0
		p.State = strings.NewReplacer("succeeded", "applied", "cancelled", "stopped").Replace(p.State)
		if !b.Active && b.Failed+b.Canceled > 0 {
			c := h.templateCheckAgain(r, b.Batch, b.Jobs)
			p.CheckAgain = &c
		}
	case p.Policy:
		changes := 0
		for _, j := range b.Jobs {
			changes += len(commandLines(j.Job.Commands))
		}
		p.Title = "Make compliant"
		p.Sub = "started from Policy by " + who + " · " + plural(b.Total, "device") + " · " + plural(changes, "change")
		p.Status = policyStatus(b.Active, b.Total, b.Done, b.Failed+b.Canceled)
	case first.IsUpdate():
		par := first.BatchParallel
		if par == 0 {
			par = h.otaParallel()
		}
		tail := strconv.Itoa(par) + " at a time"
		if first.SkipBackup {
			tail += " · no backup"
		} else {
			tail += " · backup first"
		}
		p.Sub = "started by " + who + " · " + tail
		if !first.StartAt.IsZero() {
			p.Sched = h.txnSchedOf(r, b, first, who, tail, h.d.Clock.Now())
		}
	default:
		p.Sub = "started by " + who
		if first.BatchParallel > 0 {
			p.Sub += " · " + strconv.Itoa(first.BatchParallel) + " at a time"
		}
	}
	sel := h.selectedJob(r, b.Jobs)
	// A plan that has not run has no log to read: no device is the open one, and none is highlighted.
	noLog := (p.Waiting && b.Failed == 0) || p.NeverRan
	p.LiveURL = b.Base + "/transactions/" + bid(b.Batch) + "/live"
	if sel != nil {
		p.LiveURL += "?job=" + jid(sel.Job.ID)
	}
	names := map[model.JobID]string{}
	for _, j := range b.Jobs {
		names[j.Job.ID] = j.Device
	}
	for _, j := range b.Jobs {
		if p.Template {
			p.TCards = append(p.TCards, templateCardOf(j, b.Base, names, h.templateBackup(r, j.Job)))
			continue
		}
		if p.Policy {
			p.Cards = append(p.Cards, fixCardOf(j, b.Base))
			continue
		}
		row := txnRow{JobID: j.Job.ID, Name: j.Device, Href: b.Base + "/transactions/" + bid(b.Batch) + "?job=" + jid(j.Job.ID), Selected: sel != nil && sel.Job.ID == j.Job.ID && !noLog}
		if j.Device != "" { // a device that is gone has no page to open
			row.DeviceHref = b.Base + "/devices/" + strconv.FormatInt(int64(j.Job.DeviceID), 10)
		}
		if j.Job.State == model.JobFailed {
			row.Err = jobErrorText(j.Job) // why it failed, where the person looks (#1147); a cancelled job's old error is not its end
		}
		if j.Job.State == model.JobFailed && p.FirstFailed == 0 {
			p.FirstFailed = j.Job.ID
		}
		row.Badge, row.Tone = jobBadge(j.Job)
		if j.Job.IsUpdate() {
			row.Upload = j.Job.Delivery == model.DeliveryPush
			row.Build = j.Job.TargetBuild
			row.From, row.To = j.Job.IdentityBefore.Version, j.Job.TargetRelease
			if row.From == "" {
				row.From = j.FromVersion
			}
		} else {
			row.To = txTarget(j.Job)
		}
		if j.Active && j.Job.State != model.JobQueued && j.Job.State != model.JobScheduled {
			row.Bar, row.Pct = true, j.Step*100/jobSteps
		}
		p.Rows = append(p.Rows, row)
	}
	if sel != nil && !p.Policy && !p.Template && !noLog {
		s := &txnSel{JobID: sel.Job.ID, DeviceID: sel.Job.DeviceID, Name: sel.Device,
			CanCancel: sel.Active && !sel.Job.CancelRequested, CanRetry: sel.CanRetry && !b.Active}
		s.Log = selectedLog(*sel)
		p.Sel = s
	}
	p.Live = txnLiveText(p)
	return p, true
}

// selectedLog is the log of the open device. A job that has failed opens its log with its error, once: the engine
// stores the reason on the ending event as well, and that event would say it a second time ("Timeout device did not
// come back", then "Error: device did not come back"). The ending event is recognised by what it stored (its target
// state is the job's state, its detail the job's error or the tail of it), never by its words: the machine stores the
// error either as it is, or as withErr(reason, err) = "reason: err" next to the event's Detail err (ota/machine.go).
// A job that has not failed keeps its error at the end of the log, where it happened: a running one has no ending
// yet, and a cancelled one may carry an error of an earlier try that is not why it ended.
func selectedLog(j jobView) []logLine {
	reason := jobErrorText(j.Job)
	if reason == "" {
		return append([]logLine(nil), j.Log...)
	}
	if j.Job.State != model.JobFailed {
		return append(append([]logLine(nil), j.Log...), logLine{At: j.Job.UpdatedAt, Text: msgLogError(reason), Err: true})
	}
	end := -1
	for i := len(j.Log) - 1; i >= 0; i-- {
		d := j.Log[i].Detail
		if j.Log[i].To == j.Job.State && d != "" && (d == j.Job.LastError || strings.HasSuffix(j.Job.LastError, ": "+d)) {
			end = i
			break
		}
	}
	first := logLine{At: j.Job.UpdatedAt, Text: msgLogError(reason), Err: true}
	out := make([]logLine, 0, len(j.Log)+1)
	if end >= 0 {
		first.At = j.Log[end].At
	}
	out = append(out, first)
	for i, l := range j.Log {
		if i != end {
			out = append(out, l)
		}
	}
	return out
}

// txnLiveText is the sentence the page's live region carries: the counts of the transaction in words. A screen reader
// hears it when the counts change; the device rows and the log are not announced.
func txnLiveText(p txnPage) string {
	one := p.Total == 1
	switch {
	case p.Policy:
		return p.Status
	case p.Sched != nil && p.Sched.Kind == "notstarted":
		if one {
			return "1 device not started"
		}
		return fmt.Sprintf("%d devices not started", p.Total)
	case p.NeverRan:
		if one {
			return "1 device cancelled"
		}
		return fmt.Sprintf("%d devices cancelled", p.Total)
	case p.Waiting && p.Failed == 0:
		return "Waiting for the planned start"
	}
	kind := "done"
	if p.Template {
		kind = "applied"
	}
	trouble := "plain"
	switch {
	case p.Failed > 0 && p.Canceled > 0:
		trouble = "both"
	case p.Failed > 0:
		trouble = "failed"
	case p.Canceled > 0:
		trouble = "cancelled"
	}
	return fmt.Sprintf(txnLiveFormats[kind][trouble], p.Done, p.Total, p.Failed, p.Canceled)
}

// selectedJob is the device whose log is open: the one named by ?job=, else the first failed
// one, else the first that is running, else the first.
func (h *handler) selectedJob(r *http.Request, jobs []jobView) *jobView {
	if len(jobs) == 0 {
		return nil
	}
	if n, err := strconv.ParseInt(r.URL.Query().Get("job"), 10, 64); err == nil {
		for i := range jobs {
			if int64(jobs[i].Job.ID) == n {
				return &jobs[i]
			}
		}
	}
	for _, pick := range []func(j jobView) bool{
		func(j jobView) bool { return j.Job.State == model.JobFailed },
		func(j jobView) bool {
			return j.Active && j.Job.State != model.JobQueued && j.Job.State != model.JobScheduled
		},
	} {
		for i := range jobs {
			if pick(jobs[i]) {
				return &jobs[i]
			}
		}
	}
	return &jobs[0]
}

// commandLines are the non-empty lines of a policy job's commands.
func commandLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// fixCardOf is a "Make compliant" device: its commands with the job's state, and why it failed. A job that
// succeeded shows what its read-back found per value (#947): verified, or the device's own value as drift.
func fixCardOf(j jobView, base string) fixCard {
	c := fixCard{Name: j.Device, Href: base + "/devices/" + strconv.FormatInt(int64(j.Job.DeviceID), 10)}
	lbl, tone := changeBadge(j.Job.State)
	c.Tone = tone
	if j.Job.State == model.JobSucceeded {
		c.Tone = ui.ToneOK
		done := policyDoneOf(j.PolicyDone)
		for _, cmd := range commandLines(j.Job.Commands) {
			ch := succeededChange(cmd, done.ReadBack, j.PolicySkipped)
			ch.Text = cmdpolicy.Redacted(cmd)
			c.Changes = append(c.Changes, ch)
		}
		if n := differing(done.ReadBack); n > 0 {
			c.Tone, c.Note = ui.ToneWarn, driftNote(n)
		}
		return c
	}
	for _, cmd := range commandLines(j.Job.Commands) {
		c.Changes = append(c.Changes, fixChange{Text: cmdpolicy.Redacted(cmd), Label: lbl, Tone: tone})
	}
	if j.Job.State == model.JobFailed {
		c.Reason = humanReason(j.Job.LastError)
	}
	return c
}

func (h *handler) batchCancel(w http.ResponseWriter, r *http.Request) {
	id, ok := h.batchID(w, r)
	if !ok || !h.needAdminForBatch(w, r, id) {
		return
	}
	// Once accepted, the cancel reaches every job whether or not the browser still waits (#1516).
	ctx := context.WithoutCancel(r.Context())
	switch err := h.d.OTA.CancelBatch(ctx, actor(r), id); {
	case err == nil, errors.Is(err, ota.ErrNotActive):
	case errors.Is(err, store.ErrNotFound):
		h.fail(w, r, err)
		return
	default:
		// Some jobs could not be cancelled; the others were. The batch page
		// shows the resulting states.
		h.log.WarnContext(ctx, "cancel batch", "batch", id, "err", err)
	}
	redirect(w, r, "/transactions/"+strconv.FormatInt(int64(id), 10))
}

func (h *handler) jobCancel(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		h.notFound(w, r)
		return
	}
	// Read the job first and fail closed, like needAdminForBatch: the engine cancels a running job
	// without reading the database, so the admin-only check cannot be skipped when the read fails
	// (GHSA-fmj9-3vh6-rq53).
	job, err := h.d.Jobs.GetJob(r.Context(), model.JobID(n))
	switch {
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		h.fail(w, r, err)
		return
	case !h.needAdminFor(w, r, job):
		return
	}
	// Once accepted, the cancel and its audit row finish whether or not the browser still waits (#1516).
	switch err := h.d.OTA.Cancel(context.WithoutCancel(r.Context()), actor(r), model.JobID(n)); {
	case errors.Is(err, ota.ErrNotActive):
		http.Error(w, "job is not active", http.StatusConflict)
	case errors.Is(err, store.ErrNotFound):
		h.notFound(w, r)
	case err != nil:
		h.fail(w, r, err)
	default:
		if j, err := h.d.Jobs.GetJob(r.Context(), model.JobID(n)); err == nil {
			redirect(w, r, "/transactions/"+strconv.FormatInt(int64(j.BatchID), 10))
			return
		}
		redirect(w, r, "/transactions")
	}
}

// txView is one row of the transactions list: a batch of per-device update
// jobs. It is not atomic: every device job succeeds or fails on its own, and
// nothing is rolled back, so the outcome says how many worked.
type txView struct {
	ID       model.BatchID
	By       string
	Started  time.Time
	Release  string
	Total    int
	Done     int
	Running  int
	Queued   int
	Failed   int
	Canceled int
	Outcome  string
	Tone     ui.Tone
	// A planned update (#604): Planned jobs wait for their start, NotStarted and Early are the cancelled jobs
	// that never ran, StartAt is the planned start (zero: started at once).
	Planned, NotStarted, Early int
	StartAt                    time.Time
	RetryOf                    model.BatchID
	Update                     bool      // a firmware update (not a command, backup or policy run)
	Title                      string    // what the job does ("Update to Tasmota 14.3.0")
	first                      model.Job // the first job seen, for the title
}

// txOutcome words the result of a transaction.
func txOutcome(total, done, running, queued, failed, canceled int) (text string, tone ui.Tone) {
	switch {
	case running+queued > 0:
		return label("running"), ui.ToneAccent
	case done == total:
		return label(model.JobSucceeded), ui.ToneOK
	case done > 0:
		return fmt.Sprintf("%s on %d of %d", label(model.JobSucceeded), done, total), ui.ToneWarn
	case canceled == total:
		return label(model.JobCancelled), ui.ToneNeutral
	}
	return label(model.JobFailed), ui.ToneDanger
}

// groupTransactions folds jobs into one row per transaction, in the order the
// batches first appear. Shared by the transactions list and the dashboard, so
// both count and word a transaction the same way. A cancelled job counts as one that never ran by what neverRan
// says of the job; groupTransactionsBy takes the decision from the caller who knows more.
func groupTransactions(jobs []model.Job) []txView { return groupTransactionsBy(jobs, neverRan) }

// groupTransactionsBy is groupTransactions with the caller's say on which cancelled jobs never ran.
func groupTransactionsBy(jobs []model.Job, never func(model.Job) bool) []txView {
	var order []model.BatchID
	by := map[model.BatchID]*txView{}
	for _, j := range jobs {
		t, ok := by[j.BatchID]
		if !ok {
			t = &txView{ID: j.BatchID, By: j.CreatedBy, Started: j.CreatedAt, Release: txTarget(j), Update: j.IsUpdate(), first: j}
			by[j.BatchID] = t
			order = append(order, j.BatchID)
		}
		t.Total++
		if t.StartAt.IsZero() {
			t.StartAt = j.StartAt
		}
		if j.CreatedAt.Before(t.Started) {
			t.Started = j.CreatedAt
		}
		switch j.State { //nolint:exhaustive // every other state counts as running
		case model.JobSucceeded:
			t.Done++
		case model.JobFailed:
			t.Failed++
		case model.JobCancelled:
			t.Canceled++
			if j.NotStarted {
				t.NotStarted++
			} else if never(j) {
				t.Early++
			}
		case model.JobQueued:
			t.Queued++
		case model.JobScheduled:
			t.Planned++
		default:
			t.Running++
		}
	}
	out := make([]txView, 0, len(order))
	for _, id := range order {
		t := by[id]
		t.Outcome, t.Tone = txOutcome(t.Total-t.Planned, t.Done, t.Running, t.Queued, t.Failed, t.Canceled)
		switch {
		case t.Running+t.Queued > 0:
		case t.Planned > 0:
			t.Outcome, t.Tone = "Scheduled", ui.ToneAccent
		case t.NotStarted > 0 && t.NotStarted+t.Early == t.Total:
			t.Outcome, t.Tone = "Not started", ui.ToneWarn
		}
		t.Title = txTitle(t.first, t.Total)
		out = append(out, *t)
	}
	return out
}

// txTarget is what a transaction puts on its devices: the release (the build
// variant differs per device and is not part of the answer), or "Make compliant".
func txTarget(j model.Job) string {
	if j.IsCommand() {
		return "Send " + cmdpolicy.Redacted(strings.TrimSpace(j.Commands)) // never the raw text: it may hold a secret
	}
	if j.IsPolicy() || j.IsBackup() || j.IsTemplate() {
		return j.Target()
	}
	return j.TargetRelease
}

// Summary is the one-line state of a transaction: "2 of 3 succeeded, 1 failed".
func (t txView) Summary() string {
	s := fmt.Sprintf("%d of %d succeeded", t.Done, t.Total)
	for _, x := range []struct {
		n    int
		word string
	}{{t.Failed, "failed"}, {t.Canceled, "cancelled"}, {t.Running, "running"}, {t.Queued, "waiting"}, {t.Planned, "planned"}} {
		if x.n > 0 {
			s += fmt.Sprintf(", %d %s", x.n, x.word)
		}
	}
	return s
}

func (h *handler) transactionsPage(w http.ResponseWriter, r *http.Request) {
	filter := store.JobFilter{Limit: 500}
	p := txListView{Base: httpBase(r), CanStart: h.d.updatesOn()}
	p.Self = p.Base + "/transactions"
	if raw := r.URL.Query().Get("device"); raw != "" { // the device page's "All activity"
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			h.notFoundDevice(w, r)
			return
		}
		d, err := h.d.Inventory.Get(r.Context(), model.DeviceID(id))
		if err != nil {
			h.notFoundDevice(w, r)
			return
		}
		filter.DeviceID, p.Device, p.Self = d.ID, d.Name, p.Self+"?device="+raw
	}
	jobs, _, err := h.jobViews(r, filter)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	raw := make([]model.Job, len(jobs))
	for i, j := range jobs {
		raw[i] = j.Job
	}
	now := h.d.Clock.Now()
	// A plan cancelled after its start time never ran either; only the events of the jobs say so (#792).
	never := map[model.JobID]bool{}
	for _, j := range jobs {
		never[j.Job.ID] = j.NeverRan
	}
	items := groupTransactionsBy(raw, func(j model.Job) bool { return never[j.ID] })
	// A planned update that began is dated by the start it really had, not by the time it was planned for: after
	// a restart or a busy device it began later (#825).
	began := map[model.BatchID]time.Time{}
	for _, j := range jobs {
		if b := began[j.Job.BatchID]; !j.StartedAt.IsZero() && (b.IsZero() || j.StartedAt.Before(b)) {
			began[j.Job.BatchID] = j.StartedAt
		}
	}
	sort.SliceStable(items, func(a, b int) bool { return items[a].ID > items[b].ID }) // newest first
	// The plans that still wait for their start have their own section above the history (#604).
	sched, shown, err := h.scheduledRows(r, filter.DeviceID, p.Base, now, items)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	p.Scheduled = sched
	var histAt []time.Time // the instant of each history row, for the merge of the scheduled backup runs (#1242)
	for _, t := range items {
		if shown[t.ID] {
			continue
		}
		href := p.Base + "/transactions/" + bid(t.ID)
		res, tone := txResult(t.Done, t.Running, t.Queued, t.Failed, t.Canceled)
		res, tone = schedResult(res, tone, schedCounts{Total: t.Total, Planned: t.Planned, Running: t.Running, Queued: t.Queued, NotStarted: t.NotStarted, Early: t.Early})
		at := txBeganAt(t, began[t.ID])
		if t.Running+t.Queued > 0 {
			// A running transaction is its card, not a history row as well: the history holds what has ended (#1147).
			p.Running = append(p.Running, ui.TxnData{ID: t.ID.TxID(), Title: t.Title, State: res, StateTone: tone, Summary: t.RunSummary(),
				Href: href, OK: t.Done, Failed: t.Failed, Active: t.Running, Total: t.Total, Started: at, StartedText: ui.StampRelativeText(now, at)})
			continue
		}
		row := txHistRow{ID: t.ID.TxID(), Title: t.Title, Devices: plural(t.Total, "device"), Result: res, Tone: tone,
			By: h.pr.Text(t.By), When: ui.StampRelativeText(now, at), At: at.Format(time.RFC3339), Href: href}
		if !t.StartAt.IsZero() {
			row.Due = at
			if t.NotStarted+t.Early > 0 {
				row.WhenLabel = "was due "
			} else {
				row.Suffix = " · scheduled"
			}
		}
		p.History, histAt = append(p.History, row), append(histAt, at)
	}
	if p.History, err = h.mergeRuns(r.Context(), p.History, histAt, filter.DeviceID, p.Base, now); err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, txListTitle(p), "transactions", nil) // the tab is the heading; the phone header names the group by itself (AreaLabel)
	v.Live = true
	p.CSRF = v.CSRF
	h.show(w, r, http.StatusOK, "transactions", v, transactionsPage(p))
}

// txBeganAt is the instant a transaction is dated by: the moment it was created, or, for a planned update, its
// planned start, not the day somebody planned it; once it began, the moment it began (began, zero when unknown: the
// dashboard has no job events). A batch with a plan that never began ("was due") keeps the planned time, which is
// what that label says; the real start would read "was due" at the wrong hour (#825). The one rule of the
// Transactions history and of the dashboard.
func txBeganAt(t txView, began time.Time) time.Time {
	if t.StartAt.IsZero() {
		return t.Started
	}
	if !began.IsZero() && t.NotStarted+t.Early == 0 {
		return began
	}
	return t.StartAt
}

// RunSummary is the line under a running transaction's bar: "5 of 12 done · 1 failed · 3 in progress".
func (t txView) RunSummary() string {
	s := fmt.Sprintf("%d of %d done", t.Done, t.Total)
	if t.Failed > 0 {
		s += fmt.Sprintf(" · %d failed", t.Failed)
	}
	if t.Running > 0 {
		s += fmt.Sprintf(" · %d in progress", t.Running)
	}
	if t.Planned > 0 {
		s += fmt.Sprintf(" · %d planned", t.Planned)
	}
	return s
}

type retryPage struct {
	Batch   model.BatchID
	Devices []jobView
	All     bool // no device was picked: every failed or cancelled one
	Policy  bool // a "Make compliant" transaction
	Command bool // a "Send command" transaction
	Backup  bool // a "Back up" transaction
	// Consequence and Token: a command transaction with destructive or lock-out
	// commands asks for a new confirmation on this page.
	Consequence string
	Token       string
	Error       string
}

// retryConsequences joins the consequences of the stored commands of a batch.
func retryConsequences(jobs []jobView) string {
	seen := map[string]bool{}
	var out []string
	for _, j := range jobs {
		if v, err := cmdpolicy.Classify(strings.TrimSpace(j.Job.Commands)); err == nil && v.Confirm != "" && !seen[v.Confirm] {
			seen[v.Confirm] = true
			out = append(out, v.Confirm)
		}
	}
	return strings.Join(out, " ")
}

// batchRetryForm is the confirmation step of a retry: it lists what would be
// retried and says that everything is planned afresh from the devices' current
// state. Nothing is created by this GET.
func (h *handler) batchRetryForm(w http.ResponseWriter, r *http.Request) {
	p, ok := h.batchData(w, r)
	if !ok {
		return
	}
	if len(p.Jobs) > 0 && !h.needAdminFor(w, r, p.Jobs[0].Job) {
		return
	}
	if len(p.Jobs) > 0 && p.Jobs[0].Job.IsTemplate() {
		h.refuseTemplateRetry(w, r)
		return
	}
	pick := map[model.DeviceID]bool{}
	for _, id := range h.formIDs(r) {
		pick[id] = true
	}
	page := retryPage{Batch: p.Batch, All: len(pick) == 0, Policy: len(p.Jobs) > 0 && p.Jobs[0].Job.IsPolicy(), Command: len(p.Jobs) > 0 && p.Jobs[0].Job.IsCommand(), Backup: len(p.Jobs) > 0 && p.Jobs[0].Job.IsBackup()}
	if page.Command || page.Backup {
		// A command or backup transaction is retried by an admin only, as that admin, and
		// asks again when it holds a destructive command.
		if pr, _ := auth.FromContext(r.Context()); pr.Role < model.RoleAdmin {
			h.message(w, r, http.StatusForbidden, h.view(r, "Retry refused", "transactions", "Only an admin can retry a command or backup job."))
			return
		}
		if page.Consequence = retryConsequences(p.Jobs); page.Consequence != "" {
			page.Token = h.cmds.put(h.d.Clock.Now(), h.bindingOf(r), retryConfirmKey(p.Batch), nil)
		}
	}
	for _, j := range p.Jobs {
		if j.CanRetry && (len(pick) == 0 || pick[j.Job.DeviceID]) {
			page.Devices = append(page.Devices, j)
		}
	}
	if p.Active {
		page.Error = "This job is still running. Retry it when every device has finished."
	} else if len(page.Devices) == 0 {
		page.Error = "No failed or cancelled device to retry."
	} else if why := h.retryAPIOff(r.Context(), page.Devices, nil); why != "" {
		page.Error = "Nothing would be sent. " + why
	}
	v := h.view(r, "Retry job "+p.Batch.TxID(), "transactions", nil)
	v.Crumbs = []ui.Crumb{{Label: p.Batch.TxID(), Path: "/transactions/" + bid(p.Batch)}, {Label: "Retry"}}
	h.show(w, r, http.StatusOK, "transaction_retry", v, retryPageView(h.retryViewOf(v, page)))
}

// retryAPIOff names the devices of a backup, command or Make compliant transaction that a retry would send to, whose
// HTTP API is off and which nothing else reaches, with the reason; "" when none (#645). The retry is refused up front
// as a whole, like an update. pick is the posted device ids, empty for every failed device.
func (h *handler) retryAPIOff(ctx context.Context, jobs []jobView, pick []model.DeviceID) string {
	var b strings.Builder
	for _, j := range jobs {
		if !j.CanRetry || (len(pick) > 0 && !slices.Contains(pick, j.Job.DeviceID)) {
			continue
		}
		var why string
		switch {
		case j.Job.IsBackup():
			why = h.apiOffBlock(ctx, j.Job.DeviceID, transport.ActBackup)
		case j.Job.IsCommand():
			why = h.apiOffBlockCommand(ctx, j.Job.DeviceID, j.Job.Commands)
		case j.Job.IsPolicy():
			why = h.apiOffBlock(ctx, j.Job.DeviceID, transport.ActWrites)
		}
		if why != "" {
			fmt.Fprintf(&b, "%s: %s ", j.Device, why)
		}
	}
	return strings.TrimSpace(b.String())
}

// adminOnlyKind says which transactions only an admin may cancel or retry: GPIO template transactions
// (#327: operators are read-only there) and, deny by default, any kind this build does not know. The
// kinds that have always been open to operators stay open.
func adminOnlyKind(k model.JobKind) bool {
	switch k {
	case "", "update", model.KindPolicy, model.KindCommand, model.KindBackup:
		return false
	case model.KindTemplate:
		return true
	}
	return true // a kind this build does not know
}

// needAdminFor refuses (403) an operator who cancels or retries a transaction of an admin-only kind.
// It runs before anything else of the handler, so no kind-specific branch can skip it.
func (h *handler) needAdminFor(w http.ResponseWriter, r *http.Request, j model.Job) bool {
	if pr, _ := auth.FromContext(r.Context()); adminOnlyKind(j.Kind) && pr.Role < model.RoleAdmin {
		h.message(w, r, http.StatusForbidden, h.view(r, "Not allowed", "transactions", "Only an admin can cancel or retry this job."))
		return false
	}
	return true
}

// needAdminForBatch is needAdminFor for the transaction a request names.
func (h *handler) needAdminForBatch(w http.ResponseWriter, r *http.Request, id model.BatchID) bool {
	jobs, err := h.d.Jobs.ListJobs(r.Context(), store.JobFilter{BatchID: id, Limit: 1})
	if err != nil {
		h.fail(w, r, err)
		return false
	}
	if len(jobs) == 0 {
		return true // unknown transaction: the handler answers 404
	}
	return h.needAdminFor(w, r, jobs[0])
}

// refuseTemplateRetry: a template transaction is never re-run. The devices may have changed since the
// preview, so the person checks them again on the GPIO templates tab and applies from a fresh preview. Simple mode
// hides "Check again…" (a way into the GPIO templates), so there the text names the step Simple does offer, the
// switch to Full mode on the Settings page, and nothing the page does not show (#1378). Only the words differ: the status and the refusal are the same in both modes.
func (h *handler) refuseTemplateRetry(w http.ResponseWriter, r *http.Request) {
	text := "A GPIO template is not re-run: the devices may have changed since the preview."
	if h.simpleMode(r) {
		text += " To apply it again, use \"Switch to Full mode\" in Settings (General, Mode), then compare the devices from the job."
	} else {
		text += " Use \"Check again…\" on the job to compare the devices and apply from a fresh preview."
	}
	h.message(w, r, http.StatusConflict, h.view(r, "Retry not offered", "transactions", text))
}

// retryViewOf is the retry page's data: the sentences per kind and one row per device.
func (h *handler) retryViewOf(v view, page retryPage) retryView {
	rv := retryView{
		Base: v.Base, CSRF: v.CSRF, Batch: bid(page.Batch), Error: page.Error, Consequence: page.Consequence, Token: page.Token,
		Title: "Retry device", Count: plural(len(page.Devices), "device"),
	}
	if page.All {
		rv.Title = "Retry failed devices"
	}
	rv.Lead = "A new job retries " + rv.Count + "."
	switch {
	case page.Command:
		rv.Info = fmt.Sprintf("It sends the same command as job %s again, as you, if the command policy still allows it for your role.", page.Batch.TxID())
	case page.Backup:
		rv.Info = fmt.Sprintf("It takes a new backup of each device, as you. A backup changes nothing on the device; a device that is offline now is left out of the retry (job %s).", page.Batch.TxID())
	case page.Policy:
		rv.Info = fmt.Sprintf("It sends the same commands as job %s again, saves them once per device and reads the values back.", page.Batch.TxID())
	default:
		rv.Info = fmt.Sprintf("It keeps the release and options of job %s. Each device is planned afresh; one already at the target is left out.", page.Batch.TxID())
	}
	for _, d := range page.Devices {
		rv.Rows = append(rv.Rows, retryRow{
			ID: devID(d.Job.DeviceID), Name: d.Device, Target: d.Job.Target(),
			Tone: stateTone(d.Job.State), State: label(d.Job.State), Hint: h.hint(d.Job.State),
			Reason: humanReason(d.Job.LastError), ReasonTip: tip(d.Job.LastError),
		})
	}
	return rv
}

// retryConfirmKey is what the confirmation token of a destructive retry is bound to in the token
// store: the transaction the retry page showed.
func retryConfirmKey(b model.BatchID) string {
	return "retry:" + strconv.FormatInt(int64(b), 10)
}

// batchRetry creates the retry transaction (the engine plans it afresh).
func (h *handler) batchRetry(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	id, ok := h.batchID(w, r)
	if !ok {
		return
	}
	if !h.needAdminForBatch(w, r, id) {
		return
	}
	// The checks below read the transaction. If that fails, so does the request: the engine checks the
	// role again, but never the confirmation (GHSA-cpfg-6c57-xg33).
	jobs, _, jerr := h.jobViews(r, store.JobFilter{BatchID: id})
	if jerr != nil {
		h.fail(w, r, jerr)
		return
	}
	if len(jobs) > 0 && jobs[0].Job.IsTemplate() {
		h.refuseTemplateRetry(w, r)
		return
	} else if len(jobs) > 0 && (jobs[0].Job.IsCommand() || jobs[0].Job.IsBackup()) {
		if pr, _ := auth.FromContext(r.Context()); pr.Role < model.RoleAdmin {
			h.message(w, r, http.StatusForbidden, h.view(r, "Retry refused", "transactions", "Only an admin can retry a command or backup job."))
			return
		}
		if retryConsequences(jobs) != "" {
			// The token store is shared with the console, bulk commands, settings and discovery: the
			// token must be the one the retry page of this very transaction issued.
			if pc, ok := h.cmds.take(h.d.Clock.Now(), r.PostFormValue("token"), h.bindingOf(r)); !ok || pc.cmd != retryConfirmKey(id) {
				h.message(w, r, http.StatusConflict, h.view(r, "Retry not started", "transactions", "This retry sends a destructive command again. Open the retry page and confirm it first."))
				return
			}
		}
	}
	for _, j := range jobs {
		if picked := h.formIDs(r); j.NeverRan && (len(picked) == 0 || slices.Contains(picked, j.Job.DeviceID)) {
			// A retry starts at once, which is not what was planned: the person plans it again.
			h.message(w, r, http.StatusConflict, h.view(r, "Retry not started", "transactions",
				"Nothing was started. "+j.Device+" never started, and a retry would start it at once. Use \"Plan again…\" on the job to choose a new time."))
			return
		}
	}
	if why := h.retryAPIOff(r.Context(), jobs, h.formIDs(r)); why != "" {
		h.message(w, r, http.StatusConflict, h.view(r, "Retry refused", "transactions", "Nothing was started. "+why))
		return
	}
	pr, _ := auth.FromContext(r.Context())
	res, err := h.d.OTA.SubmitRetry(ota.WithActorKind(r.Context(), pr.Method), actor(r), id, h.formIDs(r))
	var refused *ota.RefusedError
	switch {
	case err == nil:
		redirect(w, r, "/transactions/"+strconv.FormatInt(int64(res.Batch), 10))
	case errors.Is(err, store.ErrNotFound):
		h.notFoundBatch(w, r)
	case errors.Is(err, ota.ErrNotAllowed):
		h.message(w, r, http.StatusForbidden, h.view(r, "Retry refused", "transactions", "Only an active admin can retry a command job."))
	case errors.Is(err, ota.ErrBatchRunning):
		h.message(w, r, http.StatusConflict, h.view(r, "Retry not started", "transactions", "The job still has running devices."))
	case errors.Is(err, ota.ErrNotRetryable):
		h.refuseTemplateRetry(w, r)
	case errors.Is(err, ota.ErrNothingToRetry):
		text := "Nothing is left to retry."
		for _, s := range res.Skipped {
			d, _ := h.d.Inventory.Get(r.Context(), s.DeviceID) // a vanished device shows as an empty name
			text += " " + d.Name + ": " + humanReason(s.Reason) + "."
		}
		h.message(w, r, http.StatusOK, h.view(r, "Nothing to retry", "transactions", text))
	case errors.As(err, &refused):
		var b strings.Builder
		for _, x := range refused.Refused {
			d, _ := h.d.Inventory.Get(r.Context(), x.DeviceID) // a vanished device shows as an empty name
			fmt.Fprintf(&b, "%s: %s. ", d.Name, humanReason(x.Reason))
		}
		h.message(w, r, http.StatusConflict, h.view(r, "Retry refused", "transactions", "Nothing was started. "+b.String()))
	default:
		if status, msg := deviceErrorText(err); msg != "" {
			h.message(w, r, status, h.view(r, "Retry not started", "transactions", msg))
			return
		}
		h.fail(w, r, err)
	}
}
