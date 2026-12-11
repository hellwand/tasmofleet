package inventory_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1335): a new device, from the Add page, a scan or the import, is a production device unless an admin says
// otherwise; none of those writers knows the environment, so the inventory must give it production.
func TestNewDeviceIsProduction(t *testing.T) {
	m, _, _ := realInventory(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "t", model.Device{Name: "lamp", Address: "172.31.13.10"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(ctx, id); got.Environment != model.EnvProduction {
		t.Fatalf("new device environment %q, want production", got.Environment)
	}
}

// Why (#1335): discovery finds a device again on every scan and learns what it reports (here its MQTT topic). The
// environment is the admin's mark, not something the device reports, so a rediscovery must never put a lab device
// back into production.
func TestUpsertKeepsLabOnRediscovery(t *testing.T) {
	m, _, _ := realInventory(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "t", model.Device{Name: "bench", Address: "172.31.13.10", MAC: "aa:bb:cc:dd:ee:01"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := read
	next.Environment = model.EnvLab
	if err := m.UpdateIf(ctx, "admin", read, next); err != nil {
		t.Fatal(err)
	}

	got, created, err := m.Upsert(ctx, "discovery", model.Device{Name: "bench", Address: "172.31.13.10", MAC: "aa:bb:cc:dd:ee:01", Topic: "bench-plug"})
	if err != nil || created || got != id {
		t.Fatalf("upsert = %d, created %v, %v; want the existing device %d", got, created, err, id)
	}
	d, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Topic != "bench-plug" {
		t.Fatalf("the rediscovery was not applied: topic %q", d.Topic)
	}
	if d.Environment != model.EnvLab {
		t.Fatalf("rediscovery changed the environment to %q, want lab", d.Environment)
	}
}

// Why (#1335): changing only the environment is a real edit. It must be stored (the no-op rule of #988 must not
// swallow it) and audited, so the audit log says who moved a device out of production.
func TestEditOfOnlyTheEnvironmentIsSavedAndAudited(t *testing.T) {
	m, _, rec := realInventory(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "t", model.Device{Name: "lamp", Address: "172.31.13.10"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := read
	next.Environment = model.EnvLab
	if err := m.UpdateIf(ctx, "admin", read, next); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(ctx, id); got.Environment != model.EnvLab {
		t.Fatalf("stored environment %q, want lab", got.Environment)
	}
	e, ok := rec.last("device.update")
	if !ok || e.Detail != `{"changed":["environment"]}` {
		t.Fatalf("audit row %+v (found %v), want changed [environment]", e, ok)
	}
}

// Why (#1335): only the three environments exist; a forged post or a buggy caller with any other value must save
// nothing at all (no half-written record, no audit of a change), and say which field is wrong.
func TestUnknownEnvironmentSavesNothing(t *testing.T) {
	m, _, rec := realInventory(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "t", model.Device{Name: "lamp", Address: "172.31.13.10"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := read
	next.Notes, next.Environment = "typed", "staging"
	err = m.UpdateIf(ctx, "admin", read, next)
	if !errors.Is(err, inventory.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if got := err.Error(); got != inventory.ErrInvalid.Error()+`: environment "staging"` {
		t.Fatalf("error %q does not name the environment", got)
	}
	if got, _ := m.Get(ctx, id); got.Environment != model.EnvProduction || got.Notes != "" {
		t.Fatalf("the refused save changed the record: %+v", got)
	}
	if e, ok := rec.last("device.update"); ok && e.Result == "ok" {
		t.Fatalf("a refused save was audited as a change: %+v", e)
	}
	if _, err := m.Create(ctx, "t", model.Device{Name: "other", Address: "172.31.13.11", Environment: "staging"}); !errors.Is(err, inventory.ErrInvalid) {
		t.Fatalf("create with environment staging: err = %v, want ErrInvalid", err)
	}
}
