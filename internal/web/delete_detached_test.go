package web

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// leavingBackups is the backup service of a person who closes the tab part-way (#1534). Every multi-step call
// lets the request end after its first step (leave), then checks its context before the next step the way a
// database or file call does, and lists the steps that really ran.
type leavingBackups struct {
	*keepBackups
	leave   func()
	failErr error // when set, the call returns it instead of working (an error of the work itself)
	steps   []string
}

func (b *leavingBackups) DeleteAll(ctx context.Context, actor string, device model.DeviceID) (backup.Deletion, error) {
	if b.failErr != nil {
		return backup.Deletion{}, b.failErr
	}
	b.steps = append(b.steps, "backups of device")
	if b.leave != nil {
		b.leave()
	}
	return b.keepBackups.DeleteAll(ctx, actor, device)
}

func (b *leavingBackups) DeleteRuns(ctx context.Context, _ string, device model.DeviceID, ids []model.BackupID) (backup.Deletion, error) {
	if b.failErr != nil {
		return backup.Deletion{}, b.failErr
	}
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return backup.Deletion{}, err
		}
		b.steps = append(b.steps, "run "+bkStr(id))
		if i == 0 && b.leave != nil {
			b.leave()
		}
	}
	return backup.Deletion{Device: device, Runs: len(ids)}, nil
}

// DeleteRun models the steps of the real Manager: the files first, then the row and its audit record.
func (b *leavingBackups) DeleteRun(ctx context.Context, _ string, id model.BackupID) (backup.Deletion, error) {
	if b.failErr != nil {
		return backup.Deletion{}, b.failErr
	}
	b.steps = append(b.steps, "files of "+bkStr(id))
	if b.leave != nil {
		b.leave()
	}
	if err := ctx.Err(); err != nil {
		return backup.Deletion{}, err
	}
	b.steps = append(b.steps, "row and audit of "+bkStr(id))
	return backup.Deletion{Device: 1, Runs: 1}, nil
}

// failInv is the inventory whose device delete fails with err, as a store does when it is cancelled inside the call.
type failInv struct {
	*fakeInv
	err error
}

func (i failInv) DeleteWith(context.Context, string, model.DeviceID, inventory.DeleteOptions) error {
	return i.err
}

// ctxInv is the inventory with a store that fails when its context has ended, as DeleteDevice does. It records
// the device delete in the backup service's step list, so a test can assert the order of the two writes.
type ctxInv struct {
	*fakeInv
	lb *leavingBackups
}

func (i ctxInv) DeleteWith(ctx context.Context, actor string, id model.DeviceID, opt inventory.DeleteOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i.lb.steps = append(i.lb.steps, "device")
	return i.fakeInv.DeleteWith(ctx, actor, id, opt)
}

func detachedEnv(t *testing.T) (*env, *leavingBackups, ctxInv) {
	t.Helper()
	lb := &leavingBackups{keepBackups: &keepBackups{adminBackups: &adminBackups{}, deviceOf: 1}}
	inv := ctxInv{newInv(model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1"}), lb}
	e := setupWith(t, func(d *Deps) { d.Backups, d.Inventory = lb, inv })
	return e, lb, inv
}

// Why (#1534): "Delete device" with "Also delete its backups" is two writes. When the browser leaves between them
// under the request context, the backups are gone for good and the device stays, which is the one outcome the
// person did not ask for. Once the request is accepted both steps must run.
func TestDeviceDeleteWithBackupsFinishesWhenTheBrowserLeaves(t *testing.T) {
	e, lb, inv := detachedEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lb.leave = cancel
	e.postWithContext(t, ctx, "/devices/1/delete", url.Values{"csrf": {"tok"}, "backups": {"delete"}})
	if want := []string{"backups of device", "device"}; !slices.Equal(lb.steps, want) {
		t.Fatalf("steps %v, want %v: the backups must go first, then the device", lb.steps, want)
	}
	if _, err := inv.Get(t.Context(), 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("device still there (err %v) after its backups were deleted: a delete that stops half-way loses the backups and keeps the device", err)
	}
}

// Why (#1534): "Delete selected" deletes several runs the person confirmed. The service stops between two runs
// when its context ends, so a closed tab left some runs and removed others, and the audit named half of the action.
func TestDeleteSelectedRunsFinishWhenTheBrowserLeaves(t *testing.T) {
	e, lb, _ := detachedEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lb.leave = cancel
	e.postWithContext(t, ctx, "/devices/1/backups/delete", url.Values{"csrf": {"tok"}, "confirm": {"1"}, "id": {"4", "5", "6"}})
	if want := []string{"run 4", "run 5", "run 6"}; !slices.Equal(lb.steps, want) {
		t.Errorf("deleted %v of %v after the browser left: the work must not stop with the request", lb.steps, want)
	}
}

// Why (#1534): deleting one backup run removes its files, then its row and writes the audit record. If the request
// ends between the two, the files are gone while the row stays listed (a backup that cannot be downloaded) and no
// backup.delete audit record exists for a deletion that happened.
func TestDeleteRunFinishesWhenTheBrowserLeaves(t *testing.T) {
	e, lb, _ := detachedEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lb.leave = cancel
	e.postWithContext(t, ctx, "/backups/4/delete", url.Values{"csrf": {"tok"}})
	if want := []string{"files of 4", "row and audit of 4"}; !slices.Equal(lb.steps, want) {
		t.Errorf("steps %v, want %v: the row and the audit record must follow the files", lb.steps, want)
	}
}

// Why (#1534): once these writes are accepted their work belongs to the work, not to the browser. A
// context.Canceled out of the work (a shutdown, a cancel inside the service) used to be lowered to debug because
// the request's context had ended, and a half-done delete left no ERROR line. Its line keeps its level.
func TestDeleteWorkErrorAfterTheBrowserLeftStillLogsAtError(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		form       url.Values
		invFails   bool // the device delete (DeleteWith) fails, not the backup service
	}{
		{"device with backups", "/devices/1/delete", url.Values{"backups": {"delete"}}, false},
		{"device delete itself", "/devices/1/delete", url.Values{"backups": {"keep"}}, true},
		{"selected runs", "/devices/1/backups/delete", url.Values{"confirm": {"1"}, "id": {"4"}}, false},
		{"one run", "/backups/4/delete", url.Values{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			e, lb, _ := detachedEnv(t)
			if tc.invFails {
				e = setupWith(t, func(d *Deps) {
					d.Backups = lb
					d.Inventory = failInv{newInv(model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1"}), context.Canceled}
				})
			} else {
				lb.failErr = context.Canceled
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			tc.form.Set("csrf", "tok")
			e.postWithContext(t, ctx, tc.path, tc.form)
			line := logLineOf(logs.String(), "web handler failed")
			if line == "" || !strings.Contains(line, "level=ERROR") {
				t.Errorf("want an ERROR line for the failed work, got %q in:\n%s", line, logs)
			}
		})
	}
}
