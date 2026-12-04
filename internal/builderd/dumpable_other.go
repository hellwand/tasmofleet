//go:build !linux

package builderd

import "errors"

// hideFromBuilds has no counterpart outside Linux, so the builder refuses to start there rather than leave its
// token readable to the build code it runs (dumpable_linux.go).
func hideFromBuilds() error {
	return errors.New("builderd: runs only on Linux: it cannot hide its token from build processes here")
}
