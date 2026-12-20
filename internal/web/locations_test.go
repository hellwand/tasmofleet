package web

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// locCall is one call the fakeLocations saw.
type locCall struct {
	Method, Actor, Name string
	ID                  model.LocationID
}

// fakeLocations is the web.Locations of the page tests (#1341), shared by every test that sets Deps.Locations:
// build it with newFakeLocations and hand it to setupWith(t, func(d *Deps) { d.Locations = f }). It implements every
// method of Locations and refuses on its own the way inventory and the store do: the home base and a location with
// devices cannot be deleted, an unknown id is store.ErrNotFound, a name must be 1-64 runes, and a name another
// location has (ignoring case) is inventory.ErrLocationNameTaken. Ids are never reused. Every call is logged
// (Calls, Writes), and Err forces a method (the key is its name, "ListLocations" and so on) to return an error
// before it does anything, to try each typed error: inventory.ErrInvalid, ErrLocationNameTaken, ErrUnknownLocation,
// ErrHomeLocation, ErrLocationInUse and store.ErrNotFound.
type fakeLocations struct {
	mu    sync.Mutex
	locs  []model.Location
	next  model.LocationID
	calls []locCall
	// Err forces the named method to fail with this error and change nothing.
	Err map[string]error
}

// newFakeLocations seeds the fake with locs. A location without an ID gets the next free one. The home base is added
// as "Home base" (id 1, no devices) unless one of locs is the home base.
func newFakeLocations(locs ...model.Location) *fakeLocations {
	f := &fakeLocations{Err: map[string]error{}}
	hasHome := false
	for _, l := range locs {
		hasHome = hasHome || l.Home || l.ID == model.HomeLocation
	}
	if !hasHome {
		f.locs = append(f.locs, model.Location{ID: model.HomeLocation, Name: "Home base", Home: true})
	}
	for _, l := range locs {
		if l.ID == model.HomeLocation {
			l.Home = true
		}
		if l.ID == 0 {
			l.ID = f.maxID() + 1
		}
		f.locs = append(f.locs, l)
	}
	f.next = f.maxID() + 1
	return f
}

func (f *fakeLocations) maxID() model.LocationID {
	var m model.LocationID
	for _, l := range f.locs {
		m = max(m, l.ID)
	}
	return m
}

// SetDevices sets how many devices a location holds (a device moved in or out while a page was open).
func (f *fakeLocations) SetDevices(id model.LocationID, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.locs {
		if f.locs[i].ID == id {
			f.locs[i].Devices = n
		}
	}
}

// Calls is every call so far, reads included.
func (f *fakeLocations) Calls() []locCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Writes is the calls of the three writing methods.
func (f *fakeLocations) Writes() []locCall {
	var out []locCall
	for _, c := range f.Calls() {
		if c.Method != "ListLocations" && c.Method != "GetLocation" {
			out = append(out, c)
		}
	}
	return out
}

// Names is the names of the locations now, in list order.
func (f *fakeLocations) Names() []string {
	var out []string
	for _, l := range f.locs {
		out = append(out, l.Name)
	}
	return out
}

func (f *fakeLocations) enter(method, actor string, id model.LocationID, name string) error {
	f.calls = append(f.calls, locCall{Method: method, Actor: actor, ID: id, Name: name})
	return f.Err[method]
}

func (f *fakeLocations) find(id model.LocationID) int {
	return slices.IndexFunc(f.locs, func(l model.Location) bool { return l.ID == id })
}

// taken is the rule of inventory.nameTaken: another location has the name, ignoring case.
func (f *fakeLocations) taken(name string, self model.LocationID) bool {
	return slices.ContainsFunc(f.locs, func(l model.Location) bool { return l.ID != self && strings.EqualFold(l.Name, name) })
}

func (f *fakeLocations) ListLocations(context.Context) ([]model.Location, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter("ListLocations", "", 0, ""); err != nil {
		return nil, err
	}
	out := slices.Clone(f.locs)
	slices.SortStableFunc(out, func(a, b model.Location) int {
		switch {
		case a.Home != b.Home:
			if a.Home {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

func (f *fakeLocations) GetLocation(_ context.Context, id model.LocationID) (model.Location, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter("GetLocation", "", id, ""); err != nil {
		return model.Location{}, err
	}
	if i := f.find(id); i >= 0 {
		return f.locs[i], nil
	}
	return model.Location{}, store.ErrNotFound
}

func (f *fakeLocations) CreateLocation(_ context.Context, actor, name string) (model.LocationID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter("CreateLocation", actor, 0, name); err != nil {
		return 0, err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return 0, fmt.Errorf("%w: location name must be 1-64 printable characters", inventory.ErrInvalid)
	}
	if f.taken(name, 0) {
		return 0, fmt.Errorf("%w: a location named %q exists", inventory.ErrLocationNameTaken, name)
	}
	id := f.next
	f.next++
	f.locs = append(f.locs, model.Location{ID: id, Name: name})
	return id, nil
}

func (f *fakeLocations) RenameLocation(_ context.Context, actor string, id model.LocationID, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter("RenameLocation", actor, id, name); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return fmt.Errorf("%w: location name must be 1-64 printable characters", inventory.ErrInvalid)
	}
	i := f.find(id)
	if i < 0 {
		return store.ErrNotFound
	}
	if f.taken(name, id) {
		return fmt.Errorf("%w: a location named %q exists", inventory.ErrLocationNameTaken, name)
	}
	f.locs[i].Name = name
	return nil
}

func (f *fakeLocations) DeleteLocation(_ context.Context, actor string, id model.LocationID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter("DeleteLocation", actor, id, ""); err != nil {
		return err
	}
	i := f.find(id)
	switch {
	case i < 0:
		return store.ErrNotFound
	case f.locs[i].Home:
		return inventory.ErrHomeLocation
	case f.locs[i].Devices > 0:
		return inventory.ErrLocationInUse
	}
	f.locs = slices.Delete(f.locs, i, i+1)
	return nil
}

// ---- the page ----

// locSeed is the fleet of the page tests: Home base 7 devices (id 1), Workshop 5 (id 2), Garden shed 1 (id 3),
// Holiday flat 0 (id 4).
func locSeed() *fakeLocations {
	return newFakeLocations(
		model.Location{ID: 1, Name: "Home base", Home: true, Devices: 7},
		model.Location{ID: 2, Name: "Workshop", Devices: 5},
		model.Location{ID: 3, Name: "Garden shed", Devices: 1},
		model.Location{ID: 4, Name: "Holiday flat"},
	)
}

func withLocations(f *fakeLocations) func(*Deps) { return func(d *Deps) { d.Locations = f } }

func locForm(op string, kv ...string) url.Values {
	v := url.Values{"csrf": {"tok"}, "op": {op}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

// Why: a location is the fleet's own structure, so only an admin may change it, like the Edit page. An operator or
// anybody else must be refused before the service is asked, on every method: a refused request that still reached the
// service would be a write by someone who may not write.
func TestLocationsPageIsForAdminsOnly(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	for _, role := range []string{"operator", "viewer", ""} {
		if resp, _ := e.do(t, "GET", "/devices/locations", role, nil); resp.StatusCode != 403 && resp.StatusCode != 401 {
			t.Errorf("%q GET: status %d, want 403 or 401", role, resp.StatusCode)
		}
		resp, _ := e.do(t, "POST", "/devices/locations", role, locForm("delete", "id", "4"))
		if resp.StatusCode != 403 && resp.StatusCode != 401 {
			t.Errorf("%q POST: status %d, want 403 or 401", role, resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "GET", "/devices/locations", "operator", nil); resp.StatusCode != 403 {
		t.Errorf("operator GET: status %d, want 403", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/devices/locations", "operator", locForm("delete", "id", "4")); resp.StatusCode != 403 {
		t.Errorf("operator POST: status %d, want 403", resp.StatusCode)
	}
	if c := f.Calls(); len(c) != 0 {
		t.Fatalf("a refused request reached the service: %+v", c)
	}
	if got := f.Names(); len(got) != 4 {
		t.Fatalf("the list changed: %v", got)
	}
}

// Why: the list is how an admin sees what a location holds before deleting it. Each location shows its device count
// as a link to the list filtered by it, the home base is marked and has no Delete (it can never go), and a location
// with devices shows Delete as the blocked button with the reason on the page, not a button that fails on click.
func TestLocationsPageListsCountsMarksHomeAndBlocksUsed(t *testing.T) {
	e := setupWith(t, withLocations(locSeed()))
	resp, body := e.do(t, "GET", "/devices/locations", "admin", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{
		"<h1>Locations</h1>", "Every device is in exactly one location. 4 locations, 13 devices.",
		`<span class="tag">Default</span>`,
		`<a href="/tf/devices?location=1">7 devices</a>`, `<a href="/tf/devices?location=2">5 devices</a>`, `<a href="/tf/devices?location=3">1 device</a>`,
		"No devices",
		`aria-label="Rename Home base"`, `aria-label="Rename Workshop"`,
		// Delete: blocked while devices are in, a dialog opener while empty
		`aria-label="Delete Workshop"`, `aria-label="Delete Garden shed"`, `aria-label="Delete Holiday flat"`, "Move the devices to another location to delete this one.", "Move the device to another location to delete this one.",
		`data-dialog="dlg-loc-delete-4"`, "Delete Holiday flat?", "Delete location",
		`data-dialog="dlg-loc-rename-2"`, "Rename Workshop",
		`name="op" value="add"`, `name="csrf" value="tok"`, "Add location", "A site or a building. Up to 64 characters.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in the Locations page", want)
		}
	}
	if strings.Contains(body, `aria-label="Delete Home base"`) || strings.Contains(body, "dlg-loc-delete-1") {
		t.Error("the home base has a Delete")
	}
	for _, id := range []string{"2", "3"} {
		if strings.Contains(body, "dlg-loc-delete-"+id) {
			t.Errorf("location %s holds devices but has a delete dialog", id)
		}
	}
	if !strings.Contains(body, `aria-disabled="true"`) {
		t.Error("a location with devices has no blocked Delete")
	}
	if strings.Count(body, `class="urow"`) != 4 {
		t.Errorf("rows: %d, want 4", strings.Count(body, `class="urow"`))
	}
}

// Why: adding, renaming and deleting are writes of the signed-in admin: the audit names who did it, so the actor must
// reach the service as the principal, never a fixed name (the audit row itself is written by inventory and tested
// there). The answer is a redirect with a fixed word, so a refresh never repeats the write.
func TestLocationsWritesPassTheActorAndRedirect(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	for _, c := range []struct {
		form    url.Values
		want    locCall
		flash   string
		flashOf string
	}{
		{locForm("add", "name", "Garage"), locCall{Method: "CreateLocation", Actor: "test:admin", Name: "Garage"}, "location-added", "Location added."},
		{locForm("rename", "id", "2", "name", "Studio"), locCall{Method: "RenameLocation", Actor: "test:admin", ID: 2, Name: "Studio"}, "location-renamed", "Location renamed."},
		{locForm("delete", "id", "4"), locCall{Method: "DeleteLocation", Actor: "test:admin", ID: 4}, "location-deleted", "Location deleted."},
	} {
		resp, _ := e.do(t, "POST", "/devices/locations", "admin", c.form)
		if resp.StatusCode != 303 || resp.Header.Get("Location") != "/tf/devices/locations?ok="+c.flash {
			t.Fatalf("%s: status %d, Location %q", c.want.Method, resp.StatusCode, resp.Header.Get("Location"))
		}
		if w := f.Writes(); len(w) == 0 || w[len(w)-1] != c.want {
			t.Fatalf("writes %+v, want last %+v", w, c.want)
		}
		_, body := e.do(t, "GET", "/devices/locations?ok="+c.flash, "admin", nil)
		if !strings.Contains(body, c.flashOf) {
			t.Errorf("ok=%s shows no %q", c.flash, c.flashOf)
		}
	}
	if got := strings.Join(f.Names(), ","); got != "Home base,Studio,Garden shed,Garage" {
		t.Errorf("names after the three writes: %s", got)
	}
	// A word the page does not know is no flash, and no text of the query is ever drawn.
	_, body := e.do(t, "GET", "/devices/locations?ok=%3Cb%3Eevil", "admin", nil)
	if strings.Contains(body, "evil") {
		t.Error("an unknown ?ok= value reached the page")
	}
}

// Why: the home base is where every new device starts, so it can never go. The page offers no Delete for it, but a
// crafted post can ask: the answer must say why and change nothing (the service refuses with ErrHomeLocation; the page
// must not turn that into a 500 or a silent success).
func TestLocationsDeleteOfTheHomeBaseIsRefusedAndChangesNothing(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	resp, body := e.do(t, "POST", "/devices/locations", "admin", locForm("delete", "id", "1"))
	if resp.StatusCode != 409 {
		t.Fatalf("status %d, want 409", resp.StatusCode)
	}
	for _, want := range []string{`role="alert"`, "Couldn’t delete Home base.", "The default location can’t be deleted."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if len(f.Names()) != 4 || !strings.Contains(body, `aria-label="Rename Home base"`) {
		t.Errorf("the list changed or is not drawn again: %v", f.Names())
	}
}

// Why: a device may move into a location after the admin's page was drawn (or the post comes without JavaScript).
// The database refuses the delete atomically; the page must then say why with the count as it is now and the way to
// those devices, draw the list again from fresh data (so that row now has the blocked Delete) and delete nothing.
func TestLocationsDeleteOfAUsedLocationIsRefusedWithTheCountAndALink(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	// the page was drawn while Holiday flat was empty; a device moved in since
	f.SetDevices(4, 2)
	resp, body := e.do(t, "POST", "/devices/locations", "admin", locForm("delete", "id", "4"))
	if resp.StatusCode != 409 {
		t.Fatalf("status %d, want 409", resp.StatusCode)
	}
	for _, want := range []string{
		`role="alert"`, "Couldn’t delete Holiday flat.", "2 devices are in it now.", "Move them to another location first, then delete the location.",
		`href="/tf/devices?location=4"`, "Show its 2 devices",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "dlg-loc-delete-4") {
		t.Error("the row still offers the delete dialog after the refusal")
	}
	if !slices.Contains(f.Names(), "Holiday flat") {
		t.Error("the location was deleted")
	}
	f.SetDevices(4, 1)
	_, body = e.do(t, "POST", "/devices/locations", "admin", locForm("delete", "id", "4"))
	if !strings.Contains(body, "1 device is in it now. Move it to another location first") || !strings.Contains(body, "Show its device") {
		t.Errorf("the singular is not worded: %.300s", body)
	}
}

// Why: a duplicate name is the one mistake a person makes on purpose-looking input ("workshop" next to "Workshop"),
// so it is a field error at the Name input, in the page's own words, with the typed value kept, never a banner or a
// 500 and never a second location.
func TestLocationsAddWithATakenOrBadNameIsAFieldError(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	for _, c := range []struct{ name, want string }{
		{"workshop", "A location with this name already exists."},
		{"   ", "Use a name of 1 to 64 printable characters."},
		{strings.Repeat("x", 65), "Use a name of 1 to 64 printable characters."},
	} {
		resp, body := e.do(t, "POST", "/devices/locations", "admin", locForm("add", "name", c.name))
		if resp.StatusCode != 422 {
			t.Fatalf("%q: status %d, want 422", c.name, resp.StatusCode)
		}
		if !strings.Contains(body, `<span class="ufield-err" id="err-name">`+c.want+`</span>`) || !strings.Contains(body, `aria-invalid="true"`) {
			t.Errorf("%q: no field error %q", c.name, c.want)
		}
		if !strings.Contains(body, `value="`+c.name+`"`) {
			t.Errorf("%q: the typed value was not kept", c.name)
		}
		if strings.Contains(body, `data-autoopen`) {
			t.Errorf("%q: a rename dialog opened for an Add error", c.name)
		}
	}
	if len(f.Names()) != 4 {
		t.Fatalf("a refused add created a location: %v", f.Names())
	}
}

// Why: the same field error belongs to the rename dialog, where the person typed it: the page comes back with that
// dialog open (data-autoopen, dialog.js turns it into a modal once) so the error is not hidden behind a closed dialog,
// with the typed value in the field, and the location keeps its name.
func TestLocationsRenameToATakenNameReopensItsDialogWithTheError(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	resp, body := e.do(t, "POST", "/devices/locations", "admin", locForm("rename", "id", "2", "name", "garden SHED"))
	if resp.StatusCode != 422 {
		t.Fatalf("status %d, want 422", resp.StatusCode)
	}
	i := strings.Index(body, `id="dlg-loc-rename-2"`)
	if i < 0 {
		t.Fatal("no rename dialog of Workshop")
	}
	dlg := body[i : i+strings.Index(body[i:], "</dialog>")]
	for _, want := range []string{"A location with this name already exists.", `value="garden SHED"`, `aria-invalid="true"`} {
		if !strings.Contains(dlg, want) {
			t.Errorf("the dialog lacks %q: %s", want, dlg)
		}
	}
	if !strings.Contains(dialogTag(body, "dlg-loc-rename-2"), " data-autoopen") || strings.Count(body, "data-autoopen") != 1 {
		t.Error("the dialog is not drawn open, or another dialog is")
	}
	if strings.Contains(body, `value="garden SHED"`) && strings.Count(body, `value="garden SHED"`) != 1 {
		t.Error("the typed value is in more than one field")
	}
	if got := f.Names(); !slices.Contains(got, "Workshop") {
		t.Errorf("the location was renamed: %v", got)
	}
}

// Why: a location another admin deleted (or a mistyped id) is not a field error of the Name input: the id belongs to
// no field, and an ErrInvalid-wrapping error for it must not show up as "Name" being wrong. The page says the location
// is gone, draws the list as it is, and writes nothing.
func TestLocationsRenameAndDeleteOfAnUnknownIDSayItIsGone(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	for _, c := range []struct {
		name string
		form url.Values
		err  error
	}{
		{"rename", locForm("rename", "id", "99", "name", "Studio"), nil},
		// The name is checked before the id, so the refusal is about the name; its row is gone, and so is the only
		// place that could show a field error. Without the banner the dialog would vanish without a word.
		{"rename with a bad name", locForm("rename", "id", "99", "name", " "), nil},
		{"delete", locForm("delete", "id", "99"), nil},
		{"delete (unknown location error)", locForm("delete", "id", "99"), inventory.ErrUnknownLocation},
	} {
		if c.err != nil {
			f.Err["DeleteLocation"] = c.err
		}
		resp, body := e.do(t, "POST", "/devices/locations", "admin", c.form)
		if resp.StatusCode != 404 || !strings.Contains(body, "That location no longer exists.") || !strings.Contains(body, `role="alert"`) {
			t.Errorf("%s: status %d, no banner: %.200s", c.name, resp.StatusCode, body)
		}
		if strings.Contains(body, "ufield-err") {
			t.Errorf("%s: drawn as a field error", c.name)
		}
	}
	if len(f.Names()) != 4 {
		t.Errorf("the list changed: %v", f.Names())
	}
}

// Why: a request that names no operation, an unknown one, or an id that is no number cannot be a click on this page.
// It must be refused before the service is asked (a write with a guessed meaning would be a write to a wrong
// location), and a failure of the service itself is a logged 500 that never shows its text.
func TestLocationsBadRequestsNeverReachTheService(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	for name, form := range map[string]url.Values{
		"no op":          {"csrf": {"tok"}, "name": {"x"}},
		"unknown op":     locForm("purge", "id", "2"),
		"rename, no id":  locForm("rename", "name", "x"),
		"delete, no id":  locForm("delete"),
		"delete, text":   locForm("delete", "id", "two"),
		"rename, zero":   locForm("rename", "id", "0", "name", "x"),
		"delete, signed": locForm("delete", "id", "-3"),
	} {
		if resp, _ := e.do(t, "POST", "/devices/locations", "admin", form); resp.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
	}
	if w := f.Writes(); len(w) != 0 {
		t.Fatalf("a bad request wrote: %+v", w)
	}
	f.Err["CreateLocation"] = fmt.Errorf("disk on fire: secret-detail")
	resp, body := e.do(t, "POST", "/devices/locations", "admin", locForm("add", "name", "Garage"))
	if resp.StatusCode != 500 || strings.Contains(body, "secret-detail") {
		t.Errorf("a failing service: status %d, body %.120s", resp.StatusCode, body)
	}
	delete(f.Err, "CreateLocation")
	f.Err["ListLocations"] = fmt.Errorf("db gone")
	if resp, _ := e.do(t, "GET", "/devices/locations", "admin", nil); resp.StatusCode != 500 {
		t.Errorf("list failure: status %d, want 500", resp.StatusCode)
	}
}

// Why: without JavaScript the Rename link leads to the page with that row's dialog drawn open and the Delete link to the
// confirmation page, so the confirmation still exists. Both need a Cancel that works without a script (a link), and the
// open form must stand above the list, where a phone shows it. A GET is never a write (a link anybody can send),
// whatever its query says.
func TestLocationsGetNeverWritesAndOpensTheFormOfTheLinkedRow(t *testing.T) {
	f := locSeed()
	e := setupWith(t, withLocations(f))
	_, body := e.do(t, "GET", "/devices/locations?rename=2", "admin", nil)
	if !strings.Contains(dialogTag(body, "dlg-loc-rename-2"), " data-autoopen") {
		t.Error("?rename=2 does not draw the Workshop dialog open")
	}
	const back = `href="/tf/devices/locations"`
	i, list := strings.Index(body, `<dialog id="dlg-loc-rename-2"`), strings.Index(body, `class="ulist loc-list"`)
	if i < 0 || list < i {
		t.Error("the open rename form does not stand above the list")
	} else if dlg := body[i : i+strings.Index(body[i:], "</dialog>")]; !strings.Contains(dlg, back) || strings.Contains(dlg, "data-close") {
		t.Error("the open rename form has no Cancel that works without a script")
	}
	if strings.Count(body, `id="dlg-loc-rename-2"`) != 1 {
		t.Error("the Workshop dialog is drawn twice")
	}
	_, body = e.do(t, "GET", "/devices/locations?delete=4", "admin", nil)
	for _, want := range []string{
		"<h1>Delete Holiday flat?</h1>", "No device is in it.", `class="ucard confirm-card"`,
		`name="op" value="delete"`, `name="id" value="4"`, `name="csrf" value="tok"`, `<a class="btn" ` + back,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("?delete=4 is no confirmation page of Holiday flat: missing %q", want)
		}
	}
	for _, q := range []string{"?rename=99", "?delete=1", "?delete=2", "?rename=x", "?delete=-1"} {
		resp, body := e.do(t, "GET", "/devices/locations"+q, "admin", nil)
		if resp.StatusCode != 200 || strings.Contains(body, "data-autoopen") || strings.Contains(body, "confirm-card") {
			t.Errorf("%s: status %d or a confirmation that has no row to act on", q, resp.StatusCode)
		}
	}
	if w := f.Writes(); len(w) != 0 {
		t.Fatalf("a GET wrote: %+v", w)
	}
}

// Why: the page exists only when the service does. Without Deps.Locations the address must fall through to what it is
// without the feature (a device named "locations" that does not exist: 404 for the page, nothing written for a post)
// and the menu must not offer a link that leads there.
func TestLocationsPageNeedsItsService(t *testing.T) {
	e := setup(t)
	if resp, _ := e.do(t, "GET", "/devices/locations", "admin", nil); resp.StatusCode != 404 {
		t.Errorf("GET without the service: status %d, want 404", resp.StatusCode)
	}
	resp, _ := e.do(t, "POST", "/devices/locations", "admin", locForm("add", "name", "Garage"))
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		t.Errorf("POST without the service: status %d, want a 4xx", resp.StatusCode)
	}
	for _, p := range []string{"/devices", "/"} {
		if _, body := e.do(t, "GET", p, "admin", nil); strings.Contains(body, `href="/tf/devices/locations"`) {
			t.Errorf("%s offers Locations without the service", p)
		}
	}
	if devs, _ := e.inv.List(t.Context()); len(devs) != 2 {
		t.Errorf("the post changed the devices: %d, want 2", len(devs))
	}
}

// Why: the menu follows role, mode and service (ui.TestMenuOffersLocationsLastToAdminsOutsideSimpleMode); this checks
// that the handler feeds it: an admin sees the entry with the service, an operator never does, Simple mode hides it
// while the page still opens by its address (a mode only hides, simplemode_source_test.go), and the page lights its
// own entry.
func TestLocationsMenuEntryFollowsRoleAndMode(t *testing.T) {
	simple := false
	e := setupWith(t, func(d *Deps) { d.Locations = locSeed(); d.SimpleMode = func() bool { return simple } })
	link := `href="/tf/devices/locations"`
	if _, body := e.do(t, "GET", "/devices", "admin", nil); !strings.Contains(body, link) {
		t.Error("the admin's menu has no Locations")
	}
	if _, body := e.do(t, "GET", "/devices", "operator", nil); strings.Contains(body, link) {
		t.Error("the operator's menu offers Locations")
	}
	_, body := e.do(t, "GET", "/devices/locations", "admin", nil)
	if !strings.Contains(body, link+` aria-current="page"`) && !strings.Contains(body, `aria-current="page" `+link) {
		t.Errorf("the Locations page does not light its own entry")
	}
	simple = true
	if _, body := e.do(t, "GET", "/devices", "admin", nil); strings.Contains(body, link) {
		t.Error("Simple mode offers Locations")
	}
	if resp, _ := e.do(t, "GET", "/devices/locations", "admin", nil); resp.StatusCode != 200 {
		t.Errorf("Simple mode closed the page itself: %d", resp.StatusCode)
	}
}

// dialogTag is the opening tag of the dialog with this id, "" when the page has none.
func dialogTag(body, id string) string {
	i := strings.Index(body, `<dialog id="`+id+`"`)
	if i < 0 {
		return ""
	}
	return body[i : i+strings.Index(body[i:], ">")+1]
}
