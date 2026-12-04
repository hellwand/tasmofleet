package builderd

import (
	"fmt"
	"syscall"
)

// hideFromBuilds marks the builder process as not dumpable. Build code (a profile's extra_scripts, the compiler,
// PlatformIO's platform packages) runs as the same user as the builder, and a process of the same user may read
// /proc/<pid>/environ and /proc/<pid>/mem of another one: the token sits in the builder's environment and memory,
// whatever the children's own environment holds (ChildEnv). For a process that is not dumpable the kernel allows
// that access, ptrace included, only with CAP_SYS_PTRACE, which the builder's user does not have. The flag holds
// for the builder's lifetime (it never calls exec or setuid on itself); children get it reset by their exec, so
// it covers the builder and not the build.
func hideFromBuilds() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return fmt.Errorf("builderd: prctl(PR_SET_DUMPABLE, 0): %w", errno)
	}
	return nil
}
