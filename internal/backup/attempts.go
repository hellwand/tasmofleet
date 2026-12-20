package backup

import (
	"context"
	"fmt"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Failed attempts (#1717): a failed backup stores nothing but leaves a row in the device's backup list. It is settled
// once the device has a newer backup of its own; the next successful backup and "Prune now" then remove the row. The audit log
// keeps every failure.

// Attempts lists the device's failed backups, newest first (limit <= 0: all).
func (m *Manager) Attempts(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupAttempt, error) {
	return m.o.Store.ListBackupAttempts(ctx, device, limit)
}

// SettledAttempts counts the attempts that a newer backup of the device itself settled: what PruneAttempts removes. A
// backup of replacement hardware filed under the device (NewestOwnRun) settles nothing.
func SettledAttempts(list []model.Backup, attempts []model.BackupAttempt) int {
	newest, ok := NewestOwnRun(list)
	n := 0
	for _, a := range attempts {
		if ok && !a.At.After(newest) {
			n++
		}
	}
	return n
}

// DeleteAttempts removes the selected failed attempts of the device from its list and returns how many went; ids of
// another device and unknown ones do not count. Audited as backup.delete_attempts.
func (m *Manager) DeleteAttempts(ctx context.Context, actor string, device model.DeviceID, ids []int64) (int, error) {
	if len(ids) == 0 {
		return 0, ErrNothingSelected
	}
	n, err := m.o.Store.DeleteBackupAttempts(ctx, device, ids)
	m.recordAttempts(ctx, actor, device, n, err)
	return n, err
}

// PruneAttempts is "Prune now" for the settled attempts of the device. Audited like DeleteAttempts.
func (m *Manager) PruneAttempts(ctx context.Context, actor string, device model.DeviceID) (int, error) {
	n, err := m.dropSettled(ctx, device)
	m.recordAttempts(ctx, actor, device, n, err)
	return n, err
}

// recordAttempts audits a deletion that removed something or failed; one that found nothing is no event.
func (m *Manager) recordAttempts(ctx context.Context, actor string, device model.DeviceID, n int, err error) {
	if n == 0 && err == nil {
		return
	}
	m.record(ctx, actor, "backup.delete_attempts", fmt.Sprintf("device:%d", device), map[string]any{"device": device, "attempts": n}, err)
}

// dropSettled deletes the device's settled attempts.
func (m *Manager) dropSettled(ctx context.Context, device model.DeviceID) (int, error) {
	list, err := m.o.Store.ListBackups(ctx, device)
	if err != nil {
		return 0, err
	}
	newest, ok := NewestOwnRun(list)
	if !ok {
		return 0, nil
	}
	return m.o.Store.DeleteBackupAttemptsUntil(ctx, device, newest)
}
