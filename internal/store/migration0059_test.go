package store

import (
	"reflect"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1342): the locations an admin made in 0.61.0 must survive the upgrade and expect nothing until somebody says
// so; a location that expected something nobody typed would show differences on every device in it.
func TestMigration0059ExpectsNothing(t *testing.T) {
	s := migrateSeeded(t, "0059", `INSERT INTO locations (id, name, home, created_at, updated_at) VALUES (4, 'Workshop', 0, 1, 1)`)
	l, err := s.GetLocation(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	if l.Name != "Workshop" || !l.Expect.Empty() {
		t.Fatalf("after the upgrade: %+v, want Workshop without expected values", l)
	}
	want := model.LocationExpect{
		Broker: "mqtt.example", Aliases: []string{"10.0.0.2"}, Ranges: []string{"10.0.0.0/24"}, GroupTopics: []string{"workshop"},
		Timezone: "99", Latitude: "52.52", Longitude: "13.4", NTP: []string{"10.0.0.1"}, OTABase: "http://fw.example/",
	}
	if err := s.UpdateLocation(ctx, 4, "Workshop", want); err != nil {
		t.Fatal(err)
	}
	if l, _ = s.GetLocation(ctx, 4); !reflect.DeepEqual(l.Expect, want) {
		t.Fatalf("stored %+v\nwant   %+v", l.Expect, want)
	}
	locs, err := s.ListLocations(ctx)
	if err != nil || len(locs) != 2 || !locs[0].Expect.Empty() || !reflect.DeepEqual(locs[1].Expect, want) {
		t.Fatalf("the list: %+v, %v; want the values on Workshop alone", locs, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE locations SET expected = 'x' WHERE id = 4`); err == nil {
		t.Error("the schema accepted expected values that are no JSON")
	}
}
