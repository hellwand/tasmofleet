//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package datalock

import "os"

// No flock here (Windows, Solaris, AIX): Acquire reports "unsupported" and
// protects nothing. The supported platforms are the Linux image and the Unix desktops.
func tryLock(*os.File) error { return errUnsupported }
