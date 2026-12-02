package inventory_test

import (
	"context"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// answersMAC is a Verifier that finds every address to hold one MAC.
type answersMAC string

func (a answersMAC) VerifyMAC(context.Context, string, int) (string, error) { return string(a), nil }

// Why (#1404): every way the inventory moves a device to another address (Update, UpdateIf, which carries the Edit form's
// save and the Discovery address change, and the upsert of an import or of a discovery claim) ends in one store write. The
// network facts read at the old address must be unknown after each of them, or the header compares the new address with
// the old reading. The reset lives in the store; this test pins that no inventory path writes the stamp back from the
// stale copy of the record it holds.
func TestEveryAddressChangeOfTheInventoryMakesTheNetworkFactsUnknown(t *testing.T) {
	const mac = "aa:bb:cc:00:00:01"
	for _, tc := range []struct {
		name string
		move func(ctx context.Context, m *inventory.Manager, read model.Device) error
	}{
		{"Update", func(ctx context.Context, m *inventory.Manager, read model.Device) error {
			read.Address = "172.31.13.20"
			return m.Update(ctx, "admin", read)
		}},
		{"UpdateIf", func(ctx context.Context, m *inventory.Manager, read model.Device) error {
			next := read
			next.Address = "172.31.13.20"
			return m.UpdateIf(ctx, "admin", read, next)
		}},
		{"UpdateIf, port only", func(ctx context.Context, m *inventory.Manager, read model.Device) error {
			next := read
			next.Port = 8080
			return m.UpdateIf(ctx, "admin", read, next)
		}},
		{"UpsertExisting, a Discovery address change", func(ctx context.Context, m *inventory.Manager, read model.Device) error {
			_, _, err := m.UpsertExisting(ctx, "discovery", read.ID, model.Device{Name: read.Name, MAC: mac, Address: "172.31.13.20", Port: read.Port})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			m, err := inventory.New(inventory.Options{Store: st, Audit: &rowLog{}, Verifier: answersMAC(mac),
				Networks: []netip.Prefix{netip.MustParsePrefix("172.31.13.0/24")}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			id, err := m.Create(ctx, "t", model.Device{Name: "lamp", Address: "172.31.13.10", Port: 80, MAC: mac})
			if err != nil {
				t.Fatal(err)
			}
			guard := store.ProbeGuard{Address: "172.31.13.10", Port: 80, MAC: mac}
			if err := st.UpdateProbe(ctx, id, guard, store.ProbeResult{SetNet: true, Net: model.NetFacts{IP: "172.31.13.10", SSID: "IoT", ReadAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}}); err != nil {
				t.Fatal(err)
			}
			read, err := m.Get(ctx, id)
			if err != nil || read.Net.ReadAt.IsZero() {
				t.Fatalf("setup: facts not stored (%v): %+v", err, read.Net)
			}
			if err := tc.move(ctx, m, read); err != nil {
				t.Fatal(err)
			}
			got, err := m.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got.Address == read.Address && got.Port == read.Port {
				t.Fatalf("setup: the target did not change: %+v", got)
			}
			if !got.Net.ReadAt.IsZero() {
				t.Errorf("net_at = %v after the move, want zero (unknown until read at the new address)", got.Net.ReadAt)
			}
		})
	}
}
