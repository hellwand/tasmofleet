package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
)

// CopyDatabase writes a consistent copy of the database file src to dst while a server may be writing to it. Unlike Open
// it creates and migrates nothing: it is for a command that runs beside the server.
func CopyDatabase(ctx context.Context, src, dst string) error {
	db, err := openExisting(src)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // the copy is complete or has failed by now
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("store: copy %s: %w", src, err)
	}
	return nil
}

// openExisting is openDB for a file that must be there: SQLite would create an empty one.
func openExisting(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return openDB(path)
}

// CheckDatabase returns an error when the file is no SQLite database or a damaged one.
func CheckDatabase(ctx context.Context, path string) error {
	db, err := openExisting(path)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // nothing was written
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&res); err != nil {
		return fmt.Errorf("store: check %s: %w", path, err)
	}
	if res != "ok" {
		return fmt.Errorf("store: check %s: %s", path, res)
	}
	return nil
}
