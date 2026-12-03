package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// BackupRunStore is implemented by *SQLite next to BackupStore: the record of the scheduled
// backup runs (#409, migration 0043).
type BackupRunStore interface {
	// SaveBackupRun stores a run and its items in one transaction and returns the run's id.
	SaveBackupRun(ctx context.Context, r model.BackupRun) (int64, error)
	// LastBackupRun is the newest scheduled run that was completed (a run cut short is history only;
	// the missed and rescheduled markers are no runs).
	LastBackupRun(ctx context.Context) (model.BackupRun, bool, error)
	// ListBackupRuns lists the scheduled runs newest first, at most limit, the ones cut short included (the
	// markers are no runs), without their items: the counts are the run's own. With a device (not 0) it lists
	// only the runs that held that device, each with that device's items alone (#1242).
	ListBackupRuns(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupRun, error)
	// BackupRun is one scheduled run with its items; ok is false for an unknown id or a marker.
	BackupRun(ctx context.Context, id int64) (model.BackupRun, bool, error)
	// BackupRunTimes says when the newest completed row of any kind started (a scheduled run or a
	// marker: what settled a scheduled time) and when the newest missed-run marker was written.
	// Zero when there is none.
	BackupRunTimes(ctx context.Context) (settled, missed time.Time, err error)
	// PruneBackupRuns deletes the runs started before the given time, with their items.
	PruneBackupRuns(ctx context.Context, before time.Time) (int64, error)
	// DevicesSeen maps every device that was ever heard to its persisted last_seen_at and health
	// state. A device that never answered is absent.
	DevicesSeen(ctx context.Context) (map[model.DeviceID]DeviceSeen, error)
}

// DeviceSeen is what is persisted of a device's health: when it was last heard and the verdict
// that was stored with it. Used after a start, before the tracker has heard anything.
type DeviceSeen struct {
	At    time.Time
	State model.HealthState
}

var _ BackupRunStore = (*SQLite)(nil)

func (s *SQLite) SaveBackupRun(ctx context.Context, r model.BackupRun) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	res, err := tx.ExecContext(ctx, `INSERT INTO backup_runs (trigger, started_at, finished_at, completed, tried, ok, failed, skipped)
		VALUES (?,?,?,?,?,?,?,?)`, string(r.Trigger), toMS(r.StartedAt), toMS(r.FinishedAt), b2i(r.Completed), r.Tried, r.OK, r.Failed, r.Skipped)
	if err != nil {
		return 0, mapErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, it := range r.Items {
		// The device id is looked up, so a device deleted while the run was under way becomes NULL
		// (its name stays) instead of failing the foreign key and losing the whole run.
		if _, err := tx.ExecContext(ctx, `INSERT INTO backup_run_items (run_id, device_id, device_name, outcome, reason, at, since_at)
			VALUES (?, (SELECT id FROM devices WHERE id = ?), ?,?,?,?,?)`, id, int64(it.DeviceID), it.DeviceName, string(it.Outcome), it.Reason, toMS(it.At), toMS(it.Since)); err != nil {
			return 0, mapErr(err)
		}
	}
	return id, tx.Commit()
}

// runCols are the columns scanRun reads, in its order.
const runCols = "id, trigger, started_at, finished_at, completed, tried, ok, failed, skipped"

// scanRun reads one backup_runs row of runCols.
func scanRun(sc interface{ Scan(...any) error }) (model.BackupRun, error) {
	var r model.BackupRun
	var trig string
	var started, finished int64
	var completed int
	if err := sc.Scan(&r.ID, &trig, &started, &finished, &completed, &r.Tried, &r.OK, &r.Failed, &r.Skipped); err != nil {
		return model.BackupRun{}, err
	}
	r.Trigger, r.StartedAt, r.Completed = model.BackupRunTrigger(trig), fromMS(started), completed != 0
	if finished != 0 {
		r.FinishedAt = fromMS(finished)
	}
	return r, nil
}

// runItems reads the items the query selects, in the order it gives; the query's first column is the run id.
func (s *SQLite) runItems(ctx context.Context, query string, args ...any) (map[int64][]model.BackupRunItem, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports iteration problems
	out := map[int64][]model.BackupRunItem{}
	for rows.Next() {
		var run int64
		var it model.BackupRunItem
		var o string
		var at, since int64
		if err := rows.Scan(&run, &it.DeviceID, &it.DeviceName, &o, &it.Reason, &at, &since); err != nil {
			return nil, err
		}
		it.Outcome, it.At = model.BackupOutcome(o), fromMS(at)
		if since != 0 {
			it.Since = fromMS(since)
		}
		out[run] = append(out[run], it)
	}
	return out, rows.Err()
}

// itemCols are the columns runItems reads, in its order.
const itemCols = "run_id, COALESCE(device_id, 0), device_name, outcome, reason, at, since_at"

// oneRun is the run the query selects (runCols, one row) with its items; ok is false when there is none.
func (s *SQLite) oneRun(ctx context.Context, query string, args ...any) (model.BackupRun, bool, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return model.BackupRun{}, false, nil
	}
	if err != nil {
		return model.BackupRun{}, false, err
	}
	items, err := s.runItems(ctx, "SELECT "+itemCols+" FROM backup_run_items WHERE run_id = ? ORDER BY id", r.ID)
	if err != nil {
		return model.BackupRun{}, false, err
	}
	r.Items = items[r.ID]
	return r, true, nil
}

func (s *SQLite) LastBackupRun(ctx context.Context) (model.BackupRun, bool, error) {
	return s.oneRun(ctx, "SELECT "+runCols+" FROM backup_runs WHERE completed <> 0 AND trigger = 'scheduled' ORDER BY started_at DESC, id DESC LIMIT 1")
}

func (s *SQLite) BackupRun(ctx context.Context, id int64) (model.BackupRun, bool, error) {
	return s.oneRun(ctx, "SELECT "+runCols+" FROM backup_runs WHERE id = ? AND trigger = 'scheduled'", id)
}

func (s *SQLite) ListBackupRuns(ctx context.Context, device model.DeviceID, limit int) ([]model.BackupRun, error) {
	q, args := "SELECT "+runCols+" FROM backup_runs r WHERE trigger = 'scheduled'", []any{}
	if device != 0 {
		q += " AND EXISTS (SELECT 1 FROM backup_run_items i WHERE i.run_id = r.id AND i.device_id = ?)"
		args = append(args, int64(device))
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY started_at DESC, id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports iteration problems
	var out []model.BackupRun
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil || device == 0 || len(out) == 0 {
		return out, err
	}
	// The device's own items of the listed runs: one per run (two only if a run held it twice).
	first := out[0].ID
	for _, r := range out {
		first = min(first, r.ID)
	}
	items, err := s.runItems(ctx, "SELECT "+itemCols+" FROM backup_run_items WHERE device_id = ? AND run_id >= ? ORDER BY id",
		int64(device), first)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Items = items[out[i].ID]
	}
	return out, nil
}

func (s *SQLite) BackupRunTimes(ctx context.Context) (settled, missed time.Time, err error) {
	var a, b int64
	err = s.db.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT MAX(started_at) FROM backup_runs WHERE completed <> 0), 0),
		COALESCE((SELECT MAX(started_at) FROM backup_runs WHERE trigger = 'missed'), 0)`).Scan(&a, &b)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return fromMS(a), fromMS(b), nil
}

func (s *SQLite) PruneBackupRuns(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM backup_runs WHERE started_at < ?", toMS(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *SQLite) DevicesSeen(ctx context.Context) (map[model.DeviceID]DeviceSeen, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, last_seen_at, health_state FROM devices WHERE last_seen_at <> 0")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports iteration problems
	out := map[model.DeviceID]DeviceSeen{}
	for rows.Next() {
		var id model.DeviceID
		var at int64
		var st string
		if err := rows.Scan(&id, &at, &st); err != nil {
			return nil, err
		}
		out[id] = DeviceSeen{At: fromMS(at), State: model.HealthState(st)}
	}
	return out, rows.Err()
}
