package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/devicecmd"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// Why: an update restarts the device twice and a retry again; if those count towards the boot loop
// limit, every OTA of a device that needs the minimal image would show a boot loop. A job that runs,
// or ended a moment ago, explains the restart; an old one or a backup does not.
func TestJobsExplainRestartOnlyWhileTheyRunOrJustEnded(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	job := func(state model.JobState, ago time.Duration) model.Job {
		return model.Job{State: state, UpdatedAt: now.Add(-ago)}
	}
	backup := job(model.JobSucceeded, time.Second)
	backup.Kind = model.KindBackup
	for _, c := range []struct {
		name string
		jobs []model.Job
		want bool
	}{
		{"no jobs", nil, false},
		{"a running update", []model.Job{job(model.JobAwaitReboot, time.Hour)}, true},
		{"an update that ended a minute ago", []model.Job{job(model.JobSucceeded, time.Minute)}, true},
		{"the retry after a failed first try", []model.Job{job(model.JobFailed, 2*time.Minute), job(model.JobFailed, 20*time.Minute)}, true},
		{"an update that ended an hour ago", []model.Job{job(model.JobSucceeded, time.Hour)}, false},
		{"a backup that just ended", []model.Job{backup}, false},
	} {
		if got := jobsExplainRestart(c.jobs, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Why: the Restart button, a bulk restart and a typed Restart 1 all go through the console service;
// the restart that follows must count as TasmoFleet's own, for 3 minutes and for that device only.
func TestRestartRequestedByTasmoFleetIsExpectedForThreeMinutes(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	asks := newRestartAsks(func() time.Time { return now })
	if asks.Explains(1, now) {
		t.Fatal("a device nobody restarted is expected to restart")
	}
	asks.Note(1)
	at := now.Add(expectedGrace)
	if !asks.Explains(1, at) || asks.Explains(2, at) {
		t.Fatalf("at the edge: device 1 %v (want true), device 2 %v (want false)", asks.Explains(1, at), asks.Explains(2, at))
	}
	if asks.Explains(1, at.Add(time.Second)) {
		t.Fatal("a restart long after the request is not expected")
	}
}

// Why (#1671): a restart is often stored minutes after it happened (the poll after it, a retried Status 1), and an
// update restarts the device twice. Judged when the row was stored, the 3-minute grace after the update job or the
// Restart button had run out, and TasmoFleet's own restarts counted towards a boot loop. Judged at the restart
// instant, the job or the ask explains it however late it is stored; a job created after the restart, or an ask
// sent well after it, does not.
func TestRestartStoredLateIsJudgedAtItsBootInstant(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 36, 0, 0, time.UTC)
	job := func(state model.JobState, created, updated time.Duration) model.Job {
		return model.Job{State: state, CreatedAt: at.Add(created), UpdatedAt: at.Add(updated)}
	}
	for _, c := range []struct {
		name string
		jobs []model.Job
		want bool
	}{
		{"an update that ended a minute before the restart", []model.Job{job(model.JobSucceeded, -10*time.Minute, -time.Minute)}, true},
		{"an update that ended after the restart (its second one)", []model.Job{job(model.JobSucceeded, -10*time.Minute, 2*time.Minute)}, true},
		{"an update that ended 10 minutes before the restart", []model.Job{job(model.JobSucceeded, -20*time.Minute, -10*time.Minute)}, false},
		{"an update created after the restart", []model.Job{job(model.JobAwaitReboot, time.Minute, 2*time.Minute)}, false},
	} {
		if got := jobsExplainRestart(c.jobs, at); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}

	clock := at.Add(-time.Minute)
	asks := newRestartAsks(func() time.Time { return clock })
	asks.Note(1) // the Restart button, a minute before the restart
	clock = at.Add(20 * time.Second)
	asks.Note(2) // a Restart 1 whose reply was lost: noted when the command gave up, after the device rebooted
	clock = at.Add(5 * time.Minute)
	asks.Note(3) // a restart asked for well after this one
	// the row is stored 10 minutes later
	clock = at.Add(10 * time.Minute)
	for id, want := range map[model.DeviceID]bool{1: true, 2: true, 3: false, 4: false} {
		if got := asks.Explains(id, at); got != want {
			t.Errorf("device %d: explained %v, want %v", id, got, want)
		}
	}
}

type fakeCmdService struct {
	devicecmd.Service
	err error
}

func (f fakeCmdService) Run(context.Context, model.Principal, model.DeviceID, string) (json.RawMessage, error) {
	return nil, f.err
}

// Why: only a command that reached (or may have reached) the device and restarts it explains a restart:
// a refused command, a Power switch or Restart 2 (halt) must not hide a real boot loop.
func TestHoldingCmdNotesOnlyRestartsThatWereSent(t *testing.T) {
	for _, c := range []struct {
		name string
		cmd  string
		err  error
		want bool
	}{
		{"restart button", "Restart 1", nil, true},
		{"restart in a backlog", "Backlog Delay 5; Restart 1", nil, true},
		{"reply lost, may have reached it", "Restart 1", errors.New("timeout"), true},
		{"refused by the policy", "Restart 1", cmdpolicy.ErrForbidden, false},
		{"device busy", "Restart 1", devlock.BusyError{Holder: "ota"}, false},
		{"route changed, nothing sent (#826)", "Restart 99", fmt.Errorf("%w: x", transport.ErrRouteChanged), false},
		{"power switch", "Power1 ON", nil, false},
		{"restart 2 halts", "Restart 2", nil, false},
	} {
		asks := newRestartAsks(time.Now)
		h := holdingCmd{Service: fakeCmdService{err: c.err}, holds: devlock.NewFirmwareHolds(time.Now, time.Minute), asks: asks}
		_, _ = h.Run(context.Background(), model.Principal{}, 7, c.cmd)
		if got := asks.Explains(7, time.Now()); got != c.want {
			t.Errorf("%s: noted %v, want %v", c.name, got, c.want)
		}
	}
}
