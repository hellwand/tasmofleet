package builderd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// Runner runs one command of a build (git clone, pio run) in dir with exactly env, and writes its stdout and
// stderr to out. It returns when the command and everything it started are gone; a cancelled or expired ctx
// kills them.
type Runner interface {
	Run(ctx context.Context, dir string, argv, env []string, out io.Writer) error
}

// waitDelay bounds how long Run waits for the output pipe after the command exited or ctx ended: a stray
// process that holds the pipe cannot keep a build open.
const waitDelay = 5 * time.Second

// ExecRunner runs commands as child processes in their own process group. pio starts compilers and its own
// helpers; killing only the direct child would leave them writing into /cache, so cancel, timeout and the end
// of the command all kill the whole group.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, dir string, argv, env []string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: argv is built by builderd from validated values
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	// The group outlives its leader while a member runs: whatever pio left behind goes now. ESRCH (the group
	// is already empty) is the normal case, so the result is not checked.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	// ErrWaitDelay without a cancel means the command itself exited 0 and only a leftover held the output
	// pipe; that leftover is killed above, so the command succeeded.
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return nil
	}
	return err
}
