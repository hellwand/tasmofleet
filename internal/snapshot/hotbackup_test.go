package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// files is the content of every file below dir.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		m[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fakeCopy(_ context.Context, _, dst string) error {
	return os.WriteFile(dst, []byte("consistent"), 0o644)
}

func fine(context.Context, string) error { return nil }

// pack is the Supervisor's part: everything in the data directory except what config.yaml excludes.
func pack(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	for name, body := range files(t, from) {
		if name != filepath.Join(HotDirName, HotMarkerName) {
			write(t, filepath.Join(to, name), body)
		}
	}
	return to
}

// Why (#444): the two directories look almost the same at the next start, and the wrong choice loses data in both. After
// a restore the live files are torn and the copy must win; after a crash in the middle of a backup the live database is
// newer and must stay.
func TestARestoredDirectoryUsesTheCopyAndACrashedOneDoesNot(t *testing.T) {
	t.Parallel()
	live := t.TempDir()
	write(t, filepath.Join(live, "tasmofleet.db"), "live")
	write(t, filepath.Join(live, "tasmofleet.db-wal"), "log")
	write(t, filepath.Join(live, "tasmofleet.db-shm"), "index")
	write(t, filepath.Join(live, "secret.key"), "key")
	if err := BeginHotBackup(t.Context(), live, fakeCopy); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(live, HotDirName, "tasmofleet.db")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the copy holds sealed passwords and must be private: %v %v", st, err)
	}
	restored := pack(t, live)

	if used, err := FinishHotBackup(t.Context(), restored, fine); err != nil || !used {
		t.Fatalf("restored directory: %v %v", used, err)
	}
	if got := files(t, restored); len(got) != 2 || got["tasmofleet.db"] != "consistent" || got["secret.key"] != "key" {
		t.Errorf("after the restore: %v", got)
	}
	if used, err := FinishHotBackup(t.Context(), live, fine); err != nil || used {
		t.Fatalf("crashed directory: %v %v", used, err)
	}
	if got := files(t, live); len(got) != 4 || got["tasmofleet.db"] != "live" || got["tasmofleet.db-wal"] != "log" {
		t.Errorf("after the crash: %v", got)
	}
	// The normal case: nothing there, nothing done.
	if used, err := FinishHotBackup(t.Context(), live, fine); err != nil || used {
		t.Errorf("normal start: %v %v", used, err)
	}
}

// Why: a damaged copy must not replace the database, and a person must be able to look at both files.
func TestADamagedCopyChangesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "tasmofleet.db"), "live")
	write(t, filepath.Join(dir, "tasmofleet.db-wal"), "log")
	write(t, filepath.Join(dir, HotDirName, "tasmofleet.db"), "broken")
	before := files(t, dir)
	used, err := FinishHotBackup(t.Context(), dir, func(context.Context, string) error { return errors.New("not a database") })
	if used || err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("%v %v", used, err)
	}
	// Stopping the app during the check must not call the backup damaged.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if used, err := FinishHotBackup(stopped, dir, func(ctx context.Context, _ string) error { return ctx.Err() }); used || !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "damaged") {
		t.Errorf("%v %v", used, err)
	}
	if after := files(t, dir); len(after) != len(before) || after["tasmofleet.db"] != "live" {
		t.Errorf("changed: %v", after)
	}
}

// Why: a copy that failed half way must fail the backup and leave nothing that a later start could take for a good one.
// The marker is there before the copy is, whatever happens in between.
func TestAFailedCopyLeavesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	boom := errors.New("disk full")
	err := BeginHotBackup(t.Context(), dir, func(_ context.Context, _, dst string) error {
		if _, err := os.Stat(filepath.Join(dir, HotDirName, HotMarkerName)); err != nil {
			t.Error("the copy starts before the marker is there")
		}
		write(t, dst, "half")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("left over: %v", got)
	}
	// A copy left from a backup that was cut off is replaced, and the end removes everything.
	write(t, filepath.Join(dir, HotDirName, "tasmofleet.db"), "old")
	write(t, filepath.Join(dir, HotDirName, HotMarkerName), "")
	if err := BeginHotBackup(t.Context(), dir, fakeCopy); err != nil {
		t.Fatal(err)
	}
	if got := files(t, dir); got[filepath.Join(HotDirName, "tasmofleet.db")] != "consistent" {
		t.Errorf("%v", got)
	}
	if err := CloseHotBackup(dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("left over: %v %v", entries, err)
	}
}

// Why (#444): the Supervisor packs a stopped app without a fresh copy, but it packs a leftover one without its marker, and
// a restore would then replace the newer database with it. A leftover must be gone soon, and a running backup must not
// lose its copy.
func TestALeftoverCopyIsDroppedAndARunningBackupKeepsIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "tasmofleet.db"), "live")
	if dropped, err := DropStaleHotBackup(dir, time.Now()); dropped || err != nil {
		t.Errorf("nothing there: %v %v", dropped, err)
	}
	if err := BeginHotBackup(t.Context(), dir, fakeCopy); err != nil {
		t.Fatal(err)
	}
	if dropped, err := DropStaleHotBackup(dir, time.Now().Add(59*time.Minute)); dropped || err != nil {
		t.Errorf("a running backup: %v %v", dropped, err)
	}
	if dropped, err := DropStaleHotBackup(dir, time.Now().Add(61*time.Minute)); !dropped || err != nil {
		t.Errorf("a leftover: %v %v", dropped, err)
	}
	write(t, filepath.Join(dir, "tasmofleet.db"), "newer")
	restored := pack(t, dir)
	if used, err := FinishHotBackup(t.Context(), restored, fine); used || err != nil || files(t, restored)["tasmofleet.db"] != "newer" {
		t.Errorf("the leftover replaced the newer database: %v %v", used, err)
	}
	// The copy vanished under a backup that is still packed: that backup may hold torn files only, so it must fail.
	if err := CloseHotBackup(dir); err == nil {
		t.Error("the backup ends well without its copy")
	}
}

// Why: a backup that begins while the first start after a restore still checks the copy would delete the only good
// database and copy the torn one.
func TestABackupDoesNotTouchARestoredCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "tasmofleet.db"), "torn")
	write(t, filepath.Join(dir, HotDirName, "tasmofleet.db"), "good")
	if err := BeginHotBackup(t.Context(), dir, fakeCopy); err == nil {
		t.Error("the backup began")
	}
	if got := files(t, dir)[filepath.Join(HotDirName, "tasmofleet.db")]; got != "good" {
		t.Errorf("the restored copy is %q", got)
	}
}

// Why: the whole decision hangs on the Supervisor leaving out exactly this file, and the Supervisor ignores a pattern
// that matches nothing without a word.
func TestConfigExcludesTheMarker(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../deploy/homeassistant/tasmofleet/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	for _, want := range []string{
		`  - "*/tmp/*"`, `  - "*/.tmp-*"`, `  - "*/.snapshot-*"`, // scratch that vanishes while it is packed
		"backup: hot", `  - "*/` + HotDirName + "/" + HotMarkerName + `"`,
		"backup_pre: /usr/local/bin/tasmofleet db snapshot", "backup_post: /usr/local/bin/tasmofleet db snapshot --remove",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("config.yaml lacks %q", want)
		}
	}
}
