// Package datalock keeps two servers off one data directory. A second
// `tasmofleet serve` on the same DATA_DIR shares the database and takes the
// live server's MQTT client id, which knocks the live one off the broker, and
// it starts background jobs before its listener fails (#1552).
//
// The lock is an exclusive, non-blocking flock on <data dir>/tasmofleet.lock.
// The kernel drops it when the process ends, whatever the reason, so a crash
// leaves no stale lock; the file itself is never deleted (a delete would let
// two servers lock two different inodes). Only serve takes it: the CLI
// commands run beside the server on purpose.
package datalock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// LockFile is the name of the lock file inside the data directory.
const LockFile = "tasmofleet.lock"

// ErrHeld is wrapped by the error Acquire returns when another process holds the lock.
var ErrHeld = errors.New("data directory is locked")

var (
	errWouldBlock  = errors.New("lock is held")
	errUnsupported = errors.New("file locking is not supported here")
)

// heldError is the refusal. pid is 0 when the holder has not written it yet.
type heldError struct {
	dir string
	pid int
}

func (e *heldError) Error() string {
	who := "pid unknown"
	if e.pid > 0 {
		// The pid is from the holder's PID namespace (pid 1 inside a container).
		who = "pid " + strconv.Itoa(e.pid)
	}
	return fmt.Sprintf("another TasmoFleet server is already running on %s (%s)", e.dir, who)
}

func (e *heldError) Is(target error) bool { return target == ErrHeld }

// Acquire takes the lock of dir. On success it returns the release function
// (idempotent; the lock is also freed when the process ends). When the file
// system cannot lock at all (some FUSE shares, platforms without flock) it
// returns a no-op release and unsupported=true, and the caller starts anyway
// after a warning. When another process holds the lock the error satisfies
// errors.Is(err, ErrHeld) and names the directory and the holder's pid.
func Acquire(dir string) (release func(), unsupported bool, err error) {
	path := filepath.Join(dir, LockFile)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // <data dir>/tasmofleet.lock, operator configuration
	if err != nil {
		return nil, false, fmt.Errorf("cannot open lock file %s as uid %d (is the data dir writable for that user?): %w", path, os.Getuid(), err)
	}
	switch err := tryLock(f); {
	case err == nil:
	case errors.Is(err, errWouldBlock):
		pid := readPID(f)
		_ = f.Close()
		return nil, false, &heldError{dir: dir, pid: pid}
	case errors.Is(err, errUnsupported):
		_ = f.Close()
		return func() {}, true, nil
	default:
		_ = f.Close()
		return nil, false, fmt.Errorf("cannot lock %s: %w", path, err)
	}
	// The pid is only for the refusal message; the lock is the truth.
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	var once sync.Once
	// The closure keeps f referenced, so its finalizer cannot close it and drop the lock.
	return func() { once.Do(func() { _ = f.Close() }) }, false, nil
}

func readPID(f *os.File) int {
	b := make([]byte, 32)
	n, _ := f.ReadAt(b, 0)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
