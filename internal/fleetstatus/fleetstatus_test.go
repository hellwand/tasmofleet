package fleetstatus

import (
	"slices"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func online() Facts {
	return Facts{Production: true, State: model.HealthOnline, Since: now.Add(-time.Hour)}
}

func with(change func(*Facts)) Facts {
	f := online()
	change(&f)
	return f
}

// Why: these are the only rules for "ok, warning, critical" in TasmoFleet; the dashboard and /metrics both read them, so
// a change here changes what an alert fires on.
func TestDevice(t *testing.T) {
	off := func(ago time.Duration, change func(*Facts)) Facts {
		return with(func(f *Facts) {
			f.State, f.Since, f.Heard = model.HealthOffline, now.Add(-ago), true
			if change != nil {
				change(f)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		f       Facts
		level   Level
		reasons []Reason
	}{
		{"online with nothing to say", online(), OK, nil},
		{"offline for longer than the grace period", off(Grace+time.Second, nil), Critical, []Reason{Offline}},
		{"offline for exactly the grace period", off(Grace, nil), Critical, []Reason{Offline}},
		{"a restart takes seconds and must not raise an alarm", off(Grace-time.Second, nil), OK, nil},
		{"an update holds the device: it is silent on purpose", off(HeldGrace-time.Second, func(f *Facts) { f.Held = true }), OK, nil},
		{"a command to a device that is long gone excuses nothing", off(HeldGrace, func(f *Facts) { f.Held = true }), Critical, []Reason{Offline}},
		{"TasmoFleet restarted and the device was gone before: no five minutes of ok", off(time.Second, func(f *Facts) { f.Heard = false }), Critical, []Reason{Offline}},
		{"offline without a known start is not excused by the grace period", with(func(f *Facts) { f.State, f.Since, f.Heard = model.HealthOffline, time.Time{}, true }), Critical, []Reason{Offline}},
		{"never answered is unknown, not ok", with(func(f *Facts) { f.State = model.HealthUnknown }), Unknown, nil},
		{"stale values", with(func(f *Facts) { f.State = model.HealthStale }), Warning, []Reason{Stale}},
		{"stale while an update holds it", with(func(f *Facts) { f.State, f.Held = model.HealthStale, true }), OK, nil},
		{"a refused sign-in needs a person", with(func(f *Facts) { f.State = model.HealthAuthFailed }), Warning, []Reason{AuthFailed}},
		{"differs from its location", with(func(f *Facts) { f.LocationDiffers = true }), Warning, []Reason{LocationDiffers}},
		{"differs from a policy rule", with(func(f *Facts) { f.PolicyDiffers = true }), Warning, []Reason{PolicyDiffers}},
		{"a newer release makes the whole fleet outdated at once: no warning (#1768)", with(func(f *Facts) { f.Outdated = true }), OK, nil},
		{"failed backup", with(func(f *Facts) { f.BackupFailed = true }), Warning, []Reason{BackupFailed}},
		{"a warning does not hide that the device is offline", off(time.Hour, func(f *Facts) { f.PolicyDiffers = true }), Critical, []Reason{Offline, PolicyDiffers}},
		{"a warning is known also for a device that is silent since the start", with(func(f *Facts) { f.State, f.PolicyDiffers = model.HealthUnknown, true }), Warning, []Reason{PolicyDiffers}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Device(now, tc.f)
			if got.Level != tc.level || !slices.Equal(got.Reasons, tc.reasons) {
				t.Errorf("Device = %v %v, want %v %v", got.Level, got.Reasons, tc.level, tc.reasons)
			}
		})
	}
}

// Why: only production devices may degrade a location (#1335); a lab device that is off is counted, never an alarm.
func TestRollUp(t *testing.T) {
	offline := func(production bool) Facts {
		return with(func(f *Facts) { f.State, f.Since, f.Production = model.HealthOffline, now.Add(-time.Hour), production })
	}
	warn := with(func(f *Facts) { f.PolicyDiffers = true })
	outdated := with(func(f *Facts) { f.Outdated = true })
	both := with(func(f *Facts) { f.PolicyDiffers, f.BackupFailed, f.Outdated = true, true, true })
	by := func(rs ...Reason) (n [Reasons]int) {
		for _, r := range rs {
			n[r]++
		}
		return n
	}
	unknown := with(func(f *Facts) { f.State = model.HealthUnknown })
	labWarn := with(func(f *Facts) { f.PolicyDiffers, f.Outdated, f.Production = true, true, false })
	for _, tc := range []struct {
		name string
		in   []Facts
		want Group
	}{
		{"no device: nothing is known, so not ok", nil, Group{Level: Unknown}},
		{"all ok", []Facts{online(), online()}, Group{Level: OK, Production: 2, OK: 2}},
		{"the worst production device decides", []Facts{online(), warn, offline(true)}, Group{Level: Critical, Production: 3, OK: 1, Warning: 1, Critical: 1, By: by(PolicyDiffers, Offline)}},
		{"an update for every device leaves the location ok", []Facts{outdated, outdated}, Group{Level: OK, Production: 2, OK: 2, Outdated: 2}},
		{"a device with two reasons is one device", []Facts{both, warn}, Group{Level: Warning, Production: 2, Warning: 2, Outdated: 1, By: by(PolicyDiffers, PolicyDiffers, BackupFailed)}},
		{"lab offline is counted, not raised", []Facts{online(), offline(false)}, Group{Level: OK, Production: 1, OK: 1, Other: 1, OtherOffline: 1}},
		{"lab warning is not raised", []Facts{online(), labWarn}, Group{Level: OK, Production: 1, OK: 1, Other: 1}},
		{"only lab devices: nothing here counts as production", []Facts{offline(false)}, Group{Level: Unknown, Other: 1, OtherOffline: 1}},
		{"one unknown device beside good ones is not a green light", []Facts{online(), unknown}, Group{Level: Unknown, Production: 2, OK: 1, Unknown: 1}},
		{"a warning outranks unknown", []Facts{unknown, warn}, Group{Level: Warning, Production: 2, Warning: 1, Unknown: 1, By: by(PolicyDiffers)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g Group
			for _, f := range tc.in {
				g.Add(Device(now, f))
			}
			if g != tc.want {
				t.Errorf("Group = %+v, want %+v", g, tc.want)
			}
		})
	}
}

// Why: the top status is the worst location. An empty location (just added) has no device to judge and must not turn
// the whole fleet to "unknown".
func TestTop(t *testing.T) {
	ok, crit, empty := Group{Level: OK, Production: 1, OK: 1}, Group{Level: Critical, Production: 1, Critical: 1}, Group{}
	for _, tc := range []struct {
		name string
		in   []Group
		want Level
	}{
		{"none", nil, Unknown},
		{"worst wins", []Group{ok, crit}, Critical},
		{"an empty location does not count", []Group{ok, empty}, OK},
		{"only empty locations", []Group{empty}, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Top(tc.in); got != tc.want {
				t.Errorf("Top = %v, want %v", got, tc.want)
			}
		})
	}
}
