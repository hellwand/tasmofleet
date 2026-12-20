package backup

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

func (e *env) failAt(t *testing.T, at time.Time) int64 {
	t.Helper()
	e.clk.t = at
	e.dev.dlErr = tasmota.ErrTimeout
	defer func() { e.dev.dlErr = nil }()
	if _, err := e.m.Backup(t.Context(), "system", 7); err == nil {
		t.Fatal("the backup did not fail")
	}
	l, err := e.m.Attempts(t.Context(), 7, 0)
	if err != nil || len(l) == 0 {
		t.Fatalf("attempts: %v %v", l, err)
	}
	return l[0].ID
}

// Why (#1717): once a newer backup exists a failure is old news, and it stayed in the list for a year. The backup that
// settles it removes it; a failure after that backup is the device's current state and must stay.
func TestNewBackupRemovesTheAttemptsItSettles(t *testing.T) {
	e := newEnv(t, nil)
	start := e.clk.t
	e.failAt(t, start)
	e.failAt(t, start.Add(time.Hour))
	e.takeAt(t, start.Add(2*time.Hour))
	if l, _ := e.m.Attempts(t.Context(), 7, 0); len(l) != 0 {
		t.Fatalf("settled attempts stayed: %+v", l)
	}
	last := e.failAt(t, start.Add(3*time.Hour))
	if n, err := e.m.PruneAttempts(t.Context(), "adm", 7); n != 0 || err != nil {
		t.Errorf("pruned the failure after the newest backup: %d %v", n, err)
	}
	if l, _ := e.m.Attempts(t.Context(), 7, 0); len(l) != 1 || l[0].ID != last {
		t.Errorf("attempts = %+v", l)
	}
}

// Why (#1717): a device that never had a good backup has only its failures to show; Prune now must not hide them.
func TestNothingIsSettledWithoutABackup(t *testing.T) {
	e := newEnv(t, nil)
	e.failAt(t, e.clk.t)
	if n, err := e.m.PruneAttempts(t.Context(), "adm", 7); n != 0 || err != nil {
		t.Errorf("pruned %d %v", n, err)
	}
	at := []model.BackupAttempt{{At: time.Unix(300, 0)}, {At: time.Unix(200, 0)}, {At: time.Unix(100, 0)}}
	if n := SettledAttempts(nil, at); n != 0 {
		t.Errorf("settled without a backup: %d", n)
	}
	if n := SettledAttempts([]model.Backup{{TakenAt: time.Unix(200, 0)}}, at); n != 2 {
		t.Errorf("settled = %d, want the two up to the backup", n)
	}
}

// Why (#1717): the row leaves the list, the failure stays in the audit log, and the deletion is an entry of its own.
// Another device's attempt is out of reach of this device's route.
func TestDeleteAttemptsIsAuditedAndStaysWithTheDevice(t *testing.T) {
	e := newEnv(t, nil)
	id := e.failAt(t, e.clk.t)
	before := len(e.audit.ev)
	if n, err := e.m.DeleteAttempts(t.Context(), "adm", 8, []int64{id}); n != 0 || err != nil {
		t.Errorf("another device: %d %v", n, err)
	}
	if _, err := e.m.DeleteAttempts(t.Context(), "adm", 7, nil); !errors.Is(err, ErrNothingSelected) {
		t.Errorf("nothing selected: %v", err)
	}
	if len(e.audit.ev) != before {
		t.Errorf("a deletion that removed nothing was audited: %+v", e.audit.ev[before:])
	}
	if n, err := e.m.DeleteAttempts(t.Context(), "adm", 7, []int64{id}); n != 1 || err != nil {
		t.Fatalf("delete: %d %v", n, err)
	}
	if l, _ := e.m.Attempts(t.Context(), 7, 0); len(l) != 0 {
		t.Errorf("attempt stayed: %+v", l)
	}
	if len(e.audit.ev) != before+1 {
		t.Fatalf("audit entries: %d, want the earlier %d and one more", len(e.audit.ev), before)
	}
	ev := e.audit.ev[before]
	if ev.Action != "backup.delete_attempts" || ev.Actor != "adm" || ev.Target != "device:7" || ev.Result != "ok" || !strings.Contains(ev.Detail, `"attempts":1`) {
		t.Errorf("audit = %+v", ev)
	}
}
