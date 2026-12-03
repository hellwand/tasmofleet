package store

import (
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

func sampleRun(start int64, dev model.DeviceID, completed bool) model.BackupRun {
	return model.BackupRun{Trigger: model.BackupRunScheduled, StartedAt: ms(start), FinishedAt: ms(start + 500), Completed: completed,
		Tried: 2, OK: 1, Failed: 1, Skipped: 1, Items: []model.BackupRunItem{
			{DeviceID: dev, DeviceName: "kitchen", Outcome: model.BackupOutcomeOK, At: ms(start + 100)},
			{DeviceID: dev, DeviceName: "kitchen2", Outcome: model.BackupOutcomeFailed, Reason: "the device refused the password", At: ms(start + 200)},
			{DeviceID: 0, DeviceName: "garage", Outcome: model.BackupOutcomeSkipped, Reason: "never answered", At: ms(start + 300)},
		}}
}

// Why (#409): the bar, the dashboard and the Backups page show the last scheduled run after a
// restart, so the run and every device's result must come back exactly as written.
func TestBackupRunRoundTrip(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	if _, ok, err := s.LastBackupRun(ctx); err != nil || ok {
		t.Fatalf("empty store: ok=%v err=%v, want no run", ok, err)
	}
	id, err := s.SaveBackupRun(ctx, sampleRun(1000, d, true))
	if err != nil || id == 0 {
		t.Fatalf("save: %d %v", id, err)
	}
	got, ok, err := s.LastBackupRun(ctx)
	if err != nil || !ok {
		t.Fatalf("last: ok=%v err=%v", ok, err)
	}
	want := sampleRun(1000, d, true)
	want.ID = id
	want.Items[2].DeviceID = 0
	if got.ID != id || got.Trigger != want.Trigger || !got.StartedAt.Equal(want.StartedAt) || !got.FinishedAt.Equal(want.FinishedAt) ||
		!got.Completed || got.Tried != 2 || got.OK != 1 || got.Failed != 1 || got.Skipped != 1 || len(got.Items) != 3 {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i, it := range got.Items {
		w := want.Items[i]
		if it.DeviceID != w.DeviceID || it.DeviceName != w.DeviceName || it.Outcome != w.Outcome || it.Reason != w.Reason || !it.At.Equal(w.At) || !it.Since.Equal(w.Since) {
			t.Errorf("item %d = %+v, want %+v", i, it, w)
		}
	}
}

// Why: a run that shutdown cut short is history, not "the last run": the bar must keep showing the
// last run that went through (the rule the in-memory bar already had).
func TestLastBackupRunIsTheNewestCompletedOne(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	older, _ := s.SaveBackupRun(ctx, sampleRun(1000, d, true))
	if _, err := s.SaveBackupRun(ctx, sampleRun(2000, d, false)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LastBackupRun(ctx)
	if err != nil || !ok || got.ID != older {
		t.Fatalf("last = %+v ok=%v err=%v, want the completed run %d", got, ok, err, older)
	}
	newer, _ := s.SaveBackupRun(ctx, sampleRun(3000, d, true))
	if got, _, _ := s.LastBackupRun(ctx); got.ID != newer {
		t.Errorf("last = %d, want the newest completed run %d", got.ID, newer)
	}
}

// Why: the record is history, not a reason to keep a deleted device's row. The item keeps the
// name it had (the page still says whose it was); the device id goes.
func TestBackupRunItemKeepsTheNameWhenTheDeviceIsDeleted(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	if _, err := s.SaveBackupRun(ctx, sampleRun(1000, d, true)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDevice(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LastBackupRun(ctx)
	if err != nil || !ok || len(got.Items) != 3 {
		t.Fatalf("after delete: %+v ok=%v err=%v, want the run with its items", got, ok, err)
	}
	if got.Items[0].DeviceID != 0 || got.Items[0].DeviceName != "kitchen" {
		t.Errorf("item = %+v, want the name kept and no device id", got.Items[0])
	}
}

// Why (#409): the run record follows the audit retention (one knob for how long history is kept);
// its items go with the run.
func TestPruneBackupRunsByAge(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	if _, err := s.SaveBackupRun(ctx, sampleRun(1000, d, true)); err != nil {
		t.Fatal(err)
	}
	keep, _ := s.SaveBackupRun(ctx, sampleRun(5000, d, true))
	n, err := s.PruneBackupRuns(ctx, ms(3000))
	if err != nil || n != 1 {
		t.Fatalf("pruned %d (%v), want 1", n, err)
	}
	if got, ok, _ := s.LastBackupRun(ctx); !ok || got.ID != keep {
		t.Errorf("the newer run must stay: %+v", got)
	}
	var items int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM backup_run_items").Scan(&items); err != nil || items != 3 {
		t.Errorf("items left = %d (%v), want only the kept run's 3", items, err)
	}
}

// Why (#409): "never answered" is decided from the persisted last_seen_at, not from the health
// state of this run of the program: a device seen last week is not "never answered" after a restart.
func TestDevicesSeenReturnsOnlyDevicesThatWereHeard(t *testing.T) {
	s, _, _ := newStore(t)
	heard := mustDevice(t, s, "heard", "10.0.0.1")
	mustDevice(t, s, "silent", "10.0.0.2")
	at := time.Date(2026, 11, 3, 21, 14, 0, 0, time.UTC)
	if err := s.SetLastSeen(ctx, heard, model.HealthOffline, at); err != nil {
		t.Fatal(err)
	}
	got, err := s.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[heard].At.Equal(at) || got[heard].State != model.HealthOffline {
		t.Errorf("DevicesSeen = %v, want only the heard device, at %v, offline", got, at)
	}
}

// Why (#409): 0043 is the upgrade of every 0.28.0 database. The devices and backups an installation
// already holds must survive it untouched, and the new tables must be usable at once.
func TestMigration0043KeepsA0280DatabaseAndAddsTheRunRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // temp DB
	upTo42 := fstest.MapFS{}
	all, err := fs.Glob(Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		if f >= "migrations/0043" { // the migration under test
			continue
		}
		b, err := fs.ReadFile(Migrations, f)
		if err != nil {
			t.Fatal(err)
		}
		upTo42[f] = &fstest.MapFile{Data: b}
	}
	if err := migrate(db, path, upTo42); err != nil {
		t.Fatalf("up to 0042: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO devices (name, address, last_seen_at, created_at, updated_at) VALUES ('kitchen', '10.0.0.1', 1700000000000, 1, 1)"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, path, Migrations); err != nil {
		t.Fatalf("0042 -> 0043: %v", err)
	}
	var name string
	var seen int64
	if err := db.QueryRowContext(ctx, "SELECT name, last_seen_at FROM devices").Scan(&name, &seen); err != nil || name != "kitchen" || seen != 1700000000000 {
		t.Errorf("device after 0043: %q %d %v", name, seen, err)
	}
	var runs, items int
	if err := db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM backup_runs), (SELECT COUNT(*) FROM backup_run_items)").Scan(&runs, &items); err != nil || runs != 0 || items != 0 {
		t.Errorf("run record after 0043: %d runs, %d items, %v; want empty tables", runs, items, err)
	}
}

// Why (#409): the verdict of a device that was never heard since the start must not overwrite the
// time it was last really heard (or invent one): a zero time keeps the stored last_seen_at and
// updates only the health state.
func TestSetLastSeenWithZeroKeepsTheStoredTime(t *testing.T) {
	s, _, _ := newStore(t)
	heard := mustDevice(t, s, "heard", "10.0.0.1")
	silent := mustDevice(t, s, "silent", "10.0.0.2")
	at := time.Date(2026, 11, 3, 21, 14, 0, 0, time.UTC)
	if err := s.SetLastSeen(ctx, heard, model.HealthOnline, at); err != nil {
		t.Fatal(err)
	}
	for _, id := range []model.DeviceID{heard, silent} {
		if err := s.SetLastSeen(ctx, id, model.HealthOffline, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[heard].At.Equal(at) || got[heard].State != model.HealthOffline {
		t.Errorf("DevicesSeen = %v, want only the heard device, still at %v, now offline", got, at)
	}
}

// Why: a device deleted while a run is under way (after its turn) must not cost the whole run:
// the item keeps the name and loses the device id instead of failing on the foreign key.
func TestSaveBackupRunWithAnItemOfADeletedDevice(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	if err := s.DeleteDevice(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupRun(ctx, sampleRun(1000, d, true)); err != nil {
		t.Fatalf("the run was lost: %v", err)
	}
	got, ok, err := s.LastBackupRun(ctx)
	if err != nil || !ok || len(got.Items) != 3 {
		t.Fatalf("run = %+v ok=%v err=%v", got, ok, err)
	}
	if got.Items[0].DeviceID != 0 || got.Items[0].DeviceName != "kitchen" {
		t.Errorf("item = %+v, want the name kept and no device id", got.Items[0])
	}
}

// Why (#409): the Backups page shows, per device, why its newest run has no files ("settings only")
// and which archive to count. One query for all devices, the newest dump of each.
func TestNewestRunsGivesTheNewestDumpNoteAndFilesRowPerDevice(t *testing.T) {
	s, _, _ := newStore(t)
	a := mustDevice(t, s, "a", "10.0.0.1")
	b := mustDevice(t, s, "b", "10.0.0.2")
	mustDevice(t, s, "none", "10.0.0.3")
	put := func(dev model.DeviceID, kind model.BackupKind, at int64, note string) model.BackupID {
		t.Helper()
		id, err := s.PutBackup(ctx, model.Backup{DeviceID: dev, DeviceName: "x", Kind: kind, TakenAt: ms(at), Path: "p", SHA256: "x", Size: 1, Note: note})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	put(a, model.BackupConfigDump, 1000, "old")
	newDump := put(a, model.BackupConfigDump, 2000, "files not backed up: no filesystem")
	put(a, model.BackupSnapshot, 2000, "")
	dumpB := put(b, model.BackupConfigDump, 1500, "")
	filesB := put(b, model.BackupFiles, 1500, "")
	got, err := s.NewestRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("NewestRuns = %+v, want the two devices that have a backup", got)
	}
	if r := got[a]; r.DumpID != newDump || r.DumpNote != "files not backed up: no filesystem" || r.FilesID != 0 {
		t.Errorf("a = %+v, want the newest dump, its note, no files row", r)
	}
	if r := got[b]; r.DumpID != dumpB || r.FilesID != filesB {
		t.Errorf("b = %+v, want the files row of the same run", r)
	}
}

// Why: the Files column describes the newest run. An older run that had files must not make a newer
// run that has only the dump look as if it had an archive.
func TestNewestRunsIgnoresTheFilesOfAnOlderRun(t *testing.T) {
	s, _, _ := newStore(t)
	a := mustDevice(t, s, "a", "10.0.0.1")
	put := func(kind model.BackupKind, at int64) model.BackupID {
		t.Helper()
		id, err := s.PutBackup(ctx, model.Backup{DeviceID: a, DeviceName: "a", Kind: kind, TakenAt: ms(at), Path: "p", SHA256: "x", Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	put(model.BackupConfigDump, 1000)
	put(model.BackupFiles, 1000)
	newest := put(model.BackupConfigDump, 2000)
	got, err := s.NewestRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r := got[a]; r.DumpID != newest || r.FilesID != 0 {
		t.Errorf("newest run = %+v, want the newer dump and no files row", r)
	}
}

// Why (#409): 0044 adds the time a skipped device went offline to the run items. Items stored by 0.28.0
// (the reason holds the time as text) must survive it unchanged with no time, and a new item stores one.
func TestMigration0044KeepsStoredRunItemsAndAddsTheOfflineTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // temp DB
	upTo43 := fstest.MapFS{}
	all, err := fs.Glob(Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		if f >= "migrations/0044" { // the migration under test
			continue
		}
		b, err := fs.ReadFile(Migrations, f)
		if err != nil {
			t.Fatal(err)
		}
		upTo43[f] = &fstest.MapFile{Data: b}
	}
	if err := migrate(db, path, upTo43); err != nil {
		t.Fatalf("up to 0043: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO backup_runs (trigger, started_at) VALUES ('scheduled', 1700000000000)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO backup_run_items (run_id, device_name, outcome, reason, at) VALUES (1, 'attic', 'skipped', 'offline since 3 Nov 21:14', 1700000000000)"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, path, Migrations); err != nil {
		t.Fatalf("0043 -> 0044: %v", err)
	}
	var reason string
	var since int64
	if err := db.QueryRowContext(ctx, "SELECT reason, since_at FROM backup_run_items").Scan(&reason, &since); err != nil || reason != "offline since 3 Nov 21:14" || since != 0 {
		t.Errorf("item after 0044: %q %d %v; want the old text and no time", reason, since, err)
	}
}

// Why (#409): the time a skipped device went offline is its own value, so the pages can word it in the
// reader's zone; it must come back exactly, and an item without one comes back with a zero time.
func TestBackupRunItemKeepsTheOfflineSince(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "attic", "10.0.0.2")
	since := time.Date(2026, 11, 3, 21, 14, 0, 0, time.UTC)
	r := model.BackupRun{Trigger: model.BackupRunScheduled, StartedAt: ms(5000), Completed: true, Skipped: 2, Items: []model.BackupRunItem{
		{DeviceID: d, DeviceName: "attic", Outcome: model.BackupOutcomeSkipped, Reason: "offline", Since: since, At: ms(5100)},
		{DeviceID: 0, DeviceName: "garage", Outcome: model.BackupOutcomeSkipped, Reason: "never answered", At: ms(5200)},
	}}
	if _, err := s.SaveBackupRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.LastBackupRun(ctx)
	if err != nil || len(got.Items) != 2 {
		t.Fatalf("last: %+v %v", got, err)
	}
	if !got.Items[0].Since.Equal(since) || got.Items[0].Reason != "offline" || !got.Items[1].Since.IsZero() {
		t.Errorf("items = %+v, want the offline time kept and none for the other", got.Items)
	}
}

// Why (#1242): the Activity list shows every stored scheduled run, newest first, so a person sees that the
// scheduler ran and how it went without opening the Backups page. A run that shutdown cut short is history and is
// listed too (its page says so); the missed and rescheduled markers are no runs and never appear. A device's
// Activity lists only the runs that held it, each with that device's own item, so its row can say how the device
// fared rather than the whole fleet.
func TestListBackupRunsNewestFirstWithoutMarkersAndByDevice(t *testing.T) {
	s, _, _ := newStore(t)
	a := mustDevice(t, s, "kitchen", "10.0.0.1")
	b := mustDevice(t, s, "attic", "10.0.0.2")
	if got, err := s.ListBackupRuns(ctx, 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %+v %v, want no run", got, err)
	}
	older, _ := s.SaveBackupRun(ctx, sampleRun(1000, a, true))
	cut, _ := s.SaveBackupRun(ctx, sampleRun(2000, a, false))
	if _, err := s.SaveBackupRun(ctx, model.BackupRun{Trigger: model.BackupRunMissed, StartedAt: ms(2500), Completed: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupRun(ctx, model.BackupRun{Trigger: model.BackupRunRescheduled, StartedAt: ms(2600), Completed: true}); err != nil {
		t.Fatal(err)
	}
	onlyB := model.BackupRun{Trigger: model.BackupRunScheduled, StartedAt: ms(3000), FinishedAt: ms(3500), Completed: true, Tried: 1, OK: 1,
		Items: []model.BackupRunItem{{DeviceID: b, DeviceName: "attic", Outcome: model.BackupOutcomeOK, At: ms(3100)}}}
	newer, _ := s.SaveBackupRun(ctx, onlyB)

	got, err := s.ListBackupRuns(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if ids := runIDs(got); !slices.Equal(ids, []int64{newer, cut, older}) {
		t.Fatalf("runs = %v, want newest first without the markers: %v", ids, []int64{newer, cut, older})
	}
	if got[1].Completed || !got[2].Completed || got[2].OK != 1 || got[2].Failed != 1 || got[2].Skipped != 1 || !got[0].StartedAt.Equal(ms(3000)) {
		t.Errorf("the counts and the cut-short flag must come back as stored: %+v", got)
	}
	for _, r := range got {
		if len(r.Items) != 0 {
			t.Errorf("run %d carries %d items: the unfiltered list needs only the counts", r.ID, len(r.Items))
		}
	}
	if two, err := s.ListBackupRuns(ctx, 0, 2); err != nil || !slices.Equal(runIDs(two), []int64{newer, cut}) {
		t.Errorf("limit 2 = %v (%v), want the two newest", runIDs(two), err)
	}

	ofA, err := s.ListBackupRuns(ctx, a, 10)
	if err != nil || !slices.Equal(runIDs(ofA), []int64{cut, older}) {
		t.Fatalf("runs of kitchen = %v (%v), want only the runs that held it", runIDs(ofA), err)
	}
	for _, r := range ofA {
		if len(r.Items) != 2 || r.Items[0].DeviceID != a || r.Items[1].DeviceID != a || r.Items[1].Outcome != model.BackupOutcomeFailed {
			t.Errorf("run %d items = %+v, want only kitchen's own two", r.ID, r.Items)
		}
	}
	if ofB, err := s.ListBackupRuns(ctx, b, 10); err != nil || !slices.Equal(runIDs(ofB), []int64{newer}) || len(ofB[0].Items) != 1 {
		t.Errorf("runs of attic = %+v (%v), want only the newest with its item", ofB, err)
	}
}

// Why (#1242): the page of one run lists every device with its result and reason. It must come back with its
// items exactly as written; an id that is a marker or unknown is no run (the page answers 404, not an empty run).
func TestBackupRunByIDWithItems(t *testing.T) {
	s, _, _ := newStore(t)
	d := mustDevice(t, s, "kitchen", "10.0.0.1")
	id, err := s.SaveBackupRun(ctx, sampleRun(1000, d, false))
	if err != nil {
		t.Fatal(err)
	}
	marker, _ := s.SaveBackupRun(ctx, model.BackupRun{Trigger: model.BackupRunMissed, StartedAt: ms(2000), Completed: true})
	got, ok, err := s.BackupRun(ctx, id)
	if err != nil || !ok {
		t.Fatalf("run %d: ok=%v err=%v", id, ok, err)
	}
	want := sampleRun(1000, d, false)
	if got.ID != id || got.Completed || got.Tried != 2 || got.OK != 1 || got.Failed != 1 || got.Skipped != 1 ||
		!got.StartedAt.Equal(want.StartedAt) || !got.FinishedAt.Equal(want.FinishedAt) || len(got.Items) != 3 {
		t.Fatalf("run = %+v, want the stored run with its three items", got)
	}
	for i, it := range got.Items {
		w := want.Items[i]
		if it.DeviceName != w.DeviceName || it.Outcome != w.Outcome || it.Reason != w.Reason || !it.At.Equal(w.At) {
			t.Errorf("item %d = %+v, want %+v", i, it, w)
		}
	}
	for _, bad := range []int64{marker, id + 100} {
		if r, ok, err := s.BackupRun(ctx, bad); err != nil || ok {
			t.Errorf("id %d = %+v ok=%v err=%v, want no run", bad, r, ok, err)
		}
	}
}

func runIDs(rs []model.BackupRun) []int64 {
	out := make([]int64, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}
