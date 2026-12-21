package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fleetstatus"
	"github.com/hellwand/tasmofleet/internal/model"
)

type statusFake struct {
	locs     []model.Location
	attempts map[model.DeviceID][]model.BackupAttempt
	jobs     []model.Job
	backups  map[model.DeviceID][]model.Backup
	doc      string
	opened   int
}

func (f *statusFake) ListLocations(context.Context) ([]model.Location, error) { return f.locs, nil }
func (f *statusFake) ListBackupAttempts(_ context.Context, id model.DeviceID, _ int) ([]model.BackupAttempt, error) {
	return f.attempts[id], nil
}
func (f *statusFake) ActiveJobs(context.Context) ([]model.Job, error) { return f.jobs, nil }

// statusBackups is the part of the backup service the status reads.
type statusBackups struct {
	backup.Service
	f *statusFake
}

func (b statusBackups) List(_ context.Context, id model.DeviceID) ([]model.Backup, error) {
	return b.f.backups[id], nil
}
func (b statusBackups) Open(context.Context, model.BackupID) ([]byte, model.Backup, error) {
	b.f.opened++
	return []byte(b.f.doc), model.Backup{}, nil
}

// Why: the rules are tested in internal/fleetstatus. Here it matters that each fact of a device reaches them, in the
// right location, and that what is not known (a value not read, a job that waits) raises nothing.
func TestFleetStatusCollectsFacts(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	seen := model.Identity{Version: "16.1.0", Family: model.ChipESP8266, DetectedAt: now.Add(-24 * time.Hour)}
	dev := func(change func(*model.Device)) model.Device {
		d := model.Device{ID: 1, LocationID: 2, Identity: seen, MQTTHost: "broker.lan"}
		if change != nil {
			change(&d)
		}
		return d
	}
	offline := model.Health{DeviceID: 1, State: model.HealthOffline, Since: now.Add(-time.Hour), LastSeen: now.Add(-time.Hour)}
	justOff := model.Health{DeviceID: 1, State: model.HealthOffline, Since: now.Add(-time.Minute), LastSeen: now.Add(-4 * time.Minute)}
	tenMinutes := model.Health{DeviceID: 1, State: model.HealthOffline, Since: now.Add(-10 * time.Minute), LastSeen: now.Add(-10 * time.Minute)}
	critical := fleetstatus.Group{Level: fleetstatus.Critical, Production: 1, Critical: 1}
	critical.By[fleetstatus.Offline] = 1
	warning := func(r fleetstatus.Reason) fleetstatus.Group {
		g := fleetstatus.Group{Level: fleetstatus.Warning, Production: 1, Warning: 1}
		g.By[r] = 1
		return g
	}
	ok := fleetstatus.Group{Level: fleetstatus.OK, Production: 1, OK: 1}
	unknown := fleetstatus.Group{Level: fleetstatus.Unknown, Production: 1, Unknown: 1}
	decoded := model.Backup{ID: 9, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: now.Add(-time.Hour)}
	for _, tc := range []struct {
		name string
		dev  func(*model.Device)
		set  func(*statusFake, *fleetStatus)
		want fleetstatus.Group
	}{
		{"online and as wanted", nil, nil, ok},
		{"offline", nil, func(_ *statusFake, s *fleetStatus) { s.health = healthOf(offline) }, critical},
		{"offline for a minute", nil, func(_ *statusFake, s *fleetStatus) { s.health = healthOf(justOff) }, ok},
		{"gone before TasmoFleet started: noticed a minute ago, not heard in this run", nil, func(_ *statusFake, s *fleetStatus) {
			h := justOff
			h.LastSeen = time.Time{}
			s.health = healthOf(h)
		}, critical},
		{"stale for long, now offline: worse, not better", nil, func(_ *statusFake, s *fleetStatus) {
			h := justOff
			h.LastSeen = now.Add(-20 * time.Minute)
			s.health = healthOf(h)
		}, critical},
		{"offline while an update runs", nil, func(f *statusFake, s *fleetStatus) {
			s.health, f.jobs = healthOf(tenMinutes), []model.Job{{DeviceID: 1, State: model.JobState("upgrading")}}
		}, ok},
		{"offline while an update only waits for its slot", nil, func(f *statusFake, s *fleetStatus) {
			s.health, f.jobs = healthOf(tenMinutes), []model.Job{{DeviceID: 1, State: model.JobQueued}}
		}, critical},
		{"offline while a restore holds it", nil, func(_ *statusFake, s *fleetStatus) {
			s.health, s.held = healthOf(tenMinutes), func(model.DeviceID) bool { return true }
		}, ok},
		{"polls fail for a device that never answered: the list says Unknown, so does the status", func(d *model.Device) { d.Identity = model.Identity{} }, func(_ *statusFake, s *fleetStatus) {
			s.health = healthOf(model.Health{DeviceID: 1, State: model.HealthOffline, Since: now.Add(-time.Hour)})
		}, unknown},
		{"nothing heard since the start", nil, func(_ *statusFake, s *fleetStatus) { s.health = healthOf() }, unknown},
		{"another broker than its location says", func(d *model.Device) { d.MQTTHost = "old.lan" }, nil, warning(fleetstatus.LocationDiffers)},
		{"the broker is not read yet", func(d *model.Device) { d.MQTTHost = "" }, nil, ok},
		{"a time server from the backup", nil, func(f *statusFake, _ *fleetStatus) {
			f.locs[1].Expect.NTP, f.doc = []string{"ntp.lan"}, `{"ntp_server":["other.lan"]}`
			f.backups = map[model.DeviceID][]model.Backup{1: {decoded}}
		}, warning(fleetstatus.LocationDiffers)},
		{"a newer release is counted and changes nothing", nil, func(_ *statusFake, s *fleetStatus) {
			s.releases = func() []firmware.Release { return []firmware.Release{{Version: "16.2.0"}} }
		}, fleetstatus.Group{Level: fleetstatus.OK, Production: 1, OK: 1, Outdated: 1}},
		{"its newest backup failed", nil, func(f *statusFake, _ *fleetStatus) {
			f.attempts = map[model.DeviceID][]model.BackupAttempt{1: {{DeviceID: 1, At: now}}}
			f.backups = map[model.DeviceID][]model.Backup{1: {{ID: 8, DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: now.Add(-time.Hour)}}}
		}, warning(fleetstatus.BackupFailed)},
		{"a newer backup settled the failed one", nil, func(f *statusFake, _ *fleetStatus) {
			f.attempts = map[model.DeviceID][]model.BackupAttempt{1: {{DeviceID: 1, At: now.Add(-2 * time.Hour)}}}
			f.backups = map[model.DeviceID][]model.Backup{1: {{ID: 8, DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: now.Add(-time.Hour)}}}
		}, ok},
		{"a lab device is counted only", func(d *model.Device) { d.Environment = model.EnvLab }, func(_ *statusFake, s *fleetStatus) { s.health = healthOf(offline) },
			fleetstatus.Group{Other: 1, OtherOffline: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &statusFake{locs: []model.Location{{ID: 1, Name: "Home base"}, {ID: 2, Name: "Cabin", Expect: model.LocationExpect{Broker: "broker.lan"}}}}
			s := newTestStatus(f, now)
			if tc.set != nil {
				tc.set(f, s)
			}
			for range 2 { // a decoded backup is parsed once: the dashboard asks on every state change
				got, err := s.Locations(context.Background(), []model.Device{dev(tc.dev)}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 2 || got[0].Status != (fleetstatus.Group{}) || got[1].Location.Name != "Cabin" || got[1].Status != tc.want {
					t.Fatalf("Locations = %+v, want an empty Home base and Cabin %+v", got, tc.want)
				}
			}
			if f.opened > 1 {
				t.Errorf("the backup was opened %d times", f.opened)
			}
		})
	}
}

// Why: the dashboard hands over the deviations its own policy tile counts, so the tile and the location agree.
func TestFleetStatusTakesDeviations(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s := newTestStatus(&statusFake{locs: []model.Location{{ID: 1, Name: "Home base"}}}, now)
	devs := []model.Device{{ID: 1, LocationID: 1, Identity: model.Identity{DetectedAt: now}}}
	for n, want := range map[int]fleetstatus.Level{0: fleetstatus.OK, 2: fleetstatus.Warning} {
		got, err := s.Locations(context.Background(), devs, map[model.DeviceID]int{1: n})
		if err != nil || got[0].Status.Level != want {
			t.Errorf("%d deviations: %+v, %v, want %v", n, got, err, want)
		}
	}
}

// Why: SQLite gives the id of the newest backup to the next one once it is deleted. The old values must not stay.
func TestFleetStatusReadsANewBackupWithAnOldID(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	b := model.Backup{ID: 9, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: now.Add(-time.Hour)}
	f := &statusFake{locs: []model.Location{{ID: 1, Expect: model.LocationExpect{NTP: []string{"ntp.lan"}}}},
		doc: `{"ntp_server":["other.lan"]}`, backups: map[model.DeviceID][]model.Backup{1: {b}}}
	s := newTestStatus(f, now)
	level := func() fleetstatus.Level {
		got, err := s.Locations(context.Background(), []model.Device{{ID: 1, LocationID: 1, Identity: model.Identity{DetectedAt: now}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got[0].Status.Level
	}
	if got := level(); got != fleetstatus.Warning {
		t.Fatalf("another time server: %v, want warning", got)
	}
	b.TakenAt, f.doc = now, `{"ntp_server":["ntp.lan"]}`
	f.backups[1] = []model.Backup{b}
	if got := level(); got != fleetstatus.OK {
		t.Errorf("the new backup is as expected: %v, want ok", got)
	}
}

func newTestStatus(f *statusFake, now time.Time) *fleetStatus {
	return &fleetStatus{
		store: f, backups: statusBackups{f: f}, now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		held:   func(model.DeviceID) bool { return false },
		stale:  func() time.Duration { return 11 * time.Minute },
		health: healthOf(model.Health{DeviceID: 1, State: model.HealthOnline, LastSeen: now}),
	}
}

func healthOf(hs ...model.Health) func() map[model.DeviceID]model.Health {
	m := map[model.DeviceID]model.Health{}
	for _, h := range hs {
		m[h.DeviceID] = h
	}
	return func() map[model.DeviceID]model.Health { return m }
}
