//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/datalock"
)

// Why: a second `tasmofleet` in the container (no arguments means serve) took
// the live server's MQTT client id and ran its background jobs (#1552). It
// must refuse before the store, the key or the broker are touched, while the
// CLI commands that are meant to run beside the server keep working.
func TestServeRefusesWhileAnotherServerHoldsTheDataDir(t *testing.T) {
	dir := t.TempDir()
	release, _, err := datalock.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	t.Setenv("TASMOFLEET_DATA_DIR", dir)
	t.Setenv("TASMOFLEET_AUTH_MODE", "local")
	t.Setenv("TASMOFLEET_ALLOW_INSECURE_HTTP", "true")
	t.Setenv("TASMOFLEET_DEVICE_NETWORKS", "192.0.2.0/24")
	t.Setenv("TASMOFLEET_LISTEN", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = run(ctx, []string{"serve"}, strings.NewReader(""), &strings.Builder{})
	if !errors.Is(err, datalock.ErrHeld) {
		t.Fatalf("serve beside a running server must be refused: %v", err)
	}
	if !strings.Contains(err.Error(), "sessions revoke") {
		t.Errorf("the refusal must say that CLI commands still work: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != datalock.LockFile {
			t.Errorf("%s exists: the refused server opened the store before it checked the lock", e.Name())
		}
	}

	// The CLI works beside the server: a lock that also covered it would lock
	// the operator out of break-glass recovery (docs/runbooks/emergency-access.md).
	if out, err := cli(t, dir, "", "user", "list"); err != nil {
		t.Fatalf("user list beside a held lock: %v\n%s", err, out)
	}
}
