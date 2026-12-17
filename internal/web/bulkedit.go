package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// Bulk "Edit" (#1621): add and remove tags and set the environment on the devices selected in the list. It
// changes what TasmoFleet stores about them and nothing else: no request goes to any device, over HTTP or
// MQTT, so it does not use bulkScope (whose offline skip is a rule of the device actions) and an offline device
// is edited like any other. Three steps share one route: the form, the preview (each device before -> after,
// nothing written) and the save. The values live only in the dialog's own fields between the steps; the save
// reads every device again and applies the change to the record it finds, so the preview is never trusted.

// bulkEditStore is what the edit needs of the inventory beyond inventory.Service: the compare-and-set update and
// the dry run of the store's rule (inventory.Manager has both; the type assertion is the one deviceedit.go uses).
type bulkEditStore interface {
	UpdateIf(ctx context.Context, actor string, expected, next model.Device) error
	Check(d model.Device) (model.Device, error)
}

// bulkEditInput is what the person typed, as posted. It is carried between the steps as it is, so Back and a
// refused step show it again.
type bulkEditInput struct{ Add, Remove, Env string }

// bulkEdit is the parsed edit: tags to add, tags to remove (exactly as stored) and the environment to set
// ("" leaves it). The location of #1622 (Move to location) is one more field here and in the form.
type bulkEdit struct {
	Add, Remove []string
	Env         model.Environment
}

// bulkEditProblem is input no device can take: the input it is about (a name of the form) and what to tell.
type bulkEditProblem struct{ Field, Msg string }

// tagList splits a comma separated list: trimmed, empty and repeated entries dropped.
func tagList(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func tagsProblem() string {
	return fmt.Sprintf("Each tag is up to %d characters, without control characters, and a device has at most %d tags.", inventory.MaxTagLen, inventory.MaxTags)
}

// parse reads the input by the same rules at every step (the preview's hidden fields are never trusted). Add
// follows the store's tag rule; Remove is only trimmed, because it names tags that are stored already and a
// long list there says nothing about the limit.
func (in bulkEditInput) parse() (bulkEdit, *bulkEditProblem) {
	e := bulkEdit{Add: tagList(in.Add), Remove: tagList(in.Remove), Env: model.Environment(in.Env)}
	if _, err := inventory.NormaliseTags(e.Add); err != nil {
		return e, &bulkEditProblem{"add_tags", tagsProblem()}
	}
	if e.Env != "" && !e.Env.Valid() {
		return e, &bulkEditProblem{"environment", "Choose Production, Development or Lab."}
	}
	for _, t := range e.Add {
		if slices.Contains(e.Remove, t) {
			return e, &bulkEditProblem{"remove_tags", t + " is in both Add tags and Remove tags."}
		}
	}
	if len(e.Add) == 0 && len(e.Remove) == 0 && e.Env == "" {
		return e, &bulkEditProblem{"add_tags", "Add or remove a tag, or choose an environment."}
	}
	return e, nil
}

// apply is the edit on a record: its tags without the removed ones, then the added ones (a tag it has stays once,
// where it was), and the environment if one is set. n is how many tags that makes, for the refusal's sentence.
func (e bulkEdit) apply(d model.Device) (next model.Device, n int) {
	var tags []string
	for _, t := range append(slices.Clone(d.Tags), e.Add...) {
		if !slices.Contains(e.Remove, t) && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	d.Tags = tags
	if e.Env != "" {
		d.Environment = e.Env
	}
	return d, len(tags)
}

// bulkOutcome is what the edit does with one device, in the preview and in the result.
type bulkOutcome int

const (
	outcomeChange  bulkOutcome = iota // preview: it would change; result: saved
	outcomeSame                       // nothing to change
	outcomeRefused                    // the store's rule refuses the result for this device
	outcomeChanged                    // result: it kept changing while it was saved
	outcomeDeleted                    // it is gone
	outcomeFailed                     // result: the store failed (logged)
)

// bulkEditRow is one device of the preview or the result.
type bulkEditRow struct {
	Dev        model.Device // what was read (a deleted device: only the ID)
	Offline    bool
	Outcome    bulkOutcome
	Why        string
	Tags, Env  [2]string // before, after
	TagsChange bool
	EnvChange  bool
}

// group orders the result: what needs a look first (refused, changed meanwhile, deleted, failed), then no change,
// then saved.
func (r bulkEditRow) group() int {
	if r.Outcome == outcomeSame {
		return 1
	}
	if r.Outcome == outcomeChange {
		return 2
	}
	return 0
}

func tagsText(tags []string) string {
	if len(tags) == 0 {
		return "-"
	}
	return strings.Join(tags, ", ")
}

// judge is the one rule of preview and save: the edit applied to a record, then the store's own check of the
// result. It returns the device to write and the row's outcome. A device whose tags and environment come out as
// they are is "same" and is never written.
func (h *handler) judge(st bulkEditStore, e bulkEdit, read model.Device) (model.Device, bulkEditRow) {
	row := bulkEditRow{Dev: read, Offline: !reachableNow(h.d.Health.Get(read.ID).State)}
	row.Tags[0], row.Env[0] = tagsText(read.Tags), environmentLabel(read.Environment)
	next, n := e.apply(read)
	checked, err := st.Check(next)
	if err != nil {
		row.Outcome = outcomeRefused
		field, msg := formProblem(err)
		row.Why = msg
		if field == "tags" && n > inventory.MaxTags {
			row.Why = fmt.Sprintf("It would have %d tags; a device can have at most %d.", n, inventory.MaxTags)
		}
		return read, row
	}
	row.Tags[1], row.Env[1] = tagsText(checked.Tags), environmentLabel(checked.Environment)
	row.TagsChange = !slices.Equal(read.Tags, checked.Tags)
	row.EnvChange = read.Environment != checked.Environment
	if !row.TagsChange && !row.EnvChange {
		row.Outcome = outcomeSame
		return read, row
	}
	return checked, row
}

// bulkEditView is what the three steps draw (bulkedit.templ).
type bulkEditView struct {
	Base, CSRF string
	Dialog     bool // the answer to the bar's dialog: a dialog; otherwise a page with the same form
	Step       string
	IDs        []model.DeviceID
	N, Offline int // the devices that exist and how many of them are not reachable now
	Input      bulkEditInput
	Problem    *bulkEditProblem
	Rows       []bulkEditRow
}

const bulkEditPath = "/devices/bulk/edit"

func (v bulkEditView) Action() string { return v.Base + bulkEditPath }

func deviceCount(n int) string {
	if n == 1 {
		return "1 device"
	}
	return strconv.Itoa(n) + " devices"
}

// Count says how many of the rows came out as outcome o.
func (v bulkEditView) Count(o bulkOutcome) int {
	n := 0
	for _, r := range v.Rows {
		if r.Outcome == o {
			n++
		}
	}
	return n
}

func (v bulkEditView) Title() string {
	switch v.Step {
	case "preview":
		return "Edit " + deviceCount(v.N) + ": preview"
	case "result":
		return "Saved " + deviceCount(v.Count(outcomeChange))
	}
	return "Edit " + deviceCount(v.N)
}

// Intro is the sentence of the form.
func (v bulkEditView) Intro() string {
	s := "Changes what TasmoFleet stores about them. Nothing is sent to the devices"
	switch v.Offline {
	case 0:
	case 1:
		s += ", so the 1 offline one is included"
	default:
		s += ", so the " + strconv.Itoa(v.Offline) + " offline ones are included"
	}
	return s + ". You see every change before it is saved."
}

// others names the devices that are neither saved nor changed, in a sentence: "1 had nothing to change and 1 was
// refused". past picks the tense (the preview says "has" and "is", the result "had" and "was").
func (v bulkEditView) others(past bool) string {
	be, have := "is", "has"
	bes := "are"
	if past {
		be, have, bes = "was", "had", "were"
	}
	verb := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	var parts []string
	if n := v.Count(outcomeSame); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s nothing to change", n, verb(n, have, "have")))
	}
	if n := v.Count(outcomeRefused); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s refused", n, verb(n, be, bes)))
	}
	if n := v.Count(outcomeChanged); n > 0 {
		parts = append(parts, fmt.Sprintf("%d changed meanwhile", n))
	}
	if n := v.Count(outcomeDeleted); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s deleted", n, verb(n, be, bes)))
	}
	if n := v.Count(outcomeFailed); n > 0 {
		parts = append(parts, fmt.Sprintf("%d could not be saved", n))
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0] + "."
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1] + "."
}

// PreviewSummary is the bold part and the rest of the preview's sentence.
func (v bulkEditView) PreviewHead() string {
	n := v.Count(outcomeChange)
	if n == 1 {
		return fmt.Sprintf("1 of %d devices changes.", len(v.Rows))
	}
	return fmt.Sprintf("%d of %d devices change.", n, len(v.Rows))
}

func (v bulkEditView) PreviewTail() string {
	s := v.others(false)
	if s != "" {
		s += " "
	}
	return s + "Nothing is saved yet, and nothing is sent to the devices."
}

func (v bulkEditView) ResultText() string {
	s := v.others(true)
	if s != "" {
		s += " "
	}
	return s + "Each saved device has one entry in the audit log. Nothing was sent to the devices."
}

func (v bulkEditView) SaveLabel() string { return "Save " + deviceCount(v.Count(outcomeChange)) }

// bulkEditPost serves the three steps. The bar's request (dialog=1) only asks for the form, whatever else it
// carries; a save needs step=save. The answer to an htmx request is the dialog; without JavaScript it is a page.
func (h *handler) bulkEditPost(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	st, ok := h.d.Inventory.(bulkEditStore)
	if !ok {
		h.fail(w, r, errors.New("the inventory has no compare-and-set update and dry run"))
		return
	}
	v := h.view(r, "", "devices", nil)
	bv := bulkEditView{Base: v.Base, CSRF: v.CSRF, Dialog: r.Header.Get("HX-Request") != "", IDs: h.formIDs(r),
		Input: bulkEditInput{Add: r.PostFormValue("add_tags"), Remove: r.PostFormValue("remove_tags"), Env: r.PostFormValue("environment")}}
	step := r.PostFormValue("step")
	if dialogAsked(r) {
		step = ""
	}
	// An error inside the dialog is drawn into it with 200: the dialog's script draws only a successful answer.
	// The bar's own request and a post without JavaScript get 422 (the script then presses the button natively).
	status := http.StatusUnprocessableEntity
	if bv.Dialog && !dialogAsked(r) {
		status = http.StatusOK
	}

	devs, missing, err := h.bulkEditDevices(r.Context(), bv.IDs)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	bv.N = len(devs)
	for _, d := range devs {
		if !reachableNow(h.d.Health.Get(d.ID).State) {
			bv.Offline++
		}
	}
	if len(bv.IDs) == 0 {
		bv.Step, bv.Problem = "form", &bulkEditProblem{"", "Select the devices in the device list first."}
		h.showBulkEdit(w, r, status, bv)
		return
	}

	bv.Step = "form"
	if step != "preview" && step != "save" {
		status = http.StatusOK
		h.showBulkEdit(w, r, status, bv)
		return
	}
	e, problem := bv.Input.parse()
	if problem != nil {
		bv.Problem = problem
		h.showBulkEdit(w, r, status, bv)
		return
	}
	if step == "preview" {
		bv.Step = "preview"
		for _, d := range devs {
			_, row := h.judge(st, e, d)
			bv.Rows = append(bv.Rows, row)
		}
		for _, id := range missing {
			bv.Rows = append(bv.Rows, goneRow(id))
		}
		h.showBulkEdit(w, r, http.StatusOK, bv)
		return
	}
	bv.Step = "result"
	bv.Rows = h.bulkEditSave(r, st, e, bv.IDs)
	h.showBulkEdit(w, r, http.StatusOK, bv)
}

// bulkEditDevices reads the picked devices by name order (the order of every scope page, #1188); the IDs that no
// longer exist come back apart. A store error other than "not found" is the caller's to fail on.
func (h *handler) bulkEditDevices(ctx context.Context, ids []model.DeviceID) (devs []model.Device, missing []model.DeviceID, err error) {
	for _, id := range ids {
		d, gerr := h.d.Inventory.Get(ctx, id)
		switch {
		case errors.Is(gerr, store.ErrNotFound):
			missing = append(missing, id)
		case gerr != nil:
			return nil, nil, gerr
		default:
			devs = append(devs, d)
		}
	}
	slices.SortStableFunc(devs, scopeLess)
	return devs, missing, nil
}

// bulkEditSave writes the edit device by device and reports each. A device is read right before its write and
// the edit is applied to what was read, then written compare-and-set: a record that changed in between (a probe
// that learned the MAC, an MQTT flag, another admin) is read and judged again, editTries times at most like the
// edit form (#502), and only a device that keeps changing is reported as changed meanwhile. A write the store
// refuses or fails does not stop the others. It runs to the end if the person leaves: a half-saved fleet helps
// nobody, and every write is one audited step of its own.
func (h *handler) bulkEditSave(r *http.Request, st bulkEditStore, e bulkEdit, ids []model.DeviceID) []bulkEditRow {
	ctx := context.WithoutCancel(r.Context())
	var rows []bulkEditRow
	for _, id := range ids {
		rows = append(rows, h.saveOne(ctx, st, actor(r), e, id))
	}
	slices.SortStableFunc(rows, func(a, b bulkEditRow) int {
		if c := a.group() - b.group(); c != 0 {
			return c
		}
		return scopeLess(a.Dev, b.Dev)
	})
	return rows
}

func (h *handler) saveOne(ctx context.Context, st bulkEditStore, who string, e bulkEdit, id model.DeviceID) bulkEditRow {
	for try := 1; ; try++ {
		read, err := h.d.Inventory.Get(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return goneRow(id)
		}
		if err != nil {
			return h.saveFailed(ctx, id, err, model.Device{ID: id})
		}
		next, row := h.judge(st, e, read)
		if row.Outcome != outcomeChange {
			return row
		}
		err = st.UpdateIf(ctx, who, read, next)
		switch {
		case err == nil:
			return row
		case errors.Is(err, inventory.ErrConflict) && try < editTries:
			continue
		case errors.Is(err, inventory.ErrConflict):
			row.Outcome, row.Why = outcomeChanged, "Changed by someone else while saving. Preview again to include it."
		case errors.Is(err, store.ErrNotFound):
			row.Outcome, row.Why = outcomeDeleted, "This device was deleted."
		case errors.Is(err, inventory.ErrInvalid):
			row.Outcome = outcomeRefused
			_, row.Why = formProblem(err)
		default:
			return h.saveFailed(ctx, id, err, read)
		}
		return row
	}
}

// saveFailed logs a store error and reports the device without its text (the log has the details).
func (h *handler) saveFailed(ctx context.Context, id model.DeviceID, err error, d model.Device) bulkEditRow {
	h.log.ErrorContext(ctx, "bulk edit: the device could not be saved", "device", id, "err", err)
	return bulkEditRow{Dev: d, Outcome: outcomeFailed, Why: "The device could not be saved, the server log has the details."}
}

// showBulkEdit draws the dialog for an htmx request and the page for a plain post.
func (h *handler) showBulkEdit(w http.ResponseWriter, r *http.Request, status int, bv bulkEditView) {
	if bv.Dialog {
		h.component(w, r, status, bulkEditDialog(bv))
		return
	}
	v := h.view(r, "Edit devices", "devices", nil)
	v.Crumbs = bulkCrumbs
	h.show(w, r, status, "bulk_edit", v, bulkEditPage(bv))
}

// fieldError is the problem of the input of this name, "" when it is about another.
func (v bulkEditView) fieldError(name string) string {
	if v.Problem != nil && v.Problem.Field == name {
		return v.Problem.Msg
	}
	return ""
}

// EnvOptions are the environments the model knows, after "Leave as is" (the empty value).
func (v bulkEditView) EnvOptions() []ui.Option {
	opts := []ui.Option{{Value: "", Label: "Leave as is", Checked: v.Input.Env == ""}}
	for _, e := range model.Environments() {
		opts = append(opts, ui.Option{Value: string(e), Label: environmentLabel(e), Checked: v.Input.Env == string(e)})
	}
	return opts
}

// goneRow is a device that no longer exists. Its name went with it, so it is named by its number.
func goneRow(id model.DeviceID) bulkEditRow {
	return bulkEditRow{Dev: model.Device{ID: id, Name: "Device #" + strconv.FormatInt(int64(id), 10)}, Outcome: outcomeDeleted, Why: "This device was deleted."}
}
