package inventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// locInventory is the inventory on the real store with the locations wired, as package app builds it.
func locInventory(t *testing.T) (*inventory.Manager, *store.SQLite, *rowLog) {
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
	rec := &rowLog{}
	m, err := inventory.New(inventory.Options{Store: st, Locations: st, Audit: rec, Networks: []netip.Prefix{netip.MustParsePrefix("172.31.13.0/24")}})
	if err != nil {
		t.Fatal(err)
	}
	return m, st, rec
}

func detailOf(t *testing.T, e model.AuditEvent) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
		t.Fatalf("audit detail %q: %v", e.Detail, err)
	}
	return d
}

// Why (#1341): a location name is what the filter, the Move menu and the device header show. An empty name, one
// that only differs by spaces around it, one too long for those places or one with control characters (a line
// break that splits a menu entry) must be refused before anything is stored, with ErrInvalid so the page shows a
// field error.
func TestLocationNameRules(t *testing.T) {
	m, _, _ := locInventory(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, in, stored string
		ok               bool
	}{
		{"plain", "Garage", "Garage", true},
		{"trimmed", "  Attic \t", "Attic", true},
		{"64 runes", strings.Repeat("ä", 64), strings.Repeat("ä", 64), true},
		{"65 runes", strings.Repeat("ä", 65), "", false},
		{"empty", "", "", false},
		{"only spaces", "   ", "", false},
		{"line break", "Ga\nrage", "", false},
		{"NUL", "Ga\x00rage", "", false},
		// Invisible characters make a name look like another one, which the uniqueness check would not catch.
		{"zero-width space", "Garage\u200b", "", false},
		{"line separator", "Ga\u2028rage", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := m.CreateLocation(ctx, "admin", tc.in)
			if !tc.ok {
				if !errors.Is(err, inventory.ErrInvalid) {
					t.Fatalf("CreateLocation(%q) = %d, %v; want ErrInvalid", tc.in, id, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateLocation(%q): %v", tc.in, err)
			}
			if l, _ := m.GetLocation(ctx, id); l.Name != tc.stored {
				t.Fatalf("stored name %q, want %q", l.Name, tc.stored)
			}
		})
	}
	if err := m.UpdateLocation(ctx, "admin", model.HomeLocation, "Ga\rrage", model.LocationExpect{}); !errors.Is(err, inventory.ErrInvalid) {
		t.Fatalf("rename to a name with a control character: %v, want ErrInvalid", err)
	}
}

// Why (#1341): "Küche" and "KÜCHE" read as the same place to a person. SQLite's NOCASE only folds ASCII, so the
// inventory compares the names Unicode-aware and refuses the second, for a new location and for a rename.
func TestLocationNameUniqueIgnoringUnicodeCase(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	id, err := m.CreateLocation(ctx, "admin", "Küche")
	if err != nil {
		t.Fatal(err)
	}
	// ErrLocationNameTaken is what the page words as "A location with this name already exists" (#1341): it must
	// be told apart from a bad name by type, not by the error text, and it is still an ErrInvalid.
	if _, err := m.CreateLocation(ctx, "admin", "KÜCHE"); !errors.Is(err, inventory.ErrInvalid) || !errors.Is(err, inventory.ErrLocationNameTaken) {
		t.Fatalf("create 'KÜCHE' next to 'Küche': %v, want ErrLocationNameTaken (an ErrInvalid)", err)
	}
	if _, err := m.CreateLocation(ctx, "admin", ""); errors.Is(err, inventory.ErrLocationNameTaken) {
		t.Fatalf("an empty name is not a taken name: %v", err)
	}
	if e, ok := rec.last("location.create"); !ok || e.Result == "ok" {
		t.Fatalf("the refused create is not audited as refused: %+v", e)
	}
	if err := m.UpdateLocation(ctx, "admin", model.HomeLocation, "küche", model.LocationExpect{}); !errors.Is(err, inventory.ErrLocationNameTaken) {
		t.Fatalf("rename the home base to 'küche': %v, want ErrLocationNameTaken", err)
	}
	if err := m.UpdateLocation(ctx, "admin", id, "KÜCHE", model.LocationExpect{}); err != nil {
		t.Fatalf("a location renamed to another spelling of its own name: %v", err)
	}
}

// Why (#1341): who created, renamed or deleted which location must be in the audit log, under the location as its
// target, with the names a person reads (a rename with the old and the new name), so the log still says what a
// deleted location was called.
func TestLocationChangesAreAudited(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	id, err := m.CreateLocation(ctx, "anna", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	target := "location:" + strconv.FormatInt(int64(id), 10)
	e, ok := rec.last("location.create")
	if !ok || e.Actor != "anna" || e.Target != target || e.Result != "ok" || detailOf(t, e)["name"] != "Shed" {
		t.Fatalf("create audit %+v (found %v), want actor anna, target %s, name Shed", e, ok, target)
	}
	if err := m.UpdateLocation(ctx, "anna", id, "Garden shed", model.LocationExpect{}); err != nil {
		t.Fatal(err)
	}
	e, _ = rec.last("location.update")
	if d := detailOf(t, e); e.Target != target || d["from"] != "Shed" || d["to"] != "Garden shed" || d["name"] != "Garden shed" {
		t.Fatalf("rename audit %+v, want target %s, from Shed, to Garden shed", e, target)
	}
	// A refused rename leaves the name as it was, so the target cell names this location by its old name, never by
	// the name it was refused for, which belongs to another location.
	if _, err := m.CreateLocation(ctx, "anna", "Garage"); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateLocation(ctx, "anna", id, "garage", model.LocationExpect{}); !errors.Is(err, inventory.ErrLocationNameTaken) {
		t.Fatalf("rename to a taken name: %v, want ErrLocationNameTaken", err)
	}
	e, _ = rec.last("location.update")
	if d := detailOf(t, e); e.Result == "ok" || d["name"] != "Garden shed" || d["to"] != "garage" {
		t.Fatalf("refused rename audit %+v, want the old name Garden shed as the name and garage as to", e)
	}
	// A rename to the same name changes nothing: no write, no audit row (#988).
	n := rec.count("location.update")
	if err := m.UpdateLocation(ctx, "anna", id, " Garden shed ", model.LocationExpect{}); err != nil {
		t.Fatal(err)
	}
	if rec.count("location.update") != n {
		t.Fatal("a rename that changed nothing was audited")
	}
	if err := m.DeleteLocation(ctx, "anna", id); err != nil {
		t.Fatal(err)
	}
	e, _ = rec.last("location.delete")
	if e.Target != target || e.Result != "ok" || detailOf(t, e)["name"] != "Garden shed" {
		t.Fatalf("delete audit %+v, want target %s with the name", e, target)
	}
}

// Why (#1341): the home base and a location that still holds devices cannot be deleted. The page must be able to
// say which of the two it was (typed errors), and the refusal must be audited as refused, with nothing deleted.
func TestLocationDeleteRefusals(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	if err := m.DeleteLocation(ctx, "admin", model.HomeLocation); !errors.Is(err, inventory.ErrHomeLocation) {
		t.Fatalf("delete the home base: %v, want ErrHomeLocation", err)
	}
	if e, _ := rec.last("location.delete"); e.Result == "ok" || e.Target != "location:1" {
		t.Fatalf("refused delete of the home base audited as %+v", e)
	}
	shed, err := m.CreateLocation(ctx, "admin", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, "admin", model.Device{Name: "pump", Address: "172.31.13.20", LocationID: shed}); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteLocation(ctx, "admin", shed); !errors.Is(err, inventory.ErrLocationInUse) {
		t.Fatalf("delete a location with a device in it: %v, want ErrLocationInUse", err)
	}
	if _, err := m.GetLocation(ctx, shed); err != nil {
		t.Fatalf("the refused delete removed the location: %v", err)
	}
}

// Why (#1341): a device moved to a location that does not exist (deleted meanwhile, or a forged id) must be refused
// as a field error of the edit (ErrInvalid, and ErrUnknownLocation for the page to name the field), never as a 500,
// and nothing of the edit may be written.
func TestUnknownLocationIsInvalid(t *testing.T) {
	m, _, _ := locInventory(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "admin", model.Device{Name: "lamp", Address: "172.31.13.10"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := d
	next.Notes, next.LocationID = "typed", 999
	for name, err := range map[string]error{
		"Update":   m.Update(ctx, "admin", next),
		"UpdateIf": m.UpdateIf(ctx, "admin", d, next),
	} {
		if !errors.Is(err, inventory.ErrInvalid) || !errors.Is(err, inventory.ErrUnknownLocation) || !strings.Contains(err.Error(), "location 999") {
			t.Errorf("%s to location 999: %v; want ErrInvalid and ErrUnknownLocation naming the id", name, err)
		}
	}
	if got, _ := m.Get(ctx, id); got.Notes != "" || got.LocationID != model.HomeLocation {
		t.Fatalf("the refused move wrote %+v", got)
	}
	_, err = m.Create(ctx, "admin", model.Device{Name: "other", Address: "172.31.13.11", LocationID: 999})
	if !errors.Is(err, inventory.ErrInvalid) || !errors.Is(err, inventory.ErrUnknownLocation) {
		t.Fatalf("create in location 999: %v; want ErrInvalid and ErrUnknownLocation", err)
	}
}

// Why (#1341): a new device, from the Add page, a scan or the import, lands in the home base; a scan that finds a
// device again must leave it where the admin put it. The location is TasmoFleet's mark, nothing a device reports.
func TestRediscoveryKeepsTheLocation(t *testing.T) {
	m, _, _ := locInventory(t)
	ctx := context.Background()
	shed, err := m.CreateLocation(ctx, "admin", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	id, created, err := m.Upsert(ctx, "discovery", model.Device{Name: "pump", Address: "172.31.13.20", MAC: "aa:bb:cc:dd:ee:20"})
	if err != nil || !created {
		t.Fatalf("upsert = %d, %v, %v; want a new device", id, created, err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if read.LocationID != model.HomeLocation {
		t.Fatalf("a device new to Upsert is in %d, want the home base", read.LocationID)
	}
	next := read
	next.LocationID = shed
	if err := m.UpdateIf(ctx, "admin", read, next); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Upsert(ctx, "discovery", model.Device{Name: "pump", Address: "172.31.13.20", MAC: "aa:bb:cc:dd:ee:20", Topic: "pump"}); err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Topic != "pump" || got.LocationID != shed {
		t.Fatalf("after the rediscovery: topic %q, location %d; want the topic learned and the device still in %d", got.Topic, got.LocationID, shed)
	}
}

// Why (#1341): many callers hold a device struct without the location (zero): the probe and restore paths, older
// code, a form that does not show the field. A zero in expected must not turn every such write into a conflict, and
// a zero in next must not move the device or count as a change; a save that changes nothing else stays unwritten
// and unaudited (#988).
func TestZeroLocationInExpectedAndNextKeepsTheStoredOne(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	shed, err := m.CreateLocation(ctx, "admin", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.Create(ctx, "admin", model.Device{Name: "pump", Address: "172.31.13.20", LocationID: shed})
	if err != nil {
		t.Fatal(err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	zero := read
	zero.LocationID = 0
	before := rec.count("device.update")
	if err := m.UpdateIf(ctx, "system", zero, zero); err != nil {
		t.Fatalf("UpdateIf with location 0 in expected and next: %v, want no conflict", err)
	}
	if err := m.Update(ctx, "system", zero); err != nil {
		t.Fatal(err)
	}
	if rec.count("device.update") != before {
		t.Fatal("a save with location 0 and nothing else changed was audited as an edit")
	}
	next := zero
	next.Notes = "checked"
	if err := m.UpdateIf(ctx, "system", zero, next); err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notes != "checked" || got.LocationID != shed {
		t.Fatalf("after the write: notes %q, location %d; want the notes written and the device still in %d", got.Notes, got.LocationID, shed)
	}
	if e, _ := rec.last("device.update"); e.Detail != `{"changed":["notes"]}` {
		t.Fatalf("audit detail %s, want only the notes changed", e.Detail)
	}
}

// Why (#1341): moving a device is an edit the audit log must show with the names of both locations, as a person
// reads them, so the history says where it was and where it went even after a later rename or delete.
func TestMoveIsAuditedWithLocationNames(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	shed, err := m.CreateLocation(ctx, "admin", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.Create(ctx, "admin", model.Device{Name: "pump", Address: "172.31.13.20"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := read
	next.LocationID = shed
	if err := m.Update(ctx, "anna", next); err != nil {
		t.Fatal(err)
	}
	e, _ := rec.last("device.update")
	d := detailOf(t, e)
	if ch, _ := d["changed"].([]any); len(ch) != 1 || ch[0] != "location" || d["location_from"] != "Home base" || d["location_to"] != "Shed" {
		t.Fatalf("move audit detail %s, want changed [location] from Home base to Shed", e.Detail)
	}
	if got, _ := m.Get(ctx, id); got.LocationID != shed {
		t.Fatalf("device in %d after the move, want %d", got.LocationID, shed)
	}
}

// Why (#1342): the expected values decide what the device page calls wrong, so the log must say who changed which of
// them, without repeating the values; a refused value names its field for the form and writes nothing, and a save that
// changes nothing leaves no trace (#988).
func TestExpectedValuesAreValidatedAndAudited(t *testing.T) {
	m, _, rec := locInventory(t)
	ctx := context.Background()
	id, err := m.CreateLocation(ctx, "anna", "Shed")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateLocation(ctx, "anna", id, "Shed", model.LocationExpect{Broker: "mqtt.example ", Timezone: "1"}); err != nil {
		t.Fatal(err)
	}
	l, _ := m.GetLocation(ctx, id)
	if l.Expect.Broker != "mqtt.example" || l.Expect.Timezone != "+01:00" {
		t.Fatalf("stored %+v, want the cleaned values", l.Expect)
	}
	e, _ := rec.last("location.update")
	if e.Actor != "anna" || strings.Contains(e.Detail, "mqtt.example") || !strings.Contains(e.Detail, `"changed":["broker","timezone"]`) || strings.Contains(e.Detail, `"from"`) {
		t.Fatalf("audit %+v, want the two field names and no value", e)
	}
	n := rec.count("location.update")
	if err := m.UpdateLocation(ctx, "anna", id, "Shed", model.LocationExpect{Broker: "mqtt.example", Timezone: "+1"}); err != nil {
		t.Fatal(err)
	}
	if rec.count("location.update") != n {
		t.Error("a save that changed nothing was audited")
	}
	err = m.UpdateLocation(ctx, "anna", id, "Hut", model.LocationExpect{Ranges: []string{"lan"}})
	var fe *locexpect.FieldError
	if !errors.Is(err, inventory.ErrInvalid) || !errors.As(err, &fe) || fe.Field != locexpect.FieldRanges {
		t.Fatalf("a bad range: %v, want ErrInvalid naming the field", err)
	}
	if l, _ := m.GetLocation(ctx, id); l.Name != "Shed" || l.Expect.Broker != "mqtt.example" {
		t.Fatalf("the refused save wrote %+v", l)
	}
}
