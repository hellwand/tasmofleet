package builderd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The runner tests start real processes: the test binary itself, re-executed as a helper (no network, no
// tool needed). helperMode "parent" starts a grandchild, writes both pids to the file in BUILDERD_PIDS, then
// sleeps (or exits at once with "parent-exit"; "parent-exit-pipe" also hands the grandchild its output
// pipe); "sleep" just sleeps.
const helperEnv = "BUILDERD_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "sleep":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "read-environ":
		// a build process trying the builder's environment, where the token sits (dumpable_linux_test.go)
		_, err := os.ReadFile(filepath.Join("/proc", os.Getenv("BUILDERD_TARGET"), "environ"))
		switch {
		case err == nil:
			fmt.Fprint(os.Stderr, "readable")
		case errors.Is(err, fs.ErrPermission):
			fmt.Fprint(os.Stderr, "denied")
		default:
			fmt.Fprint(os.Stderr, err)
		}
		os.Exit(0)
	case "parent", "parent-exit", "parent-exit-pipe":
		gc := exec.Command(os.Args[0])
		gc.Env = append(os.Environ(), helperEnv+"=sleep")
		if os.Getenv(helperEnv) == "parent-exit-pipe" {
			gc.Stdout, gc.Stderr = os.Stdout, os.Stderr
		}
		if err := gc.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		pids := fmt.Sprintf("%d %d", os.Getpid(), gc.Process.Pid)
		if err := os.WriteFile(os.Getenv("BUILDERD_PIDS"), []byte(pids), 0o600); err != nil {
			os.Exit(2)
		}
		if os.Getenv(helperEnv) == "parent" {
			time.Sleep(time.Minute)
		}
		os.Exit(0)
	}
}

// gone reports whether pid no longer runs (missing, or a zombie waiting for its reaper).
func gone(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] == 'Z' || s[i+2] == 'X'
}

func readPids(t *testing.T, path string) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && len(bytes.Fields(b)) == 2 {
			var pids []int
			for _, f := range bytes.Fields(b) {
				n, err := strconv.Atoi(string(f))
				if err != nil {
					t.Fatal(err)
				}
				pids = append(pids, n)
			}
			return pids
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the helper did not write its pids")
	return nil
}

func assertGone(t *testing.T, pids []int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if gone(pids[0]) && gone(pids[1]) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("processes %v still run: the process group was not killed", pids)
}

func helperRun(ctx context.Context, t *testing.T, mode string) ([]int, time.Duration, error) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pids")
	env := append(os.Environ(), helperEnv+"="+mode, "BUILDERD_PIDS="+pidFile)
	errc := make(chan error, 1)
	start := time.Now()
	go func() { errc <- ExecRunner{}.Run(ctx, t.TempDir(), []string{os.Args[0]}, env, io.Discard) }()
	pids := readPids(t, pidFile)
	t.Cleanup(func() {
		for _, p := range pids {
			if pr, err := os.FindProcess(p); err == nil {
				_ = pr.Kill() // safety net only; the assertions below decide
			}
		}
	})
	select {
	case err := <-errc:
		return pids, time.Since(start), err
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
		return nil, 0, nil
	}
}

// Cancelling a build (DELETE) must kill pio and every compiler it started: an orphan would keep a core busy
// and keep writing into the shared /cache after the build is reported cancelled.
func TestCancelKillsTheProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	pids, took, err := helperRun(ctx, t, "parent")
	if err == nil {
		t.Fatal("a cancelled run returned no error")
	}
	if took > 15*time.Second {
		t.Fatalf("Run took %v after the cancel", took)
	}
	assertGone(t, pids)
}

// The build timeout ends the whole group the same way.
func TestTimeoutKillsTheProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	pids, _, err := helperRun(ctx, t, "parent")
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("Run = %v, ctx %v", err, ctx.Err())
	}
	assertGone(t, pids)
}

// A command that exits but leaves a background process behind must not leave it running either.
func TestLeftoversAreKilledWhenTheCommandEnds(t *testing.T) {
	pids, _, err := helperRun(context.Background(), t, "parent-exit")
	if err != nil {
		t.Fatalf("Run = %v", err)
	}
	assertGone(t, pids)
}

// A command that exits 0 while a leftover still holds its output pipe succeeded: pio finished and its log says
// so. Reporting that build as failed would blame the profile for a stray helper; the leftover is still killed.
func TestLeftoverHoldingTheOutputDoesNotFailTheCommand(t *testing.T) {
	pids, _, err := helperRun(context.Background(), t, "parent-exit-pipe")
	if err != nil {
		t.Fatalf("Run = %v, want nil: the command itself exited 0", err)
	}
	assertGone(t, pids)
}
