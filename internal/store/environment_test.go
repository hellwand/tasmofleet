package store

import (
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1335): the environment marker arrives with 0.60.0, and every device an admin already has is a production
// device until they say otherwise (the maintainer's decision). A device that read as development, lab or as no
// environment at all after the upgrade would drop out of what production means (the status of #1343). The schema
// itself refuses any fourth value, so no writer can store one the pages cannot show.
func TestMigration0057GivesEveryExistingDeviceProduction(t *testing.T) {
	s := migrateSeeded(t, "0057",
		`INSERT INTO devices (id, name, address, mac, created_at, updated_at) VALUES (3, 'garage', '10.0.0.3', 'aa:bb:cc:00:00:03', 1, 1)`)

	d, err := s.GetDevice(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if d.Environment != model.EnvProduction {
		t.Fatalf("existing device after the upgrade: environment %q, want production", d.Environment)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE devices SET environment = 'staging' WHERE id = 3`); err == nil {
		t.Error("the schema accepted environment 'staging'; only production, development and lab exist")
	}
}

// Why (#1335): what the admin picks on the Edit page must be what every later read shows, for all three values
// and through both writers (a new device and an edit). A store that dropped the value on read or write would put a
// lab device back into production on the next save.
func TestEnvironmentRoundTripsThroughCreateAndUpdate(t *testing.T) {
	s, _, _ := newStore(t)
	want := map[model.DeviceID]model.Environment{} // what each device was last written with
	for i, env := range model.Environments() {
		id, err := s.CreateDevice(ctx, model.Device{Name: "dev", Address: "10.0.1." + string(rune('1'+i)), Environment: env})
		if err != nil {
			t.Fatal(err)
		}
		want[id] = env
		if got, _ := s.GetDevice(ctx, id); got.Environment != env {
			t.Fatalf("created with %q, read back %q", env, got.Environment)
		}
	}
	id, err := s.CreateDevice(ctx, model.Device{Name: "plain", Address: "10.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDevice(ctx, id); got.Environment != model.EnvProduction {
		t.Fatalf("a new device without an environment reads %q, want production (the column default)", got.Environment)
	}
	for _, env := range []model.Environment{model.EnvLab, model.EnvDevelopment, model.EnvProduction} {
		want[id] = env
		d, err := s.GetDevice(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		d.Environment = env
		if err := s.UpdateDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetDevice(ctx, id); got.Environment != env {
			t.Fatalf("updated to %q, read back %q", env, got.Environment)
		}
	}
	list, err := s.ListDevices(ctx)
	if err != nil || len(list) != len(want) {
		t.Fatalf("list of %d devices, %v; want %d", len(list), err, len(want))
	}
	for _, d := range list {
		if d.Environment != want[d.ID] {
			t.Errorf("listed device %d has environment %q, want %q", d.ID, d.Environment, want[d.ID])
		}
	}
}

// Why (#1335): an inventory write that hands over a device it did not read (an empty environment) must fail loud,
// not quietly put a lab device back into production. Only a new row takes production for an empty value.
func TestUpdateWithoutEnvironmentIsRefused(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.CreateDevice(ctx, model.Device{Name: "bench", Address: "10.0.3.1", Environment: model.EnvLab})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateDevice(ctx, model.Device{ID: id, Name: "bench", Address: "10.0.3.1"}); err == nil {
		t.Fatal("UpdateDevice stored a device without an environment")
	}
	if got, _ := s.GetDevice(ctx, id); got.Environment != model.EnvLab {
		t.Fatalf("the refused write changed the environment to %q", got.Environment)
	}
}
