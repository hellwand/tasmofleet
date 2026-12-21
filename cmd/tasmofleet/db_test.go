//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/datalock"
	"github.com/hellwand/tasmofleet/internal/snapshot"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Why (#444): Home Assistant calls these commands around a backup of the running app, so they must work while the server
// holds the data directory, and a restored directory must start with the copy: the account that only the copy knows
// is there afterwards. The marker file is what the Supervisor leaves out of the backup.
func TestDBSnapshotRoundTripBesideTheServer(t *testing.T) {
	dir := t.TempDir()
	mustCLI(t, dir, cliPassword+"\n", "user", "add", "--role", "admin", "Alice")
	release, _, err := datalock.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustCLI(t, dir, "", "db", "snapshot")
	copied := filepath.Join(dir, "ha-backup", "tasmofleet.db")
	if _, err := os.Stat(copied); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, dir, "", "db", "snapshot", "--remove")
	if _, err := os.Stat(filepath.Dir(copied)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy stays after the backup: %v", err)
	}

	// The restored directory: the copy without the marker, and a live file that was packed while it was written.
	mustCLI(t, dir, "", "db", "snapshot")
	release()
	if err := os.Remove(filepath.Join(dir, "ha-backup", "not-in-the-backup")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasmofleet.db"), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TASMOFLEET_LISTEN", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- run(ctx, []string{"serve"}, strings.NewReader(""), &strings.Builder{}) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Dir(copied)); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("serve did not take the copy")
		}
	}
	// A backup that never ends. Not through run(): it sets app.Version, which the server is reading.
	if err := snapshot.BeginHotBackup(t.Context(), dir, store.CopyDatabase); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-served; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(copied)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stopped server leaves the copy, and the next backup would pack it: %v", err)
	}
	if out := mustCLI(t, dir, "", "user", "list"); !strings.Contains(strings.ToLower(out), "alice") {
		t.Errorf("the copy is not in use: %s", out)
	}
}

// Why: a typo in config.yaml must fail the backup, not pack the live files as if a copy had been made.
func TestDBCommandRefusesWhatItDoesNotKnow(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"db"}, {"db", "dump"}, {"db", "snapshot", "--rm"}, {"db", "snapshot", "--remove", "x"}} {
		if _, err := cli(t, dir, "", args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := cli(t, dir, "", "db", "snapshot"); err == nil {
		t.Error("a copy of a database that does not exist")
	}
}
