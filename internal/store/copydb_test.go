package store

import (
	"os"
	"path/filepath"
	"testing"
)

// Why (#444): the copy is made beside the running server. It must hold what the server just wrote (still in the
// write-ahead log), and asking for a database that is not there must not create an empty one, which would then be backed up
// as if it were the data.
func TestCopyDatabaseBesideAnOpenStore(t *testing.T) {
	s, src, _ := newStore(t)
	dir := t.TempDir()
	if _, err := s.db.ExecContext(t.Context(), `CREATE TABLE hot (v TEXT); INSERT INTO hot VALUES ('just written')`); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "copy.db")
	if err := CopyDatabase(t.Context(), src, dst); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatabase(t.Context(), dst); err != nil {
		t.Error(err)
	}
	c, err := openDB(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var v string
	if err := c.QueryRowContext(t.Context(), `SELECT v FROM hot`).Scan(&v); err != nil || v != "just written" {
		t.Errorf("%q %v", v, err)
	}
	if err := CopyDatabase(t.Context(), src, dst); err == nil {
		t.Error("an existing file was overwritten")
	}
	missing := filepath.Join(dir, "missing.db")
	if err := CopyDatabase(t.Context(), missing, filepath.Join(dir, "x.db")); err == nil {
		t.Error("a missing database was copied")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("asking created the database")
	}
	broken := filepath.Join(dir, "broken.db")
	if err := os.WriteFile(broken, []byte("this is no database at all, only some text that is long enough to be read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatabase(t.Context(), broken); err == nil {
		t.Error("a text file passed as a database")
	}
}
