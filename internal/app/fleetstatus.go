package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fleetstatus"
	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/web"
)

// statusStore is what the status reads from the store.
type statusStore interface {
	ListLocations(ctx context.Context) ([]model.Location, error)
	ListBackupAttempts(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupAttempt, error)
	ActiveJobs(ctx context.Context) ([]model.Job, error)
}

// fleetStatus collects the facts of every device and lets the rules of internal/fleetstatus judge them (#1343). The
// dashboard and /metrics both ask it, so they cannot disagree. It reads what TasmoFleet already knows and never a device.
type fleetStatus struct {
	store    statusStore
	releases func() []firmware.Release // nil: no release list
	health   func() map[model.DeviceID]model.Health
	held     func(model.DeviceID) bool // a restore, command or the like holds the device
	stale    func() time.Duration      // how long an online device may be silent
	backups  backup.Service
	now      func() time.Time
	log      *slog.Logger

	mu     sync.Mutex
	places map[model.DeviceID]placeRead // the newest decoded backup of a device, parsed once
}

type placeRead struct {
	from  model.BackupID
	taken time.Time // SQLite gives the id of a deleted newest backup to the next one
	place policy.Place
	ok    bool
}

// locationStatus is what the dashboard draws and /metrics exports.
type locationStatus = web.LocationStatus

// Locations returns the status of every location, in the order of the Locations page. deviations is how many values of a
// device differ from the policy: the caller has the report already, and it reads the backup of every device.
func (s *fleetStatus) Locations(ctx context.Context, devs []model.Device, deviations map[model.DeviceID]int) ([]locationStatus, error) {
	locs, err := s.store.ListLocations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]locationStatus, len(locs))
	at := map[model.LocationID]int{}
	for i, l := range locs {
		out[i].Location, at[l.ID] = l, i
	}
	judged, err := s.Devices(ctx, devs, locs, deviations)
	if err != nil {
		return nil, err
	}
	for _, d := range devs {
		if st, ok := judged[d.ID]; ok {
			out[at[d.LocationID]].Status.Add(st)
		}
	}
	return out, nil
}

// Devices returns the status of every device in one of locs. A device of another location (deleted or added between the
// caller's two reads) is left out: the next call has it.
func (s *fleetStatus) Devices(ctx context.Context, devs []model.Device, locs []model.Location, deviations map[model.DeviceID]int) (map[model.DeviceID]fleetstatus.Status, error) {
	jobs, err := s.store.ActiveJobs(ctx)
	if err != nil {
		return nil, err
	}
	busy := map[model.DeviceID]bool{}
	for _, j := range jobs {
		if j.State != model.JobScheduled && j.State != model.JobQueued { // these have not touched the device yet
			busy[j.DeviceID] = true
		}
	}
	latest := ""
	if s.releases != nil {
		latest = firmware.Latest(s.releases())
	}
	expect := map[model.LocationID]model.LocationExpect{}
	for _, l := range locs {
		expect[l.ID] = l.Expect
	}
	out := make(map[model.DeviceID]fleetstatus.Status, len(devs))
	all, now := s.health(), s.now()
	for _, d := range devs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		want, ok := expect[d.LocationID]
		if !ok {
			continue
		}
		hl, ok := all[d.ID]
		if !ok {
			hl = model.Health{DeviceID: d.ID, State: model.HealthUnknown}
		}
		heard := !hl.LastSeen.IsZero() && hl.Since.Sub(hl.LastSeen) < s.stale() // before ShownHealth, which fills LastSeen from the store
		hl = web.ShownHealth(d, hl)
		list, err := s.backups.List(ctx, d.ID)
		if err != nil {
			s.log.WarnContext(ctx, "fleet status: backups", "device", d.ID, "err", err)
		}
		f := fleetstatus.Facts{
			Production: d.Environment != model.EnvDevelopment && d.Environment != model.EnvLab,
			State:      hl.State, Since: hl.Since, Heard: heard, Held: busy[d.ID] || s.held(d.ID),
			PolicyDiffers: deviations[d.ID] > 0, Outdated: firmware.UpdateAvailable(latest, d.Identity),
			LocationDiffers: s.differs(ctx, want, d, list),
			BackupFailed:    err == nil && s.backupFailed(ctx, d.ID, list),
		}
		out[d.ID] = fleetstatus.Device(now, f)
	}
	return out, nil
}

// differs says whether the device differs from a value its location expects.
func (s *fleetStatus) differs(ctx context.Context, e model.LocationExpect, d model.Device, list []model.Backup) bool {
	if e.Empty() {
		return false
	}
	f := locexpect.DeviceFacts(d)
	if e.Timezone != "" || e.Latitude != "" || len(e.NTP) > 0 {
		var p policy.Place
		p, f.PlaceRead = s.place(ctx, d.ID, list)
		f.Timezone, f.Latitude, f.Longitude, f.NTP = p.Timezone, p.Latitude, p.Longitude, p.NTP
	}
	for _, c := range locexpect.Compare(e, f) {
		if c.State == locexpect.Differs {
			return true
		}
	}
	return false
}

// place reads the time and position setup from the newest usable decoded backup. A backup never changes, so each is
// parsed once.
func (s *fleetStatus) place(ctx context.Context, id model.DeviceID, list []model.Backup) (policy.Place, bool) {
	var newest *model.Backup
	for i := range list {
		if list[i].Kind == model.BackupDecoded && !backup.DecodedByOlder(list[i]) && (newest == nil || list[i].TakenAt.After(newest.TakenAt)) {
			newest = &list[i]
		}
	}
	if newest == nil {
		return policy.Place{}, false
	}
	s.mu.Lock()
	r, ok := s.places[id]
	s.mu.Unlock()
	if ok && r.from == newest.ID && r.taken.Equal(newest.TakenAt) {
		return r.place, r.ok
	}
	doc, _, err := s.backups.Open(ctx, newest.ID)
	if err != nil {
		if ctx.Err() != nil {
			return policy.Place{}, false
		}
		s.log.WarnContext(ctx, "fleet status: backup unreadable", "backup", newest.ID, "err", err)
	}
	r = placeRead{from: newest.ID, taken: newest.TakenAt} // also when it is unreadable: said once, not every 30 s
	if err == nil {
		r.place, r.ok = policy.PlaceFromDecoded(doc)
	}
	s.mu.Lock()
	if s.places == nil {
		s.places = map[model.DeviceID]placeRead{}
	}
	s.places[id] = r
	s.mu.Unlock()
	return r.place, r.ok
}

// backupFailed says whether the newest backup of the device failed: an attempt that no newer backup settled (#1717).
func (s *fleetStatus) backupFailed(ctx context.Context, id model.DeviceID, list []model.Backup) bool {
	attempts, err := s.store.ListBackupAttempts(ctx, id, 1)
	if err != nil {
		s.log.WarnContext(ctx, "fleet status: failed backups", "device", id, "err", err)
		return false
	}
	return len(attempts) > backup.SettledAttempts(list, attempts)
}

// fleetStatus is the status service of the running app, made once; nil while a part it reads is missing.
func (a *runtime) fleetStatus() *fleetStatus {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if a.status == nil && a.tracker != nil && a.backups != nil {
		a.status = &fleetStatus{store: a.svc.Store, health: a.tracker.All, held: a.deviceLocks().Held, stale: a.tracker.StaleAfter, backups: a.backups, now: time.Now, log: a.log}
		if a.cache != nil {
			if c, ok := a.cache.(firmware.CachedLister); ok {
				a.status.releases = c.CachedReleases
			}
		}
	}
	return a.status
}
