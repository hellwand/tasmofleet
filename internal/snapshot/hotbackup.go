package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// taken from has it. A backup of a stopped app has neither, and its database files are consistent as they are.
const (
	// HotDirName is the folder of the copy inside the data directory.
	HotDirName = "ha-backup"
	// HotMarkerName is the marker inside HotDirName. deploy/homeassistant/tasmofleet/config.yaml excludes it (a test
	// compares the two).
	HotMarkerName = "not-in-the-backup"

	dbName = "tasmofleet.db"
)

// CopyDB writes a consistent copy of the database src to dst, which must not exist (store.CopyDatabase).
type CopyDB func(ctx context.Context, src, dst string) error

// BeginHotBackup puts the marker and then a fresh copy of the database into <dataDir>/ha-backup.
func BeginHotBackup(ctx context.Context, dataDir string, copyDB CopyDB) error {
	if err := EndHotBackup(dataDir); err != nil { // left over from a backup that was cut off
		return err
	}
	dir := filepath.Join(dataDir, HotDirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("hot backup: %w", err)
	}
	// The marker is first: a copy without it would replace the live database at the next start.
	if err := os.WriteFile(filepath.Join(dir, HotMarkerName), nil, 0o600); err != nil {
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
	_, dbErr := os.Lstat(db)
	_, markerErr := os.Lstat(filepath.Join(dir, HotMarkerName))
	for _, err := range []error{dbErr, markerErr} {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("hot backup: %w", err)
		}
	}
	if dbErr != nil || markerErr == nil {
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
