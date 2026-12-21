// Command tasmofleet is the Tasmota fleet manager.
//
//	tasmofleet serve                              run the server (default)
//	tasmofleet user add|passwd|role|disable|enable|delete|list   manage local accounts (password on stdin)
//	tasmofleet import tasmoadmin [--dry-run] <dir> import devices.csv + MyConfig.json
//	tasmofleet settings export|import <file>      operational settings and policy rules as JSON (automated setups)
//	tasmofleet sessions revoke [--user <name>]    end every web session, or one user's
//	tasmofleet db snapshot [--remove]             consistent database copy for a Home Assistant backup (backup_pre, backup_post)
//	tasmofleet healthcheck                        GET /healthz on the local listener (container HEALTHCHECK)
//	tasmofleet version [--full]                   the version; --full adds the build stamp (commit)
//
// Local accounts are managed here (host access) and, for admins with step-up,
// in the web UI; both go through auth.Accounts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hellwand/tasmofleet/internal/app"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/datalock"
	"github.com/hellwand/tasmofleet/internal/snapshot"
	"github.com/hellwand/tasmofleet/internal/store"
)

// version is set by the build (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tasmofleet:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	app.Version = version
	switch cmd {
	case "version":
		_, _ = fmt.Fprintln(stdout, app.DisplayVersion())
		if len(args) > 0 && args[0] == "--full" { // the build stamp as built in, for bug reports (#436)
			_, _ = fmt.Fprintln(stdout, "build", version)
		}
		return nil
	case "serve":
		cfg, err := config.Load(os.Environ())
		if err != nil {
			return err
		}
		return serve(ctx, cfg)
	case "healthcheck":
		return healthcheck(ctx)
	case "user":
		return userCmd(ctx, args, stdin, stdout)
	case "import":
		return importCmd(ctx, args, stdout)
	case "settings":
		return settingsCmd(ctx, args, stdin, stdout)
	case "db":
		return dbCmd(ctx, args, stdout)
	case "sessions":
		return sessionsCmd(ctx, args, stdout)
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// serve runs the server. It takes the data directory's lock first: a second
// server on the same directory would take the live one's MQTT client id and
// start background jobs (#1552). The CLI commands never take it.
func serve(ctx context.Context, cfg config.Config) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("data dir %s: %w", cfg.DataDir, err)
	}
	release, unsupported, err := datalock.Acquire(cfg.DataDir)
	if err != nil {
		if errors.Is(err, datalock.ErrHeld) {
			return fmt.Errorf("%w; CLI commands such as `tasmofleet sessions revoke` work beside it", err)
		}
		return err
	}
	defer release()
	if unsupported {
		log, _ := app.NewLogger(cfg)
		log.Warn("the data dir's file system does not support locking; a second server on it will not be refused", "dir", cfg.DataDir)
	}
	restored, err := snapshot.FinishHotBackup(ctx, cfg.DataDir, store.CheckDatabase)
	if err != nil {
		return err
	}
	if restored {
		log, _ := app.NewLogger(cfg)
		log.Info("restored from a Home Assistant backup: the database copy made for the backup is in use now")
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		dropStaleCopies(cfg, stop)
	}()
	err = app.Run(ctx, cfg)
	close(stop)
	<-done
	return errors.Join(err, snapshot.EndHotBackup(cfg.DataDir)) // a stopped app is packed as it is
}

// dropStaleCopies removes the database copy of a Home Assistant backup that was cut off (#444).
func dropStaleCopies(cfg config.Config, stop <-chan struct{}) {
	log, _ := app.NewLogger(cfg)
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if dropped, err := snapshot.DropStaleHotBackup(cfg.DataDir, time.Now()); err != nil {
				log.Warn("the database copy of an interrupted Home Assistant backup could not be removed", "err", err)
			} else if dropped {
				log.Warn("a Home Assistant backup was interrupted; its database copy is removed")
			}
		}
	}
}

// dbCmd is what Home Assistant's Supervisor calls around a backup of the running app (config.yaml, #444).
func dbCmd(ctx context.Context, args []string, stdout io.Writer) error {
	usage := errors.New("usage: tasmofleet db snapshot [--remove]")
	if len(args) == 0 || args[0] != "snapshot" || len(args) > 2 || len(args) == 2 && args[1] != "--remove" {
		return usage
	}
	cfg, err := config.Load(os.Environ())
	if err != nil {
		return err
	}
	if len(args) == 2 {
		return snapshot.CloseHotBackup(cfg.DataDir)
	}
	if err := snapshot.BeginHotBackup(ctx, cfg.DataDir, store.CopyDatabase); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, "database copy written to", filepath.Join(cfg.DataDir, snapshot.HotDirName))
	return nil
}

// openServices loads the configuration and opens the data directory, like
// the server does, so the CLI sees the same database.
func openServices() (*app.Services, error) {
	cfg, err := config.Load(os.Environ())
	if err != nil {
		return nil, err
	}
	if os.Getenv(config.Prefix+"LOG_LEVEL") == "" {
		cfg.LogLevel = "warn" // CLI output is the result, not the audit log lines
	}
	log, _ := app.NewLogger(cfg) // the CLI keeps its level; the settings page is for the server
	return app.OpenServices(cfg, log, version)
}

func readLine(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return "", err
	}
	s := strings.TrimRight(string(b), "\r\n")
	if s == "" {
		return "", errors.New("empty password")
	}
	return s, nil
}

func importCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "tasmoadmin" {
		return errors.New("usage: tasmofleet import tasmoadmin [--dry-run] [--no-probe] <dir>")
	}
	fs := flag.NewFlagSet("import tasmoadmin", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "print the plan without writing or contacting devices")
	noProbe := fs.Bool("no-probe", false, "do not contact the devices (no MAC or identity)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: tasmofleet import tasmoadmin [--dry-run] [--no-probe] <dir>")
	}
	svc, err := openServices()
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }() // exiting; the import result is what matters
	res, err := app.ImportTasmoAdmin(ctx, svc, app.ImportOptions{Dir: fs.Arg(0), DryRun: *dry, NoProbe: *noProbe}, stdout)
	if err != nil {
		return err
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d devices could not be imported", res.Failed)
	}
	return nil
}

// healthcheck probes the local UI listener; used as container HEALTHCHECK
// because the distroless image has no curl.
func healthcheck(ctx context.Context) error {
	cfg, err := config.Load(os.Environ())
	if err != nil {
		return err
	}
	addr := cfg.Listen
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	scheme := "http"
	client := http.DefaultClient
	if cfg.TLSCertFile != "" || cfg.TLSSelfSigned {
		// The local probe only asks whether the process is alive.
		scheme = "https"
		client = &http.Client{Transport: &http.Transport{TLSClientConfig: insecureLoopback()}}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+addr+cfg.BasePath+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // body is not read
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}
