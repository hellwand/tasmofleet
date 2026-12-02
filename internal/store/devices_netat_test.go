package store

import (
	"errors"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1404): the network facts (IP, gateway, Wi-Fi) are what the device reported at the address it had when they were
// read. net_at is the one stamp that says "known at the stored address": the header compares the reported IP with the
// stored address only when it is set (#1333), and the background reader re-reads only devices where it is zero. An edit
// that moves the device to another address or port must make the facts unknown until they are read again; an edit that
// leaves the target alone must not, or every rename would cost a read and flash the note away. The third case sits in the
// same test so that an implementation that always resets cannot pass.
func TestAnAddressChangeMakesTheNetworkFactsUnknown(t *testing.T) {
	for _, c := range []struct {
		name     string
		edit     func(*model.Device)
		wantKept bool
	}{
		{"a new address", func(d *model.Device) { d.Address = "192.0.2.77" }, false},
		{"only a new port", func(d *model.Device) { d.Port = 8080 }, false},
		{"name, notes and tags", func(d *model.Device) { d.Name, d.Notes, d.Tags = "renamed", "a note", []string{"x"} }, true},
		{"the same address and port written again", func(d *model.Device) { d.Address, d.Port = "192.0.2.10", 80 }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, _ := newStore(t)
			id, err := s.CreateDevice(ctx, model.Device{Name: "plug", Address: "192.0.2.10", Port: 80, MAC: "aa:bb:cc:00:00:01"})
			if err != nil {
				t.Fatal(err)
			}
			guard := ProbeGuard{Address: "192.0.2.10", Port: 80, MAC: "aa:bb:cc:00:00:01"}
			if err := s.UpdateProbe(ctx, id, guard, ProbeResult{SetNet: true, Net: netFacts("IoT")}); err != nil {
				t.Fatal(err)
			}
			d, err := s.GetDevice(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			stamp := d.Net.ReadAt
			if stamp.IsZero() {
				t.Fatal("setup: the probe stored no read time")
			}
			c.edit(&d)
			if err := s.UpdateDevice(ctx, d); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetDevice(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if c.wantKept && !got.Net.ReadAt.Equal(stamp) {
				t.Errorf("net_at = %v, want it kept at %v", got.Net.ReadAt, stamp)
			}
			if !c.wantKept && !got.Net.ReadAt.IsZero() {
				t.Errorf("net_at = %v after the target changed, want zero (unknown)", got.Net.ReadAt)
			}
			// The values stay: hostname and SSID do not depend on the address and other screens use them.
			if got.Net.SSID != "IoT" || got.Net.Hostname != "plug-1" {
				t.Errorf("the edit wiped the facts themselves: %+v", got.Net)
			}
		})
	}
}

// Why (#1404): after the reset the next read must be able to set the stamp again, and a read that was in flight
// from before the edit (guard names the old address) must not bring the old facts back with a new stamp.
func TestFactsReadAfterAnAddressChangeCountAtTheNewAddressOnly(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.CreateDevice(ctx, model.Device{Name: "plug", Address: "192.0.2.10", Port: 80, MAC: "aa:bb:cc:00:00:01"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateProbe(ctx, id, ProbeGuard{Address: "192.0.2.10", Port: 80, MAC: "aa:bb:cc:00:00:01"}, ProbeResult{SetNet: true, Net: netFacts("old")}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetDevice(ctx, id)
	d.Address = "192.0.2.77"
	if err := s.UpdateDevice(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDevice(ctx, id); !got.Net.ReadAt.IsZero() {
		t.Fatalf("net_at = %v right after the move, want zero until a read at the new address", got.Net.ReadAt)
	}
	if err := s.UpdateNet(ctx, id, ProbeGuard{Address: "192.0.2.10", Port: 80, MAC: "aa:bb:cc:00:00:01"}, netFacts("old")); !errors.Is(err, ErrConflict) {
		t.Fatalf("a read made at the old address was stored: %v", err)
	}
	nf := netFacts("new")
	nf.ReadAt = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if err := s.UpdateNet(ctx, id, ProbeGuard{Address: "192.0.2.77", Port: 80, MAC: "aa:bb:cc:00:00:01"}, nf); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDevice(ctx, id); got.Net.SSID != "new" || !got.Net.ReadAt.Equal(nf.ReadAt) {
		t.Fatalf("the read at the new address was not stored: %+v", got.Net)
	}
}

// Why (#1404): Replace device moves the entry to other hardware and another address in one statement of its own
// (SwapHardware, not UpdateDevice). The facts in the entry are those of the old board, so they must become unknown too.
func TestReplacingTheHardwareMakesTheNetworkFactsUnknown(t *testing.T) {
	s, id, _ := replaceFixture(t)
	guard := ProbeGuard{Address: "10.0.0.1", Port: 80, MAC: "aa:bb:cc:00:00:01"}
	if err := s.UpdateProbe(ctx, id, guard, ProbeResult{SetNet: true, Net: netFacts("IoT")}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetDevice(ctx, id); d.Net.ReadAt.IsZero() {
		t.Fatal("setup: no facts stored")
	}
	if _, err := s.SwapHardware(ctx, id, HardwareSwap{ExpectMACs: []string{"aa:bb:cc:00:00:01"}, MAC: "aa:bb:cc:00:00:11", Address: "10.0.0.7", Port: 80,
		Identity: model.Identity{Family: model.ChipESP32, Version: "15.1.0"}}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetDevice(ctx, id); !d.Net.ReadAt.IsZero() {
		t.Errorf("net_at = %v after the hardware was replaced, want zero", d.Net.ReadAt)
	}
}
