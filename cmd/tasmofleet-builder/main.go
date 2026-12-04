// Command tasmofleet-builder is the optional firmware builder (#896): it compiles a Tasmota profile with
// PlatformIO behind a bearer-token HTTP API (internal/builderd) that only TasmoFleet calls. It runs in its own
// container with /work (one directory per build) and /cache (Tasmota clones and PlatformIO's toolchains).
//
// Environment:
//
//	TASMOFLEET_BUILDER_TOKEN    bearer token, at least 32 characters (required)
//	TASMOFLEET_BUILDER_LISTEN   listen address (default :8095)
//	TASMOFLEET_BUILDER_JOBS     pio run -j (default: half the CPUs, at least 1)
//	TASMOFLEET_BUILDER_TIMEOUT  per build, a Go duration (default 45m)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderd"
)

// version is set by the build (-ldflags "-X main.version=...").
var version = "dev"

const (
	workDir  = "/work"
	cacheDir = "/cache"
	minToken = 32
)

type settings struct {
	token   string
	listen  string
	jobs    int
	timeout time.Duration
}

// loadSettings reads the environment. An error never contains the token.
func loadSettings(getenv func(string) string, cpus int) (settings, error) {
	s := settings{token: getenv("TASMOFLEET_BUILDER_TOKEN"), listen: ":8095", jobs: max(1, cpus/2), timeout: 45 * time.Minute}
	if len(s.token) < minToken {
		return settings{}, fmt.Errorf("TASMOFLEET_BUILDER_TOKEN must be at least %d characters", minToken)
	}
	if v := getenv("TASMOFLEET_BUILDER_LISTEN"); v != "" {
		s.listen = v
	}
	if v := getenv("TASMOFLEET_BUILDER_JOBS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return settings{}, fmt.Errorf("TASMOFLEET_BUILDER_JOBS must be a whole number of at least 1, not %q", v)
		}
		s.jobs = n
	}
	if v := getenv("TASMOFLEET_BUILDER_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return settings{}, fmt.Errorf("TASMOFLEET_BUILDER_TIMEOUT must be a positive duration such as 45m, not %q", v)
		}
		s.timeout = d
	}
	return s, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tasmofleet-builder:", err)
		os.Exit(1)
	}
}

func run() error {
	st, err := loadSettings(os.Getenv, runtime.NumCPU())
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	pio, err := platformioVersion(ctx)
	if err != nil {
		return err
	}
	srv, err := builderd.New(builderd.Config{
		Token: st.token, WorkDir: workDir, CacheDir: cacheDir, Jobs: st.jobs, Timeout: st.timeout,
		Version: version, PlatformIO: pio, Env: os.Environ(), Logger: logger,
	})
	if err != nil {
		return err
	}
	hs := &http.Server{Addr: st.listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	logger.Info("builder listening", "addr", st.listen, "jobs", st.jobs, "timeout", st.timeout, "version", version, "platformio", pio)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	logger.Info("stopping")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Close(sctx); err != nil {
		logger.Error("stopping the running build", "err", err)
	}
	if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// platformioVersion asks pio once at startup; a builder without PlatformIO refuses to start. pio gets the
// environment of a build (builderd.ChildEnv), so the token is not in this process either.
func platformioVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pio", "--version")
	cmd.Env = builderd.ChildEnv(os.Environ(), cacheDir)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("PlatformIO (pio --version): %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
