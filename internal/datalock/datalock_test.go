//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package datalock

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Why: two servers on one data directory share one database and one MQTT
// client id; the second knocks the first off the broker (#1552). The refusal
// must come from the kernel lock, which a separate open file description
// conflicts with even inside this process, and it must say who holds it.
func TestSecondAcquireIsRefusedAndNamesTheHolder(t *testing.T) {
	dir := t.TempDir()
	release, unsupported, err := Acquire(dir)
	if err != nil || unsupported {
		t.Fatalf("first Acquire: unsupported=%v err=%v", unsupported, err)
	}
	defer release()

	_, _, err = Acquire(dir)
	if !errors.Is(err, ErrHeld) {
		t.Fatalf("second Acquire must be refused with ErrHeld, got %v", err)
	}
	for _, want := range []string{dir, "pid " + strconv.Itoa(os.Getpid())} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q: the operator needs the directory and the holder", err, want)
		}
	}
}

// Why: a restart, or a crash followed by a restart, must always get the lock
// back; the file stays on disk but only the kernel lock counts.
func TestAcquireSucceedsAgainAfterRelease(t *testing.T) {
	dir := t.TempDir()
	release, _, err := Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release() // idempotent

	again, _, err := Acquire(dir)
	if err != nil {
		t.Fatalf("a released lock must be free again: %v", err)
	}
	again()
	if _, err := os.Stat(filepath.Join(dir, LockFile)); err != nil {
		t.Errorf("the lock file is never deleted (a delete would let two servers hold different inodes): %v", err)
	}
}

// Why: a pid left in the file by a crashed server must not be reported as a
// holder; the file is only read while the lock is held.
func TestStalePidInTheFileDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, LockFile), []byte("424242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	release, _, err := Acquire(dir)
	if err != nil {
		t.Fatalf("a leftover file without a lock must not refuse: %v", err)
	}
	defer release()
	if b, _ := os.ReadFile(filepath.Join(dir, LockFile)); strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Errorf("the file must carry the current pid for the next refusal, got %q", b)
	}
}

// Why: Unraid's /mnt/user is FUSE and may not support flock at all; a server
// that refuses to start there would be worse than the bug being fixed.
func TestUnsupportedLockingStartsWithoutALock(t *testing.T) {
	for _, errno := range []error{syscall.ENOLCK, syscall.EOPNOTSUPP, syscall.ENOSYS} {
		old := flock
		flock = func(int, int) error { return errno }
		release, unsupported, err := Acquire(t.TempDir())
		flock = old
		if err != nil || !unsupported || release == nil {
			t.Fatalf("%v: err=%v unsupported=%v release nil=%v", errno, err, unsupported, release == nil)
		}
		release()
	}
}

// Why: any other flock failure is unknown and must fail closed.
func TestOtherLockErrorsRefuse(t *testing.T) {
	old := flock
	flock = func(int, int) error { return syscall.EIO }
	defer func() { flock = old }()
	if _, _, err := Acquire(t.TempDir()); err == nil || errors.Is(err, ErrHeld) {
		t.Fatalf("an unknown error must refuse, but not as ErrHeld: %v", err)
	}
}

// Why: a bind mount that Docker created as root is the usual first-start
// failure; the error must name the file so the operator can fix it.
func TestMissingDirNamesTheLockFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	_, _, err := Acquire(dir)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, LockFile)) {
		t.Fatalf("error must name the lock file: %v", err)
	}
}

// Why: a holder that has locked but not yet written its pid (or a file that
// something else truncated) must still be refused, with an honest message.
func TestHeldWithoutPidSaysUnknown(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, LockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // test file
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	_, _, err = Acquire(dir)
	if !errors.Is(err, ErrHeld) || !strings.Contains(err.Error(), "pid unknown") {
		t.Fatalf("got %v", err)
	}
}
