package web

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// bulkEditFleet is the example fleet of the bulk edit tests on the real inventory and store, because the rules
// under test (the tag limit, the audit row per change, the compare-and-set) live there and a fake would only
// echo the test. attic is offline (its edit must still work), valve already has the most tags a device may
// have, and pond has everything the edit adds.
type bulkEditFleet struct {
	e                          *env
	inv                        *inventory.Manager
	aud                        *fakeAudit
	cmd                        *fakeCmd
	fb                         *fakeBatch
	fbk                        *fakeBackupBatch
	garage, attic, valve, pond model.DeviceID
}

func newBulkEditFleet(t *testing.T, wrap func(*inventory.Manager) inventory.Service) *bulkEditFleet {
	t.Helper()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "tasmofleet.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &bulkEditFleet{aud: &fakeAudit{}, cmd: &fakeCmd{}, fb: &fakeBatch{}, fbk: &fakeBackupBatch{}}
	f.inv, err = inventory.New(inventory.Options{Store: st, Audit: f.aud, Networks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(d model.Device) model.DeviceID {
		id, err := f.inv.Create(t.Context(), "seed", d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	var many []string
	for i := 1; i <= inventory.MaxTags; i++ {
		many = append(many, fmt.Sprintf("t%02d", i))
	}
	f.garage = mk(model.Device{Name: "Garage Door", Address: "10.0.0.1", Tags: []string{"test", "keep"}, Environment: model.EnvLab})
	f.attic = mk(model.Device{Name: "Attic Fan", Address: "10.0.0.2", Environment: model.EnvDevelopment})
	f.valve = mk(model.Device{Name: "Sprinkler Valve", Address: "10.0.0.3", Tags: many, Environment: model.EnvLab})
	f.pond = mk(model.Device{Name: "Pond Pump", Address: "10.0.0.4", Tags: []string{"outdoor", "garden"}, Environment: model.EnvProduction})
	var inv inventory.Service = f.inv
	if wrap != nil {
		inv = wrap(f.inv)
	}
	f.e = setupWith(t, func(d *Deps) {
		d.Inventory, d.Recorder, d.Audit = inv, f.aud, f.aud
		d.DeviceCmd, d.CommandBatch, d.BackupBatch = f.cmd, f.fb, f.fbk
	})
	f.e.health[f.garage] = model.Health{DeviceID: f.garage, State: model.HealthOnline, LastSeen: time.Now()}
	f.e.health[f.attic] = model.Health{DeviceID: f.attic, State: model.HealthOffline, LastSeen: time.Now()}
	f.e.health[f.valve] = model.Health{DeviceID: f.valve, State: model.HealthOnline, LastSeen: time.Now()}
	f.e.health[f.pond] = model.Health{DeviceID: f.pond, State: model.HealthOnline, LastSeen: time.Now()}
	f.aud.mu.Lock()
	f.aud.events = nil // only what the tests cause
	f.aud.mu.Unlock()
	return f
}

func (f *bulkEditFleet) all() []model.DeviceID {
	return []model.DeviceID{f.garage, f.attic, f.valve, f.pond}
}

// form is a post of the dialog: the picked devices and the three inputs.
func (f *bulkEditFleet) form(step string, ids []model.DeviceID, add, remove, environment string, extra ...string) url.Values {
	v := bulkForm("step", step, "add_tags", add, "remove_tags", remove, "environment", environment)
	for _, id := range ids {
		v.Add("id", strconv.FormatInt(int64(id), 10))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return v
}

func (f *bulkEditFleet) post(t *testing.T, role string, form url.Values, hdr ...string) (int, string) {
	t.Helper()
	r, body := f.e.do(t, "POST", "/devices/bulk/edit", role, form, hdr...)
	return r.StatusCode, body
}

// dialogPost is the post of the bar's dialog: htmx asks and the answer is a fragment.
func (f *bulkEditFleet) dialogPost(t *testing.T, form url.Values) (int, string) {
	return f.post(t, "admin", form, "HX-Request", "true")
}

func (f *bulkEditFleet) stored(t *testing.T, id model.DeviceID) model.Device {
	t.Helper()
	d, err := f.inv.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// updates are the device.update rows, by target.
func (f *bulkEditFleet) updates() map[string]int {
	f.aud.mu.Lock()
	defer f.aud.mu.Unlock()
	out := map[string]int{}
	for _, ev := range f.aud.events {
		if ev.Action == "device.update" {
			out[ev.Target]++
		}
	}
	return out
}

func (f *bulkEditFleet) sent(t *testing.T) {
	t.Helper()
	if len(f.cmd.powers)+len(f.cmd.runs) != 0 || len(f.fb.reqs) != 0 || len(f.fbk.ids) != 0 || len(f.e.pr.refreshs) != 0 {
		t.Fatal("the bulk edit sent something to a device or started a job")
	}
}

// editRow is the preview row (<tr>) of a device.
func editRow(t *testing.T, body, name string) string {
	t.Helper()
	for _, r := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(body, -1) {
		if strings.Contains(r, ">"+name) {
			return r
		}
	}
	t.Fatalf("no row for %s: %s", name, body)
	return ""
}

// editCell is the text of the cell of a column in a row.
func editCell(t *testing.T, row, label string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<td data-label="` + label + `"[^>]*>(.*?)</td>`).FindStringSubmatch(row)
	if m == nil {
		t.Fatalf("no %s cell in %s", label, row)
	}
	return plain(m[1])
}

// Why (#1621): the person must see, per device, what a bulk edit would store before it is stored. The preview
// lists every selected device (offline ones too: the edit changes only what TasmoFleet stores), with the tags
// and the environment as before -> after, the devices that would not change as "No change", and the one the
// 32-tag limit refuses with its reason. It writes and audits nothing, and sends nothing.
func TestBulkEditPreviewListsEveryDeviceBeforeAndAfterAndWritesNothing(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("preview", f.all(), "garden, outdoor", "test", "production"))
	if code != 200 || !strings.HasPrefix(strings.TrimSpace(body), "<dialog") || strings.Contains(body, "<main") {
		t.Fatalf("the answer is the dialog alone: %d %s", code, body)
	}
	for _, want := range []string{"Edit 4 devices: preview", "2 of 4 devices change.", "1 device has nothing to change. 1 device is refused.", "Save 2 devices"} {
		if !strings.Contains(plain(body), want) {
			t.Errorf("the preview lacks %q: %s", want, plain(body))
		}
	}
	garage := editRow(t, body, "Garage Door")
	if got := editCell(t, garage, "Tags"); got != "test, keep → becomes keep, garden, outdoor" {
		t.Errorf("garage tags: %q", got)
	}
	if got := editCell(t, garage, "Environment"); got != "Lab → becomes Production" {
		t.Errorf("garage environment: %q", got)
	}
	attic := editRow(t, body, "Attic Fan")
	if !strings.Contains(attic, "Offline") || editCell(t, attic, "Tags") != "- → becomes garden, outdoor" || editCell(t, attic, "Environment") != "Development → becomes Production" {
		t.Errorf("attic (offline, included): %s", plain(attic))
	}
	pond := editRow(t, body, "Pond Pump")
	if !strings.Contains(plain(pond), "No change") || strings.Contains(pond, "→") {
		t.Errorf("pond has everything already: %s", plain(pond))
	}
	valve := editRow(t, body, "Sprinkler Valve")
	if !strings.Contains(plain(valve), "Refused It would have 34 tags; a device can have at most 32.") || editCell(t, valve, "Tags") != "Not changed" {
		t.Errorf("valve is refused with its reason: %s", plain(valve))
	}
	// the devices come in the order of the list (by name), not the posted order
	if strings.Index(body, "Attic Fan") > strings.Index(body, "Garage Door") {
		t.Error("the preview lists the devices by name")
	}

	if len(f.updates()) != 0 {
		t.Fatalf("the preview audited %v", f.updates())
	}
	if got := f.stored(t, f.garage); !slices.Equal(got.Tags, []string{"test", "keep"}) || got.Environment != model.EnvLab {
		t.Fatalf("the preview wrote: %+v", got)
	}
	f.sent(t)
}

// Why: a fleet-wide edit must not be all or nothing. One device at its tag limit is refused for that device
// only; the others are saved, offline ones included, and the result names who was saved and who was refused.
func TestBulkEditSaveRefusesOnlyTheDeviceOverTheTagLimit(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("save", f.all(), "garden, outdoor", "test", "production"))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := f.stored(t, f.garage); !slices.Equal(got.Tags, []string{"keep", "garden", "outdoor"}) || got.Environment != model.EnvProduction {
		t.Errorf("garage: %+v", got)
	}
	if got := f.stored(t, f.attic); !slices.Equal(got.Tags, []string{"garden", "outdoor"}) || got.Environment != model.EnvProduction {
		t.Errorf("attic is offline and is saved all the same: %+v", got)
	}
	if got := f.stored(t, f.valve); len(got.Tags) != inventory.MaxTags || slices.Contains(got.Tags, "garden") || got.Environment != model.EnvLab {
		t.Errorf("valve would have 34 tags and stays as it was: %+v", got)
	}
	text := plain(body)
	for _, want := range []string{"Saved 2 devices", "Sprinkler Valve Refused It would have 34 tags; a device can have at most 32.", "Pond Pump No change", "Garage Door Saved", "Attic Fan Saved"} {
		if !strings.Contains(text, want) {
			t.Errorf("the result lacks %q: %s", want, text)
		}
	}
	// what needs a look comes first
	if strings.Index(text, "Sprinkler Valve") > strings.Index(text, "Pond Pump") || strings.Index(text, "Pond Pump") > strings.Index(text, "Attic Fan") {
		t.Errorf("order of the result: %s", text)
	}
	f.sent(t)
}

// Why: the audit log is the record of who changed what. Every device the edit changes has exactly one
// device.update row with the actor; a device it did not change has none, and a refused one has none either
// (not even a failed row: validating it before the write keeps the log free of attempts that never wrote).
func TestBulkEditAuditsOneRowPerChangedDevice(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	if code, body := f.dialogPost(t, f.form("save", f.all(), "garden, outdoor", "test", "production")); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	want := map[string]int{"device:" + strconv.FormatInt(int64(f.garage), 10): 1, "device:" + strconv.FormatInt(int64(f.attic), 10): 1}
	if got := f.updates(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("device.update rows %v, want %v (pond has nothing to change, valve is refused)", got, want)
	}
	f.aud.mu.Lock()
	defer f.aud.mu.Unlock()
	for _, ev := range f.aud.events {
		if ev.Result != "ok" || !strings.Contains(ev.Actor, "admin") {
			t.Errorf("audit row %+v: ok, and by the admin who saved", ev)
		}
	}
}

// Why (#1621): the edit changes what TasmoFleet stores, so it must work for a selection that no device
// answers: the offline skip of the device actions does not apply, and the button is not tagged as needing a
// live device (that would grey it out for an all-offline selection). Only admins see it, as with every bulk
// action.
func TestBulkEditButtonIsForAdminsAndNeedsSelectionNotADevice(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	bar := func(role string) string {
		_, body := f.e.do(t, "GET", "/devices", role, nil)
		return between(body, `data-bulkbar`, `class="bulk-clear"`)
	}
	admin := bar("admin")
	btn := regexp.MustCompile(`<button[^>]*>Edit…</button>`).FindString(admin)
	if btn == "" {
		t.Fatalf("no Edit… button in the bar: %s", admin)
	}
	if !strings.Contains(btn, "data-needs-selection") || strings.Contains(btn, "data-needs-device") {
		t.Errorf("Edit… needs a selection and no live device: %s", btn)
	}
	if !strings.Contains(btn, `hx-post="/tf/devices/bulk/edit"`) || !strings.Contains(btn, `formaction="/tf/devices/bulk/edit"`) || !strings.Contains(btn, `hx-target="#dlg-bulk"`) {
		t.Errorf("Edit… opens the dialog and works as a plain post without JavaScript: %s", btn)
	}
	if strings.Index(admin, "Power off") > strings.Index(admin, "Edit…") {
		t.Error("Edit… is the last action: the six others keep their places")
	}
	if strings.Contains(bar("operator"), "Edit…") {
		t.Error("an operator is not offered the edit")
	}
}

// Why: bulkScope's offline skip belongs to the device actions. The edit of an all-offline selection is saved.
func TestBulkEditSavesADeviceNoDeviceAnswersFor(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.attic}, "cellar", "", ""))
	if code != 200 || !strings.Contains(plain(body), "Saved 1 device") {
		t.Fatalf("%d %s", code, plain(body))
	}
	if got := f.stored(t, f.attic); !slices.Equal(got.Tags, []string{"cellar"}) || got.Environment != model.EnvDevelopment {
		t.Fatalf("attic: %+v", got)
	}
}

// Why: an operator must never edit the fleet in bulk (admin only, like every bulk action), and a refused post
// changes and sends nothing.
func TestBulkEditIsAdminOnlyAndRefusedPostsChangeNothing(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	for _, step := range []string{"", "preview", "save"} {
		for role, want := range map[string]int{"operator": 403, "": 401} {
			if code, _ := f.post(t, role, f.form(step, f.all(), "x", "", "lab")); code != want {
				t.Errorf("step %q as %q: %d, want %d", step, role, code, want)
			}
		}
	}
	if len(f.updates()) != 0 || !slices.Equal(f.stored(t, f.garage).Tags, []string{"test", "keep"}) {
		t.Fatal("a refused post changed a device")
	}
	f.sent(t)
}

// Why (#1145): the bar's post only asks. A post that carries the dialog flag with step=save (a stale or forged
// form) must draw the form and save nothing, as the other bulk dialogs do.
func TestBulkEditDialogFlagNeverSaves(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("save", f.all(), "x", "", "lab", "dialog", "1"))
	if code != 200 || !strings.Contains(body, "Edit 4 devices") || !strings.Contains(body, `name="add_tags"`) {
		t.Fatalf("the form is drawn: %d %s", code, body)
	}
	if len(f.updates()) != 0 || len(f.stored(t, f.garage).Tags) != 2 {
		t.Fatal("a dialog request saved")
	}
}

// Why: the form is the first step. It says in plain words that offline devices are included (the other bulk
// actions skip them, so the person would otherwise assume the same), offers the environments the model knows
// with "Leave as is" first and selected, and is a plain form that posts to the preview step.
func TestBulkEditFormSaysOfflineDevicesAreIncluded(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("", f.all(), "", "", "", "dialog", "1"))
	if code != 200 || !strings.HasPrefix(strings.TrimSpace(body), "<dialog") {
		t.Fatalf("%d %s", code, body)
	}
	text := plain(body)
	for _, want := range []string{"Edit 4 devices", "Nothing is sent to the devices, so the 1 that is not online is included.", "Add tags", "Remove tags", "Environment"} {
		if !strings.Contains(text, want) {
			t.Errorf("the form lacks %q: %s", want, text)
		}
	}
	for _, want := range []string{`<option value="" selected>Leave as is</option>`, `<option value="production">Production</option>`, `<option value="development">Development</option>`, `<option value="lab">Lab</option>`, `value="preview"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lacks %q: %s", want, body)
		}
	}
	if n := strings.Count(body, `name="id"`); n != 4 {
		t.Errorf("the picked devices travel with the form: %d", n)
	}
}

// Why: Remove is for a tag exactly as stored. "Test" is another tag than "test" and must not take it away; the
// typed list is trimmed (a space after a comma is not part of a tag).
func TestBulkEditRemoveMatchesTheStoredTagExactly(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	if code, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.garage}, "", "Test, keep", "")); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := f.stored(t, f.garage); !slices.Equal(got.Tags, []string{"test"}) {
		t.Fatalf("only the exact tag goes: %+v", got.Tags)
	}
}

// Why: a hit of the limit must come from the add, not from the size of the list typed into Remove: removing
// more tags than a device can hold is a normal clean-up.
func TestBulkEditRemoveListIsNotSubjectToTheTagLimit(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	var rm []string
	for i := 1; i <= 40; i++ {
		rm = append(rm, fmt.Sprintf("t%02d", i))
	}
	if code, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.valve}, "", strings.Join(rm, ","), "")); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := f.stored(t, f.valve); len(got.Tags) != 0 {
		t.Fatalf("valve tags: %v", got.Tags)
	}
}

// Why: input that cannot be applied to any device is a field error, said in the form and not as a per-device
// refusal: a tag over the length limit, an unknown environment, the same tag to add and to remove, and an
// edit that changes nothing. Without JavaScript the answer is the page with 422; in the dialog it is the form
// again with the person's input kept (the dialog's script draws only successful answers).
func TestBulkEditBadInputIsAFieldError(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	long := strings.Repeat("x", inventory.MaxTagLen+1)
	for _, tc := range []struct{ name, add, remove, env, want string }{
		{"a tag over the length limit", long, "", "", "Each tag"},
		{"a control character", "a\x07b", "", "", "Each tag"},
		{"more tags than a device can have", manyTags(inventory.MaxTags + 1), "", "", "at most 32"},
		{"an unknown environment", "x", "", "staging", "Choose Production, Development or Lab."},
		{"the same tag added and removed", "x, y", "y", "", "y is in both"},
		{"nothing to change", " , ", "", "", "Add or remove a tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, step := range []string{"preview", "save"} {
				code, body := f.post(t, "admin", f.form(step, f.all(), tc.add, tc.remove, tc.env))
				if code != 422 || !strings.Contains(plain(body), tc.want) || !strings.Contains(body, "<main") {
					t.Fatalf("%s page: %d %s", step, code, plain(body))
				}
				code, body = f.dialogPost(t, f.form(step, f.all(), tc.add, tc.remove, tc.env))
				if code != 200 || !strings.Contains(plain(body), tc.want) || !strings.Contains(body, `name="add_tags"`) {
					t.Fatalf("%s dialog: %d %s", step, code, plain(body))
				}
			}
		})
	}
	if len(f.updates()) != 0 {
		t.Fatalf("bad input saved: %v", f.updates())
	}
}

// Why: the preview and the save are two requests and the fleet moves between them. The save never trusts the
// preview: it reads each device again and applies the change to what is stored then, so a device deleted in
// between is reported, and the others are still saved.
func TestBulkEditSaveReportsADeviceDeletedMeanwhile(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	_, preview := f.dialogPost(t, f.form("preview", []model.DeviceID{f.garage, f.attic}, "gone", "", ""))
	if !strings.Contains(plain(preview), "Save 2 devices") {
		t.Fatalf("%s", plain(preview))
	}
	if err := f.inv.Delete(t.Context(), "admin", f.attic); err != nil {
		t.Fatal(err)
	}
	f.aud.mu.Lock()
	f.aud.events = nil
	f.aud.mu.Unlock()
	_, form := dialogFormOf(t, preview)
	form.Set("step", "save")
	code, body := f.dialogPost(t, form)
	text := plain(body)
	if code != 200 || !strings.Contains(text, "Saved 1 device") || !strings.Contains(text, "Device #"+strconv.FormatInt(int64(f.attic), 10)+" Deleted meanwhile This device was deleted.") {
		t.Fatalf("%d %s", code, text)
	}
	if got := f.stored(t, f.garage); !slices.Equal(got.Tags, []string{"test", "keep", "gone"}) {
		t.Fatalf("garage: %v", got.Tags)
	}
}

// conflictingInv changes the stored device in front of every compare-and-set, the way a writer that never
// rests would.
type conflictingInv struct {
	*inventory.Manager
	before func(model.Device)
	n      int
}

func (c *conflictingInv) UpdateIf(ctx context.Context, actor string, expected, next model.Device) error {
	c.n++
	c.before(expected)
	return c.Manager.UpdateIf(ctx, actor, expected, next)
}

// Why: a device changed under the save is never overwritten with what the preview read. The save applies the
// change again to the fresh record a bounded number of times (background writers such as discovery touch
// records all the time, and each should not cost the person a "preview again"); only a device that keeps
// changing is reported as changed meanwhile, and nothing of the edit is written for it.
func TestBulkEditSaveAppliesAgainOnAChangedDeviceThenReportsChangedMeanwhile(t *testing.T) {
	var c *conflictingInv
	f := newBulkEditFleet(t, func(m *inventory.Manager) inventory.Service {
		c = &conflictingInv{Manager: m}
		return c
	})
	touch := func(always bool) {
		done := false
		c.n = 0
		c.before = func(read model.Device) {
			if read.ID != f.garage || (done && !always) {
				return
			}
			done = true
			other := f.stored(t, f.garage)
			other.Notes += "x" // a writer that is not the edit
			if err := f.inv.Update(t.Context(), "discovery", other); err != nil {
				t.Fatal(err)
			}
		}
	}

	touch(false)
	_, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.garage}, "new", "", ""))
	if !strings.Contains(plain(body), "Saved 1 device") {
		t.Fatalf("one change under the save is absorbed: %s", plain(body))
	}
	got := f.stored(t, f.garage)
	if !slices.Equal(got.Tags, []string{"test", "keep", "new"}) || got.Notes != "x" {
		t.Fatalf("the edit lands on the fresh record and keeps the other writer's note: %+v", got)
	}

	touch(true)
	_, body = f.dialogPost(t, f.form("save", []model.DeviceID{f.garage}, "newer", "", ""))
	text := plain(body)
	if !strings.Contains(text, "Garage Door Changed meanwhile Changed by someone else while saving. Preview again to include it.") || !strings.Contains(text, "Saved 0 devices") {
		t.Fatalf("%s", text)
	}
	if c.n != editTries {
		t.Errorf("the save tried %d times, want %d", c.n, editTries)
	}
	if got := f.stored(t, f.garage); slices.Contains(got.Tags, "newer") {
		t.Fatalf("a device that kept changing was written: %v", got.Tags)
	}
}

// Why: the person Backs out of the preview to correct a tag and must find their input again, not an empty form.
func TestBulkEditBackKeepsTheInput(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	code, body := f.dialogPost(t, f.form("form", f.all(), "garden, outdoor", "test", "lab"))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	for _, want := range []string{`name="add_tags" value="garden, outdoor"`, `name="remove_tags" value="test"`, `<option value="lab" selected>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lacks %q: %s", want, body)
		}
	}
}

// Why: the preview carries the person's input as hidden fields, which the browser can alter. The save parses
// them again with the same rules, so a forged value is the same field error and writes nothing.
func TestBulkEditSaveRechecksTheCarriedInput(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	_, preview := f.dialogPost(t, f.form("preview", f.all(), "garden", "", ""))
	_, form := dialogFormOf(t, preview)
	form.Set("step", "save")
	form.Set("environment", "staging")
	if code, _ := f.post(t, "admin", form); code != 422 || len(f.updates()) != 0 {
		t.Fatalf("a forged environment: %d, %v", code, f.updates())
	}
}

// Why: "not online" is three states. The list calls a device that never answered Unknown and one that refuses the
// sign-in Auth failed; a preview that called both Offline would contradict the list, and an Auth failed device answers.
func TestBulkEditPreviewNamesTheStateTheListNames(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	f.e.health[f.garage] = model.Health{DeviceID: f.garage, State: model.HealthUnknown}
	f.e.health[f.pond] = model.Health{DeviceID: f.pond, State: model.HealthAuthFailed, LastSeen: time.Now()}
	_, body := f.dialogPost(t, f.form("preview", f.all(), "x", "", ""))
	for name, state := range map[string]model.HealthState{"Garage Door": model.HealthUnknown, "Pond Pump": model.HealthAuthFailed, "Attic Fan": model.HealthOffline} {
		row := plain(editRow(t, body, name))
		if !strings.Contains(row, label(state)) || state != model.HealthOffline && strings.Contains(row, "Offline") {
			t.Errorf("%s is %s: %s", name, state, row)
		}
	}
	_, form := f.dialogPost(t, f.form("", f.all(), "", "", "", "dialog", "1"))
	if !strings.Contains(plain(form), "so the 3 that are not online are included.") {
		t.Errorf("the form counts all three: %s", plain(form))
	}
}

// oneUnreadableInv fails to read one device, the way a broken row or a busy store would.
type oneUnreadableInv struct {
	*inventory.Manager
	id model.DeviceID
}

func (u *oneUnreadableInv) Get(ctx context.Context, id model.DeviceID) (model.Device, error) {
	if id == u.id {
		return model.Device{}, fmt.Errorf("disk error: secret-detail")
	}
	return u.Manager.Get(ctx, id)
}

// Why: one device the store cannot read must not cost the others their save (a 500 for the whole batch would). It is
// reported by its number, because its name could not be read either, and the store's text stays in the log.
func TestBulkEditSaveGoesOnWhenOneDeviceCannotBeRead(t *testing.T) {
	var u *oneUnreadableInv
	f := newBulkEditFleet(t, func(m *inventory.Manager) inventory.Service {
		u = &oneUnreadableInv{Manager: m}
		return u
	})
	u.id = f.garage
	code, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.garage, f.attic}, "new", "", ""))
	text := plain(body)
	if code != 200 || !strings.Contains(text, "Saved 1 device") || !strings.Contains(text, "Device #"+strconv.FormatInt(int64(f.garage), 10)+" Not saved") {
		t.Fatalf("%d %s", code, text)
	}
	if strings.Contains(body, "secret-detail") {
		t.Error("the store's error text reached the page")
	}
	if got := f.stored(t, f.attic); !slices.Equal(got.Tags, []string{"new"}) {
		t.Errorf("attic: %v", got.Tags)
	}
}

// Why: when every picked device was deleted meanwhile, the person learns it from the preview's Deleted rows. A Preview
// that is off without a reason would be a dead end.
func TestBulkEditOfDeletedDevicesStillPreviews(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	if err := f.inv.Delete(t.Context(), "admin", f.attic); err != nil {
		t.Fatal(err)
	}
	ids := []model.DeviceID{f.attic}
	_, form := f.dialogPost(t, f.form("", ids, "", "", "", "dialog", "1"))
	btn := regexp.MustCompile(`<button[^>]*value="preview"[^>]*>`).FindString(form)
	if btn == "" || strings.Contains(btn, "disabled") {
		t.Errorf("Preview is off: %q", btn)
	}
	if _, body := f.dialogPost(t, f.form("preview", ids, "x", "", "")); !strings.Contains(plain(body), "This device was deleted.") {
		t.Errorf("the preview does not say it: %s", plain(body))
	} else if !strings.Contains(plain(body), "Edit 1 device: preview") {
		t.Errorf("the title counts other devices than the preview lists: %s", plain(body))
	}
}

// Why: the focus belongs on the field with the error, or the person has to look for what was refused.
func TestBulkEditFocusesTheFieldWithTheError(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	focused := func(body string) string {
		return regexp.MustCompile(`<input[^>]*autofocus[^>]*>`).FindString(body)
	}
	_, body := f.dialogPost(t, f.form("preview", f.all(), "x", "x", ""))
	if in := focused(body); !strings.Contains(in, `name="remove_tags"`) || strings.Count(body, "autofocus") != 1 {
		t.Errorf("the tag is in both lists, the error is on Remove tags: %q", in)
	}
	_, body = f.dialogPost(t, f.form("preview", f.all(), "", "", ""))
	if in := focused(body); !strings.Contains(in, `name="add_tags"`) {
		t.Errorf("an empty edit starts at Add tags: %q", in)
	}
}

// Why: with nothing saved there is no audit entry, so the result must not speak of one.
func TestBulkEditResultNamesAuditEntriesOnlyWhenSomethingWasSaved(t *testing.T) {
	f := newBulkEditFleet(t, nil)
	_, body := f.dialogPost(t, f.form("save", []model.DeviceID{f.valve}, "one more", "", ""))
	if text := plain(body); !strings.Contains(text, "Saved 0 devices") || strings.Contains(text, "audit log") {
		t.Errorf("%s", text)
	}
}

func manyTags(n int) string {
	var t []string
	for i := 1; i <= n; i++ {
		t = append(t, fmt.Sprintf("n%02d", i))
	}
	return strings.Join(t, ",")
}
