package web

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// captureLog replaces the process logger with a text logger at debug level and returns what it writes. It must run
// before the handler is built: the handler takes slog.Default() once.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// logLineOf returns the log line that carries msg, or "".
func logLineOf(logs, msg string) string {
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, `msg="`+msg+`"`) || strings.Contains(l, "msg="+msg+" ") {
			return l
		}
	}
	return ""
}

// serveWithContext runs one page request with the given request context straight through the router. A request
// the browser abandoned has a cancelled context on the server; a real connection would make the timing flaky.
func (e *env) serveWithContext(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/tf"+path, nil).WithContext(ctx)
	req.Header.Set("X-Test-Role", "admin")
	e.srv.Config.Handler.ServeHTTP(httptest.NewRecorder(), req)
}

// postWithContext posts form as an admin straight through the router with the given request context, like
// serveWithContext does for a page. A test leaves the request part-way by cancelling ctx from inside a fake (#1516).
func (e *env) postWithContext(t *testing.T, ctx context.Context, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/tf"+path, strings.NewReader(form.Encode())).WithContext(ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-Role", "admin")
	rec := httptest.NewRecorder()
	e.srv.Config.Handler.ServeHTTP(rec, req)
	return rec
}

// stabilityReadFails is a store read that fails the way a database read does when its context ends: with the context's
// error, or with err when the test names one.
type stabilityReadFails struct {
	fakeStab
	err error
}

func (s stabilityReadFails) BootsSince(ctx context.Context, _ time.Time) (map[model.DeviceID][]model.DeviceBoot, error) {
	if s.err != nil {
		return nil, s.err
	}
	return nil, ctx.Err()
}

func (s stabilityReadFails) ListBoots(ctx context.Context, _ model.DeviceID, _ int) ([]model.DeviceBoot, error) {
	if s.err != nil {
		return nil, s.err
	}
	return nil, ctx.Err()
}

// policyReadFails is a policy report that fails like stabilityReadFails.
type policyReadFails struct {
	fakePolicy
	err error
}

func (p *policyReadFails) Report(ctx context.Context, _ string, _ bool) (PolicyReport, error) {
	if p.err != nil {
		return PolicyReport{}, p.err
	}
	return PolicyReport{}, ctx.Err()
}

func cancelledCtx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx, cancel
}

func expiredCtx() (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
}

// Why (#1498): a page the browser abandons (navigation, closed tab) cancels its request context, and the store read
// under it fails with "context canceled". That is not a problem of TasmoFleet, but a WARN made a clean log look
// dirty and sent the operator looking for a fault. A real timeout, a Canceled that did not come from the person
// leaving, and every other failure are still worth the line. The rule lives in one place (the handler's logger), so
// the rows run pages that log through h.log.WarnContext like most of them do: the dashboard (fleet counts and the
// stability of the list) and the device overview (its stability and its policy tile). What the settings form says the
// policy expects is read only after a live read of the device, so that site is called on the handler directly.
func TestPageReadOfALeftRequestIsNotAWarning(t *testing.T) {
	pages := []struct {
		path string // "": call policyWants on a handler with the same logger instead of serving a page
		msgs []string
	}{
		{"/", []string{"stability: reading restarts", "fleet counts: policy report"}},
		{"/devices/1", []string{"stability: reading restarts", "device overview: policy report"}},
		{"", []string{"device settings: policy report"}},
	}
	for _, tc := range []struct {
		name  string
		ctx   func() (context.Context, context.CancelFunc)
		err   error // nil: the read returns its context's error
		level string
	}{
		// the browser left: the request's own context is cancelled and the read fails with it
		{"browser left", cancelledCtx, nil, "DEBUG"},
		// a timeout is a real fault however the request ends
		{"deadline passed", expiredCtx, nil, "WARN"},
		// Canceled from somewhere else while the person still waits: a defect, not a visitor leaving
		{"cancel not from the request", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, context.Canceled, "WARN"},
		// the person left, but the read broke for its own reason
		{"other error on a left request", cancelledCtx, errors.New("disk gone"), "WARN"},
	} {
		for _, pg := range pages {
			t.Run(tc.name+" "+cmp.Or(pg.path, "settings form"), func(t *testing.T) {
				logs := captureLog(t)
				ctx, cancel := tc.ctx()
				defer cancel()
				if pg.path == "" {
					h := &handler{log: slog.New(cancelQuiet{slog.Default().Handler()}), d: Deps{Policy: &policyReadFails{err: tc.err}}}
					h.policyWants(httptest.NewRequest(http.MethodGet, "/devices/1/settings/form", nil).WithContext(ctx), 1)
				} else {
					e := setupWith(t, func(d *Deps) {
						d.Stability = stabilityReadFails{err: tc.err}
						d.Policy = &policyReadFails{err: tc.err}
					})
					e.serveWithContext(t, ctx, pg.path)
				}
				for _, msg := range pg.msgs {
					line := logLineOf(logs.String(), msg)
					if line == "" {
						t.Fatalf("the page never reached the read (no %q line):\n%s", msg, logs)
					}
					if !strings.Contains(line, "level="+tc.level) {
						t.Errorf("want level %s, got: %s", tc.level, line)
					}
				}
				if tc.level == "DEBUG" && strings.Contains(logs.String(), "level=WARN") {
					t.Errorf("a request the client left logged a WARN:\n%s", logs)
				}
			})
		}
	}
}

// usageReadFails is a backup service whose usage read fails with its context's error.
type usageReadFails struct{ usageBackups }

func (usageReadFails) Usage(ctx context.Context) ([]store.BackupUsage, error) { return nil, ctx.Err() }

// Why (#1498): the dashboard's backup tile logged through h.log.Warn without the request, so the logger could not
// tell a left browser from a fault. The context has to reach the logger from every read site, not only from
// the ones that already passed it.
func TestDashboardBackupReadOfALeftRequestIsNotAWarning(t *testing.T) {
	const msg = "dashboard: backup usage"
	for _, tc := range []struct {
		name  string
		ctx   func() (context.Context, context.CancelFunc)
		level string
	}{
		{"browser left", cancelledCtx, "DEBUG"},
		{"deadline passed", expiredCtx, "WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			e := setupWith(t, func(d *Deps) { d.Backups = usageReadFails{usageBackups{Service: d.Backups}} })
			ctx, cancel := tc.ctx()
			defer cancel()
			e.serveWithContext(t, ctx, "/")
			line := logLineOf(logs.String(), msg)
			if line == "" {
				t.Fatalf("the page never reached the read (no %q line):\n%s", msg, logs)
			}
			if !strings.Contains(line, "level="+tc.level) {
				t.Errorf("want level %s, got: %s", tc.level, line)
			}
		})
	}
}

// Why (#1498): the handler logger lowers a record to debug only when the inner handler would print debug.
// Handlers do not check the level again, so a lowered record forwarded blindly would print at INFO. A logger made
// with With must keep the rule too, or a call site that adds attributes would be dirty again. ERROR is left alone:
// a write that stopped halfway is something an operator may need.
func TestCancelQuietLowersOnlyWhatTheClientCaused(t *testing.T) {
	gone, cancel := cancelledCtx()
	defer cancel()
	run := func(level slog.Level, wrap func(*slog.Logger) *slog.Logger, ctx context.Context, err any) string {
		var buf bytes.Buffer
		inner := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level})
		wrap(slog.New(cancelQuiet{inner})).WarnContext(ctx, "read failed", "err", err)
		return buf.String()
	}
	same := func(l *slog.Logger) *slog.Logger { return l }
	with := func(l *slog.Logger) *slog.Logger { return l.With("device", 1).WithGroup("g") }

	if out := run(slog.LevelInfo, same, gone, context.Canceled); out != "" {
		t.Errorf("at INFO the lowered record must be dropped, not passed on as WARN: %s", out)
	}
	if out := run(slog.LevelDebug, same, gone, context.Canceled); !strings.Contains(out, "level=DEBUG") {
		t.Errorf("at DEBUG the record is kept, at DEBUG: %s", out)
	}
	if out := run(slog.LevelInfo, with, gone, context.Canceled); out != "" {
		t.Errorf("a logger made with With lost the rule: %s", out)
	}
	if out := run(slog.LevelInfo, same, gone, context.DeadlineExceeded); !strings.Contains(out, "level=WARN") {
		t.Errorf("a deadline must stay WARN: %s", out)
	}
	if out := run(slog.LevelInfo, same, context.Background(), context.Canceled); !strings.Contains(out, "level=WARN") {
		t.Errorf("a cancel with a live request must stay WARN: %s", out)
	}
	if out := run(slog.LevelInfo, same, gone, "context canceled"); !strings.Contains(out, "level=WARN") {
		t.Errorf("only an error value is judged, not text: %s", out)
	}
	var buf bytes.Buffer
	slog.New(cancelQuiet{slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})}).ErrorContext(gone, "write failed", "err", context.Canceled)
	if !strings.Contains(buf.String(), "level=ERROR") {
		t.Errorf("an ERROR record must stay ERROR: %s", buf.String())
	}
}

// Why (#1516): once a write is accepted, its work no longer belongs to the browser, so an error from the work is the
// work's own and keeps its level. The work is detached from the request, but its logger used to see the request's
// context: a context.Canceled out of the work (a shutdown, a cancel inside the service) was lowered to debug because
// the person had left, and the half-done bulk delete left no line in a normal log.
func TestWorkErrorAfterTheBrowserLeftStillWarns(t *testing.T) {
	logs := captureLog(t)
	e, bb := cleanupEnv(t)
	bb.res, bb.err = backup.BulkResult{Files: 2}, context.Canceled
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e.postWithContext(t, ctx, "/devices/backups/unreferenced/delete", url.Values{"csrf": {"tok"}, "confirm": {"1"}, "path": {"a"}})
	line := logLineOf(logs.String(), "bulk backup action stopped by an error")
	if line == "" {
		t.Fatalf("the handler never logged the stopped action:\n%s", logs)
	}
	if !strings.Contains(line, "level=WARN") {
		t.Errorf("want WARN, got: %s", line)
	}
}
