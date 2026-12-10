package app

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// Why (#33): Docker creates a missing bind-mount source as root, so the non-root
// image user cannot write to /data. That must stop the start with a message that
// names the directory, the uid and the README, not the opaque secretbox error.
func TestCheckDataDirWritableExplainsBindMountPermissions(t *testing.T) {
	if os.Getuid() == 0 {
		t.Fatal("run as a non-root user: root ignores directory permissions, so this check cannot be exercised")
	}
	dir := t.TempDir()
	if err := checkDataDirWritable(dir); err != nil {
		t.Fatalf("writable dir refused: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // let TempDir remove it
	err := checkDataDirWritable(dir)
	if err == nil {
		t.Fatal("read-only data dir accepted")
	}
	for _, want := range []string{"data dir " + dir + " is not writable by uid " + strconv.Itoa(os.Getuid()), "README (bind mounts)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
