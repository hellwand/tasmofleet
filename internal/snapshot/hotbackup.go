package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Hot backup for Home Assistant (#444). The Supervisor packs /data while TasmoFleet runs, and a database file that is
// read while it is written can come out torn. So the Supervisor calls BeginHotBackup before it packs and EndHotBackup
// afterwards, and the backup holds a consistent copy next to the live files.
//
// At the next start FinishHotBackup must tell two cases apart that both find such a copy:
//   - the data directory was restored from a backup: the copy is the good one and replaces the live database;
//   - the process ended between the two calls: the live database is newer and must stay.
//
// The difference is the marker file: config.yaml excludes it from the backup, so only the directory the backup was
// taken from has it.
//
// The Supervisor also packs a stopped app, without calling BeginHotBackup: its files are consistent as they are. But a
// copy left over from a backup that was cut off (the Supervisor was restarted while it packed) would be packed as well,
// without its marker, and replace the newer database at the restore. So a leftover must not live long: the server
// removes it when it stops, and while it runs once it is older than hotMaxAge. What remains is a server that is killed
// within that time after a backup that was cut off, and is still down at the next one: a restore then goes back to the
// copy, up to hotMaxAge too far.
const (
	// HotDirName is the folder of the copy inside the data directory.
	HotDirName = "ha-backup"
	// HotMarkerName is the marker inside HotDirName. deploy/homeassistant/tasmofleet/config.yaml excludes it (a test
	// compares the two).
	HotMarkerName = "not-in-the-backup"

	dbName = "tasmofleet.db"

	// hotMaxAge is longer than the Supervisor needs to pack one app's data.
	hotMaxAge = time.Hour
)

// CopyDB writes a consistent copy of the database src to dst, which must not exist (store.CopyDatabase).
type CopyDB func(ctx context.Context, src, dst string) error

// BeginHotBackup puts the marker and then a fresh copy of the database into <dataDir>/ha-backup.
func BeginHotBackup(ctx context.Context, dataDir string, copyDB CopyDB) error {
	dir := filepath.Join(dataDir, HotDirName)
	// A copy without a marker comes from a restore, and the server that is starting has not taken it yet. It is the only
	// good one: the live files are torn.
	if has, marked, err := hotState(dir); err != nil {
		return err
	} else if has && !marked {
		return errors.New("hot backup: the app has not finished starting after a restore, try again later")
	}
	if err := EndHotBackup(dataDir); err != nil { // left over from a backup that was cut off
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("hot backup: %w", err)
	}
	// The marker is first: a copy without it would replace the live database at the next start.
	if err := os.WriteFile(filepath.Join(dir, HotMarkerName), nil, 0o600); err != nil {
		return fmt.Errorf("hot backup: %w", err)
	}
	if err := syncDir(dir); err != nil { // also after a power loss
		return fmt.Errorf("hot backup: %w", err)
	}
	part := filepath.Join(dir, dbName+".part")
	if err := copyDB(ctx, filepath.Join(dataDir, dbName), part); err != nil {
		return errors.Join(fmt.Errorf("hot backup: %w", err), EndHotBackup(dataDir))
	}
	if err := errors.Join(os.Chmod(part, 0o600), os.Rename(part, filepath.Join(dir, dbName))); err != nil {
		return errors.Join(fmt.Errorf("hot backup: %w", err), EndHotBackup(dataDir))
	}
	return nil
}

// syncDir makes the entries of a folder durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // our folder in the data directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// hotState says whether there is a copy and whether the marker is next to it.
func hotState(dir string) (has, marked bool, err error) {
	_, dbErr := os.Lstat(filepath.Join(dir, dbName))
	_, markerErr := os.Lstat(filepath.Join(dir, HotMarkerName))
	for _, err := range []error{dbErr, markerErr} {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, false, fmt.Errorf("hot backup: %w", err)
		}
	}
	return dbErr == nil, markerErr == nil, nil
}

// CloseHotBackup ends a backup for the Supervisor. It fails when the copy is gone: the app was restarted while its data
// was packed, so the backup may hold live files that no copy replaces.
func CloseHotBackup(dataDir string) error {
	has, _, err := hotState(filepath.Join(dataDir, HotDirName))
	if err != nil {
		return err
	}
	if !has {
		return errors.New("hot backup: the database copy is gone, the app was restarted during the backup; make a new backup")
	}
	return EndHotBackup(dataDir)
}

// DropStaleHotBackup removes a copy whose backup must have been cut off. The server calls it while it runs.
func DropStaleHotBackup(dataDir string, now time.Time) (dropped bool, err error) {
	st, err := os.Stat(filepath.Join(dataDir, HotDirName, HotMarkerName))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hot backup: %w", err)
	}
	if now.Sub(st.ModTime()) < hotMaxAge {
		return false, nil
	}
	return true, EndHotBackup(dataDir)
}

// EndHotBackup removes the copy, and the marker after it.
func EndHotBackup(dataDir string) error {
	dir := filepath.Join(dataDir, HotDirName)
	for _, name := range []string{dbName, dbName + ".part"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("hot backup: %w", err)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("hot backup: %w", err)
	}
	return nil
}

// FinishHotBackup runs at start, before the database is opened and with the data directory's lock held. It returns true
// when the data directory comes from a hot backup and the copy is now the database. check refuses a damaged copy
// (store.CheckDatabase); then nothing is changed and the start fails, because which file is right is a person's call.
func FinishHotBackup(ctx context.Context, dataDir string, check func(ctx context.Context, path string) error) (restored bool, err error) {
	dir := filepath.Join(dataDir, HotDirName)
	db := filepath.Join(dir, dbName)
	has, marked, err := hotState(dir)
	if err != nil {
		return false, err
	}
	if !has || marked {
		return false, EndHotBackup(dataDir)
	}
	if err := check(ctx, db); err != nil {
		if ctx.Err() != nil { // stopped while it was checked; that says nothing about the copy
			return false, fmt.Errorf("hot backup: %w", err)
		}
		return false, fmt.Errorf("the database copy in the restored backup is damaged (%s): %w", db, err)
	}
	live := filepath.Join(dataDir, dbName)
	// The log files go first: they belong to the live database and would be replayed into the copy.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(live + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("hot backup: %w", err)
		}
	}
	if err := os.Rename(db, live); err != nil {
		return false, fmt.Errorf("hot backup: %w", err)
	}
	return true, EndHotBackup(dataDir)
}
