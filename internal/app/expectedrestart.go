package app

import (
	"context"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// expectedGrace is how long after its last change a job of TasmoFleet still explains a restart: the
// device reboots after the job's last step, and its INFO3 comes when it is back on the broker.
const expectedGrace = 3 * time.Minute

// askNotedLate is how long after the restart instant a restart request may have been noted and still explain it:
// Note runs when the command returns, and a command whose reply was lost returns only when the router gives up
// (the MQTT reply wait, then HTTP's timeout), by which time the device may have rebooted already (#1671).
const askNotedLate = time.Minute

// restartAsks remembers when TasmoFleet last sent a device a command that restarts it (the Restart
// button, a bulk restart, a typed Restart 1 or Upgrade): the restart that follows is its own doing.
type restartAsks struct {
	mu  sync.Mutex
	at  map[model.DeviceID]time.Time
	now func() time.Time
}

func newRestartAsks(now func() time.Time) *restartAsks {
	return &restartAsks{at: map[model.DeviceID]time.Time{}, now: now}
}

// Note records a restart request now.
func (r *restartAsks) Note(id model.DeviceID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at[id] = r.now()
}

// Explains says whether the last request explains a restart at the instant at: it was noted at most expectedGrace
// before at, and not later than askNotedLate after it. It is measured from the restart, not from now: the restart is
// often stored minutes after it happened (#1671).
func (r *restartAsks) Explains(id model.DeviceID, at time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.at[id]
	return ok && at.Sub(t) <= expectedGrace && t.Sub(at) <= askNotedLate
}

// expectedRestart says whether TasmoFleet was working on the device at the restart instant at (an update, a
// restore, a command or a policy fix that reboots it), so that the restart was its own doing and no sign of a
// boot loop.
func (a *runtime) expectedRestart(id model.DeviceID, at time.Time) bool {
	if a.restartAsks != nil && a.restartAsks.Explains(id, at) {
		return true
	}
	ctx, cancel := context.WithTimeout(a.bgContext, 5*time.Second)
	defer cancel()
	jobs, err := a.svc.Store.ListJobs(ctx, store.JobFilter{DeviceID: id, Limit: 5})
	if err != nil {
		return false // unknown: the restart counts, which is the safe side for a boot loop warning
	}
	return jobsExplainRestart(jobs, at)
}

// jobsExplainRestart: a job of the device that existed at the restart instant at and still ran then: it runs now,
// changed at or after at, or ended at most expectedGrace before at. A job created after the restart did not cause
// it. A backup does not restart the device and explains nothing.
func jobsExplainRestart(jobs []model.Job, at time.Time) bool {
	for _, j := range jobs {
		if j.IsBackup() || j.CreatedAt.After(at) {
			continue
		}
		if !j.State.Terminal() || at.Sub(j.UpdatedAt) <= expectedGrace {
			return true
		}
	}
	return false
}
