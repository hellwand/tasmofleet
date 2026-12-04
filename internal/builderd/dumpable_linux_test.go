package builderd

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// Build code (a profile's extra_scripts, the compiler, PlatformIO's platform packages) runs as the same user as
// the builder. Leaving the token out of the child's environment is not enough: a process of the same user may read
// /proc/<pid>/environ of another one, and the builder's environment is where the token sits. With it a build
// script could start further builds and read every image and log. So once New has run, a process started the way a
// build is started (ExecRunner, same user) must be refused the builder's environment.
func TestBuildProcessCannotReadTheBuildersEnvironment(t *testing.T) {
	newHarness(t, nil)
	dumpable, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_GET_DUMPABLE, 0, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	if dumpable != 0 {
		t.Errorf("after New the builder is dumpable (%d): a build process of the same user can read its /proc entries", dumpable)
	}
	if os.Geteuid() == 0 {
		// root holds CAP_SYS_PTRACE and reads every process; the image never runs builds as root (USER 65532)
		t.Log("running as root: only the dumpable flag is checked, not the read by a build process")
		return
	}
	var out bytes.Buffer
	env := []string{helperEnv + "=read-environ", "BUILDERD_TARGET=" + strconv.Itoa(os.Getpid())}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := (ExecRunner{}).Run(ctx, t.TempDir(), []string{os.Args[0]}, env, &out); err != nil {
		t.Fatalf("helper: %v (%s)", err, out.String())
	}
	if out.String() != "denied" {
		t.Fatalf("a build process reading the builder's /proc/<pid>/environ got %q, want denied", out.String())
	}
}
