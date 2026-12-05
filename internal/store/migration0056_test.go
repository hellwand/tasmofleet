package store

import (
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
)

// migrateSeeded builds a database with every migration before first, runs seed on it, then the migrations from first
// on, and returns the opened store.
func migrateSeeded(t *testing.T, first string, seed ...string) *SQLite {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) //nolint:errcheck // temp DB
	old := fstest.MapFS{}
	entries, err := fs.ReadDir(Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= first {
			continue
		}
		b, err := fs.ReadFile(Migrations, "migrations/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		old["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := migrate(db, path, old); err != nil {
		t.Fatal(err)
	}
	for _, q := range seed {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := migrate(db, path, Migrations); err != nil {
		t.Fatalf("before %s -> current: %v", first, err)
	}
	return &SQLite{db: db, now: time.Now}
}

// Why (#898): 0.55.0 adds the follow switch and the reported source of a build. Every profile an admin made with
// 0.54.x must keep behaving as before the upgrade (follow off: nothing is built on its own), and every old build must
// read as one without a reported source (empty commit and version, not some invented value the build page would show
// as fact). The new rows a following profile and a development build need must fit, and follow takes 0 or 1 only.
func TestMigration0056KeepsOldProfilesStillAndOldBuildsWithoutSource(t *testing.T) {
	s := migrateSeeded(t, "0056",
		`INSERT INTO build_profiles (id, name, kind, chip_family, env, tasmota_tag, created_at, updated_at) VALUES (1, 'plugs', 'files', 'esp8266', 'tasmota', 'v15.0.1', 1, 1)`,
		`INSERT INTO firmware_builds (id, profile_id, profile_name, inputs_sha256, tasmota_tag, env, state, started_at) VALUES (7, 1, 'plugs', 'ab', 'v15.0.1', 'tasmota', 'succeeded', 1)`)

	p, err := s.BuildProfile(ctx, 1)
	if err != nil || p.FollowReleases {
		t.Fatalf("old profile = %+v, %v; it must not start following releases with the upgrade", p, err)
	}
	b, err := s.FirmwareBuild(ctx, 7)
	if err != nil || b.SourceCommit != "" || b.SourceVersion != "" {
		t.Fatalf("old build = %+v, %v; it must read without a reported source", b, err)
	}

	for _, q := range []string{
		`INSERT INTO build_profiles (name, kind, chip_family, env, tasmota_tag, follow_releases, created_at, updated_at) VALUES ('kitchen', 'files', 'esp32', 'tasmota32', 'v15.0.1', 1, 1, 1)`,
		`INSERT INTO firmware_builds (profile_id, profile_name, inputs_sha256, tasmota_tag, env, state, source_commit, source_version, started_at)
			VALUES (1, 'plugs', 'ab', 'development', 'tasmota', 'succeeded', '0123456789abcdef0123456789abcdef01234567', '16.0.0.1', 1)`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE build_profiles SET follow_releases = 2 WHERE id = 1`); err == nil {
		t.Error("the schema accepted follow_releases = 2; the switch is on or off")
	}
}
