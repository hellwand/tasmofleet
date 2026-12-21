package web

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/fleetstatus"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

type fakeFleetStatus struct {
	locs []LocationStatus
	devs map[model.DeviceID]fleetstatus.Status
	err  error
}

func (f fakeFleetStatus) Locations(context.Context, []model.Device, map[model.DeviceID]int) ([]LocationStatus, error) {
	return f.locs, f.err
}

func (f fakeFleetStatus) Devices(context.Context, []model.Device, []model.Location, map[model.DeviceID]int) (map[model.DeviceID]fleetstatus.Status, error) {
	return f.devs, f.err
}

// Why: the tile is read at a glance, so its word and tone must be the location's level, and the counters must say why.
func TestLocationTile(t *testing.T) {
	by := func(n ...int) (r [fleetstatus.Reasons]int) { // in the order of the reasons
		copy(r[:], n)
		return r
	}
	for _, tc := range []struct {
		name        string
		g           fleetstatus.Group
		tone        ui.Tone
		value, hint string
	}{
		{"ok", fleetstatus.Group{Level: fleetstatus.OK, Production: 14, OK: 14}, ui.ToneOK, "OK", "14 production devices"},
		{"updates are no warning (#1768)", fleetstatus.Group{Level: fleetstatus.OK, Production: 7, OK: 7, Outdated: 7}, ui.ToneOK, "OK", "7 production devices · 7 updates available"},
		{"critical says how many, then the reasons", fleetstatus.Group{Level: fleetstatus.Critical, Production: 14, OK: 10, Critical: 1, Warning: 3, Outdated: 1, Other: 3, OtherOffline: 2, By: by(1, 0, 0, 1, 2, 1)},
			ui.ToneDanger, "Critical", "1 of 14 production devices offline · 1 differs from the location · 2 differ from policy · 1 backup failed · 1 update available · 2 development or lab offline"},
		{"warning", fleetstatus.Group{Level: fleetstatus.Warning, Production: 3, Warning: 2, Unknown: 1, By: by(0, 1, 1)}, ui.ToneWarn, "Warning", "1 refused the login · 1 stale · 1 unknown"},
		{"unknown", fleetstatus.Group{Level: fleetstatus.Unknown, Production: 1, Unknown: 1}, ui.ToneNeutral, "Unknown", "1 unknown"},
		{"no device has no verdict", fleetstatus.Group{}, ui.ToneNeutral, "–", "No devices"},
		{"lab only has no verdict", fleetstatus.Group{Other: 1, OtherOffline: 1}, ui.ToneNeutral, "–", "1 development or lab device · 1 development or lab offline"},
		{"ok with a lab device off", fleetstatus.Group{Level: fleetstatus.OK, Production: 1, OK: 1, Other: 1, OtherOffline: 1}, ui.ToneOK, "OK", "1 production device · 1 development or lab offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := locationTile("/tf", LocationStatus{Location: model.Location{ID: 7, Name: "Cabin"}, Status: tc.g})
			want := ui.StatTileData{Tone: tc.tone, Label: "Cabin", Value: tc.value, Hint: tc.hint, Href: "/tf/devices?location=7"}
			if tc.g.Critical+tc.g.Warning > 0 {
				want.Href += "&chip=raised" // the devices the tile counts, so the number can be checked
			}
			if got != want {
				t.Errorf("tile = %+v, want %+v", got, want)
			}
		})
	}
}

// Why: with one location the tiles would repeat the row above them, and a status that cannot be read must not take the
// dashboard down with it.
func TestDashboardLocationTiles(t *testing.T) {
	home := LocationStatus{Location: model.Location{ID: 1, Name: "Home base"}}
	cabin := LocationStatus{Location: model.Location{ID: 7, Name: "Cabin"}, Status: fleetstatus.Group{Level: fleetstatus.Critical, Production: 1, Critical: 1}}
	for _, tc := range []struct {
		name string
		s    FleetStatus
		want bool

		simple bool
	}{
		{"two locations", fakeFleetStatus{locs: []LocationStatus{home, cabin}}, true, false},
		{"Simple mode leaves locations out", fakeFleetStatus{locs: []LocationStatus{home, cabin}}, false, true},
		{"one location", fakeFleetStatus{locs: []LocationStatus{home}}, false, false},
		{"not readable", fakeFleetStatus{err: errors.New("disk")}, false, false},
		{"no service", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupWith(t, func(d *Deps) { d.FleetStatus = tc.s; d.SimpleMode = func() bool { return tc.simple } })
			res, body := e.do(t, "GET", "/", "operator", nil)
			if res.StatusCode != 200 {
				t.Fatalf("status %d", res.StatusCode)
			}
			if got := strings.Contains(body, `href="/tf/devices?location=7&amp;chip=raised"`) && strings.Contains(body, "dash-locs"); got != tc.want {
				t.Errorf("location tiles drawn: %v, want %v", got, tc.want)
			}
			// an offline device turns critical by time alone: an open page must ask again
			if got := strings.Contains(body, "sse:resync, every 60s"); got != tc.want {
				t.Errorf("the page reloads by time: %v, want %v", got, tc.want)
			}
		})
	}
}

// Why (#1768): the tile said "7 devices with warnings" and the list gave no way to find them. The filter the tile links to
// shows exactly the devices it counts, and each says its reason; without the filter no chip is added to the row.
func TestDeviceListShowsWhatTheLocationTileCounts(t *testing.T) {
	warn := func(production bool, r fleetstatus.Reason) fleetstatus.Status {
		return fleetstatus.Status{Production: production, Level: fleetstatus.Warning, Reasons: []fleetstatus.Reason{r}}
	}
	fs := fakeFleetStatus{devs: map[model.DeviceID]fleetstatus.Status{1: warn(true, fleetstatus.BackupFailed), 2: warn(false, fleetstatus.LocationDiffers), 3: {Production: true, Level: fleetstatus.OK, Outdated: true}}}
	simple := false
	e := setupWith(t, func(d *Deps) { d.FleetStatus = fs; d.SimpleMode = func() bool { return simple } })
	for id, n := range map[model.DeviceID]string{1: "Fan", 2: "Bench", 3: "Lamp"} {
		e.inv.devs[id] = model.Device{ID: id, Name: n, Address: "10.0.0.1", LocationID: 1}
	}
	_, all := e.do(t, "GET", "/devices", "operator", nil)
	for _, w := range []string{"Backup failed", "Off location", ">Lamp<"} {
		if !strings.Contains(all, w) {
			t.Errorf("the list lacks %q", w)
		}
	}
	if strings.Contains(all, "Critical or warning") {
		t.Error("the filter of the tile is offered although it is not on")
	}
	_, raised := e.do(t, "GET", "/devices?chip=raised", "operator", nil)
	if !strings.Contains(raised, ">Fan<") || strings.Contains(raised, ">Bench<") || strings.Contains(raised, ">Lamp<") || !strings.Contains(raised, "Critical or warning") {
		t.Errorf("the filter shows other devices than the tile counts:\n%s", between(raised, `<tbody`, `</tbody>`))
	}
	simple = true
	if _, body := e.do(t, "GET", "/devices", "operator", nil); strings.Contains(body, "Off location") {
		t.Error("Simple mode has no locations, but a badge about one")
	}
	simple, fs.err = false, errors.New("disk")
	e = setupWith(t, func(d *Deps) { d.FleetStatus = fs })
	if res, _ := e.do(t, "GET", "/devices", "operator", nil); res.StatusCode != 200 {
		t.Errorf("the list fails with the status: %d", res.StatusCode)
	}
	if res, _ := e.do(t, "GET", "/devices?chip=raised", "operator", nil); res.StatusCode == 200 {
		t.Error("a status that cannot be read shows an empty list, as if all were well")
	}
	fs.err = nil
	e = setupWith(t, func(d *Deps) { d.FleetStatus = fs; d.Policy = &policyReadFails{err: errors.New("disk")} })
	if res, _ := e.do(t, "GET", "/devices?chip=raised", "operator", nil); res.StatusCode == 200 {
		t.Error("without the policy report a device off policy is missing from the filter, and nothing says so")
	}
}
