package store

import (
	"errors"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1341): the database is the one authority over which locations exist and which are in use, so no writer (an
// edit, a bulk move, a later API) can put a device in a location that is gone or delete a location that still holds
// devices, even when two requests race. Each refusal must reach the caller as its own typed error, through every
// writer that can hit it, so the pages can tell the person what happened instead of answering with a 500. The
// SQLite text of the refusal is the store's business alone.
func TestLocationTriggersReturnTypedErrors(t *testing.T) {
	s, _, _ := newStore(t)
	garage, err := s.CreateLocation(ctx, "Garage")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteLocation(ctx, model.HomeLocation); !errors.Is(err, ErrHomeLocation) {
		t.Errorf("delete the home base: %v, want ErrHomeLocation", err)
	}
	if _, err := s.CreateDevice(ctx, model.Device{Name: "lost", Address: "10.0.0.1", LocationID: 999}); !errors.Is(err, ErrUnknownLocation) {
		t.Errorf("create a device in location 999: %v, want ErrUnknownLocation", err)
	}
	id, err := s.CreateDevice(ctx, model.Device{Name: "lamp", Address: "10.0.0.2", LocationID: garage})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLocation(ctx, garage); !errors.Is(err, ErrLocationInUse) {
		t.Errorf("delete a location that holds a device: %v, want ErrLocationInUse", err)
	}
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	d.LocationID = 999
	if err := s.UpdateDevice(ctx, d); !errors.Is(err, ErrUnknownLocation) {
		t.Errorf("move a device to location 999: %v, want ErrUnknownLocation", err)
	}
	if got, _ := s.GetDevice(ctx, id); got.LocationID != garage {
		t.Fatalf("after the refused move the device is in %d, want %d (nothing written)", got.LocationID, garage)
	}
	if err := s.DeleteLocation(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete an unknown location: %v, want ErrNotFound", err)
	}
	// Once the device has moved out, the location can go.
	d.LocationID = model.HomeLocation
	if err := s.UpdateDevice(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLocation(ctx, garage); err != nil {
		t.Fatalf("delete an empty location: %v", err)
	}
	if _, err := s.GetLocation(ctx, garage); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted location still there: %v", err)
	}
}

// Why (#1341, #498): audit entries name a location by its id ("location:3"). If a new location got the id of a
// deleted one, the history of the old place would read as the history of the new one.
func TestDeletedLocationIDIsNeverReused(t *testing.T) {
	s, _, _ := newStore(t)
	first, err := s.CreateLocation(ctx, "Shed")
	if err != nil {
		t.Fatal(err)
	}
	if first == model.HomeLocation {
		t.Fatalf("a new location got the home base's id %d", first)
	}
	if err := s.DeleteLocation(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateLocation(ctx, "Shed")
	if err != nil {
		t.Fatal(err)
	}
	if second <= first {
		t.Fatalf("after deleting location %d the next one got id %d; ids must never be reused", first, second)
	}
}

// Why (#1341): two locations whose names differ only in case ("Garage", "garage") would look the same in the
// filter and the Move menu. The schema refuses the second as a conflict, so no writer can store it.
func TestDuplicateLocationNameIgnoringCase(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.CreateLocation(ctx, "Garage")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLocation(ctx, "GARAGE"); !errors.Is(err, ErrConflict) {
		t.Errorf("create 'GARAGE' next to 'Garage': %v, want ErrConflict", err)
	}
	if err := s.UpdateLocation(ctx, model.HomeLocation, "garage", model.LocationExpect{}); !errors.Is(err, ErrConflict) {
		t.Errorf("rename the home base to 'garage': %v, want ErrConflict", err)
	}
	// Renaming a location to another spelling of its own name is not a conflict.
	if err := s.UpdateLocation(ctx, id, "GARAGE", model.LocationExpect{}); err != nil {
		t.Fatalf("rename 'Garage' to 'GARAGE': %v", err)
	}
	if l, _ := s.GetLocation(ctx, id); l.Name != "GARAGE" {
		t.Fatalf("after the rename the name is %q", l.Name)
	}
	if err := s.UpdateLocation(ctx, 999, "Nowhere", model.LocationExpect{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("rename an unknown location: %v, want ErrNotFound", err)
	}
}

// Why (#1341): the management page and the Move menu list the home base first (where every new device lands),
// then the rest by name as a person sorts them (case does not matter), and each with how many devices are in it,
// which decides whether it can be deleted.
func TestListLocationsHomeFirstThenNameWithCounts(t *testing.T) {
	s, _, _ := newStore(t)
	ids := map[string]model.LocationID{}
	for _, n := range []string{"cellar", "Österreich", "Attic", "ägypten", "Basement"} {
		id, err := s.CreateLocation(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		ids[n] = id
	}
	if err := s.UpdateLocation(ctx, model.HomeLocation, "Zuhause", model.LocationExpect{}); err != nil {
		t.Fatal(err)
	}
	for i, loc := range []model.LocationID{ids["cellar"], ids["cellar"], model.HomeLocation} {
		if _, err := s.CreateDevice(ctx, model.Device{Name: "d", Address: "10.0.3." + string(rune('1'+i)), LocationID: loc}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	counts := map[string]int{}
	for _, l := range got {
		names = append(names, l.Name)
		counts[l.Name] = l.Devices
	}
	// Case is ignored beyond ASCII too: SQLite's NOCASE would put "Österreich" before "ägypten".
	want := []string{"Zuhause", "Attic", "Basement", "cellar", "ägypten", "Österreich"}
	if len(names) != len(want) {
		t.Fatalf("list = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("list = %v, want %v (home base first, then by name ignoring case)", names, want)
		}
	}
	if counts["Zuhause"] != 1 || counts["cellar"] != 2 || counts["Attic"] != 0 {
		t.Fatalf("device counts = %v, want Zuhause 1, cellar 2, Attic 0", counts)
	}
	one, err := s.GetLocation(ctx, ids["cellar"])
	if err != nil || one.Devices != 2 || one.Home {
		t.Fatalf("GetLocation(cellar) = %+v, %v; want 2 devices, not home", one, err)
	}
}

// Why (#1341): a device written by a caller that does not know the location (a zero LocationID: a stale struct, a
// writer from before locations, the restore and probe paths) must stay where the admin put it. Moving it to the
// home base, or failing the write, would undo the admin's placement on every unrelated save.
func TestUpdateDeviceZeroLocationKeepsStored(t *testing.T) {
	s, _, _ := newStore(t)
	garage, err := s.CreateLocation(ctx, "Garage")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateDevice(ctx, model.Device{Name: "lamp", Address: "10.0.0.2", LocationID: garage})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	d.LocationID, d.Name = 0, "renamed"
	if err := s.UpdateDevice(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetDevice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "renamed" || got.LocationID != garage {
		t.Fatalf("after an update with location 0: name %q, location %d; want 'renamed' in %d", got.Name, got.LocationID, garage)
	}
	// A new device without a location starts in the home base.
	plain, err := s.CreateDevice(ctx, model.Device{Name: "plain", Address: "10.0.0.3"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDevice(ctx, plain); got.LocationID != model.HomeLocation {
		t.Fatalf("a new device without a location is in %d, want the home base", got.LocationID)
	}
}
