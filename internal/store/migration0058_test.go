package store

import (
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1341): locations arrive with 0.61.0 and every device must be in exactly one. A device an admin already has
// is in no location before the upgrade; after it, it must be in the home base, which the migration creates. A
// device left without a location, or a home base that is missing or not marked as home, would drop out of the
// location list, the filter and the counts that the later stages build on.
func TestMigration0058PutsEveryDeviceInHomeBase(t *testing.T) {
	s := migrateSeeded(t, "0058",
		`INSERT INTO devices (id, name, address, mac, created_at, updated_at) VALUES (3, 'garage', '10.0.0.3', 'aa:bb:cc:00:00:03', 1, 1)`,
		`INSERT INTO devices (id, name, address, mac, created_at, updated_at) VALUES (9, 'porch', '10.0.0.9', 'aa:bb:cc:00:00:09', 1, 1)`)

	for _, id := range []model.DeviceID{3, 9} {
		d, err := s.GetDevice(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.LocationID != model.HomeLocation {
			t.Errorf("device %d after the upgrade: location %d, want the home base %d", id, d.LocationID, model.HomeLocation)
		}
	}
	locs, err := s.ListLocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 1 {
		t.Fatalf("locations after the upgrade = %+v, want only the home base", locs)
	}
	if l := locs[0]; l.ID != model.HomeLocation || l.Name != "Home base" || !l.Home || l.Devices != 2 || l.CreatedAt.IsZero() {
		t.Fatalf("home base after the upgrade = %+v, want id 1, 'Home base', home, 2 devices, a creation time", l)
	}
	// A second home base is refused by the schema: exactly one location is the home.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO locations (name, home, created_at, updated_at) VALUES ('Other', 1, 1, 1)`); err == nil {
		t.Error("the schema accepted a second home base")
	}
}
