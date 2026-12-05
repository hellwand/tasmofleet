package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/auth"
)

// Why (#1549): a browser that drops a sign-in, sign-out or message page (seen with POST /logout) cancels the request,
// and the page's render stops with "context canceled". Nobody waits for that answer, so it is not a fault of
// TasmoFleet: like every other page since #825/#1498 it is a debug line and a 499, never an ERROR and a 500 that
// send the operator looking for a defect and count as a server error. The auth pages rendered outside h.fail and
// kept the old path. A zero Pages (no handler yet) follows the same rule.
func TestAuthPageOfACancelledRequestIsNotAnError(t *testing.T) {
	pages := map[string]func(p *Pages, w http.ResponseWriter, r *http.Request){
		"sign-in": func(p *Pages, w http.ResponseWriter, r *http.Request) {
			p.Login(w, r, http.StatusOK, auth.LoginData{BasePath: "/tf", Local: true, CSRFToken: "tok"})
		},
		"message": func(p *Pages, w http.ResponseWriter, r *http.Request) {
			p.Message(w, r, http.StatusOK, auth.MessageData{BasePath: "/tf", Title: "Signed out", Text: "You are signed out.", LocalLogin: true})
		},
		"stale form": func(p *Pages, w http.ResponseWriter, r *http.Request) { p.StaleForm(w, r, "/tf/") },
	}
	for name, page := range pages {
		for _, withHandler := range []bool{true, false} {
			t.Run(name+map[bool]string{true: " in the app", false: " zero Pages"}[withHandler], func(t *testing.T) {
				logs := captureLog(t)
				p := NewPages()
				if withHandler {
					p.h = &handler{log: slog.New(cancelQuiet{slog.Default().Handler()})}
				}
				ctx, cancel := cancelledCtx()
				defer cancel()
				w := httptest.NewRecorder()
				page(p, w, httptest.NewRequest(http.MethodPost, "/logout", nil).WithContext(ctx))
				if w.Code != statusClientClosed {
					t.Errorf("handler %v: status %d, want %d (the client is gone, not a server error)", withHandler, w.Code, statusClientClosed)
				}
				if strings.Contains(logs.String(), "level=ERROR") {
					t.Errorf("handler %v: a request the client left logged an ERROR:\n%s", withHandler, logs)
				}
				if line := logLineOf(logs.String(), "web request cancelled by the client"); !strings.Contains(line, "level=DEBUG") {
					t.Errorf("handler %v: want the debug line of a left request, got:\n%s", withHandler, logs)
				}
			})
		}
	}
	// Only the person leaving is quiet. A render that fails while the person still waits, or fails for its own reason
	// after the person left, is a defect: an ERROR line and a 500 without the error's text. (These rows pass with the
	// fix reverted too: they keep the fix from silencing real failures.)
	broken := templ.ComponentFunc(func(context.Context, io.Writer) error { return errors.New("template broke: secret-detail") })
	live := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	for name, ctxOf := range map[string]func() (context.Context, context.CancelFunc){"broken page, live request": live, "broken page, left request": cancelledCtx} {
		t.Run(name, func(t *testing.T) {
			logs := captureLog(t)
			p := &Pages{h: &handler{log: slog.New(cancelQuiet{slog.Default().Handler()})}}
			ctx, cancel := ctxOf()
			defer cancel()
			w := httptest.NewRecorder()
			p.write(w, httptest.NewRequest(http.MethodGet, "/login", nil).WithContext(ctx), http.StatusOK, broken)
			if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret-detail") {
				t.Errorf("status %d body %q, want 500 without the error text", w.Code, w.Body.String())
			}
			if line := logLineOf(logs.String(), "render auth page"); !strings.Contains(line, "level=ERROR") {
				t.Errorf("a broken auth page must log an ERROR:\n%s", logs)
			}
		})
	}
}
