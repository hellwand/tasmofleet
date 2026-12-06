package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#443): the jobs' creator check and the Users page read the kind of a principal row. A Home
// Assistant user's row must stay "ingress" when the UI records the name on a request: rewritten as
// "header" it would be refused when a queued job runs, and on the audit page it would read "Proxy".
func TestIngressPrincipalsKeepTheirKindAndBadge(t *testing.T) {
	st := &memPrincipals{}
	pr := newPrincipalDir(st)
	pr.Record(context.Background(), model.Principal{Subject: "ha:8f3c", Name: "Anna Admin", Method: auth.ModeIngress})
	if k := st.rows["ha:8f3c"].Kind; k != auth.MethodIngress {
		t.Fatalf("kind %q, want %q", k, auth.MethodIngress)
	}
	if got := whoHTML(t, pr, "ha:8f3c"); !strings.Contains(got, "Anna Admin") || !strings.Contains(got, `<span class="tag">Home Assistant</span>`) {
		t.Errorf("audit name of a Home Assistant user: %s", got)
	}
}

// Why (#443): a Home Assistant user is managed in Home Assistant, not by an identity provider. The Users page,
// the user detail page and the account card must say so; the fallback for unknown methods ("SSO · <IdP>")
// would send an admin to the wrong place to change the user.
func TestHomeAssistantUsersAreShownAsSuch(t *testing.T) {
	if got := signInMethod(auth.MethodIngress, "Authentik"); got != "Home Assistant" {
		t.Errorf("account card sign-in method %q", got)
	}
	ha := auth.Guard{Reason: "Managed by Home Assistant."}
	guards := auth.UserGuards{Role: ha, Disable: ha, Delete: ha, Reset: ha, Profile: ha}
	row := auth.UserRow{Subject: "ha:8f3c", Name: "Anna Admin", Method: auth.MethodIngress, Role: "admin", Guards: guards}
	d := auth.UsersPageData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin", IdP: "Authentik", Users: []auth.UserRow{row}}
	v := usersViewOf(d, time.Now(), func(string) string { return "Anna Admin" })
	if len(v.Rows) != 1 || v.Rows[0].Source != "Home Assistant" {
		t.Fatalf("users row %+v, want the source Home Assistant", v.Rows)
	}
	det := userDetailViewOf(auth.UserDetailData{BasePath: "/tf", Self: "local:admin", IdP: "Authentik", User: row, Guards: guards}, time.Now(),
		func(string) string { return "Anna Admin" })
	if det.Method != "Home Assistant" || !strings.Contains(det.Info, "Home Assistant") || strings.Contains(det.Info, "identity provider") {
		t.Errorf("detail method %q info %q", det.Method, det.Info)
	}
	for _, a := range det.Actions {
		if a.Label == "End all sessions" && (!a.Disabled || a.Why != endIngressWhy) {
			t.Errorf("End all sessions of a Home Assistant user: %+v", a)
		}
	}
}

// Why (#443, safety rule 5): a Home Assistant admin has no password and no session at TasmoFleet, like a
// header principal: the Supervisor is the only authority. A change that needs a step-up must therefore be
// refused (reset all settings), not let through as if the step-up had been done.
func TestIngressAdminsCannotConfirmASettingsReset(t *testing.T) {
	e, _, mem, _ := sysEnv(t, true) // stepped: a session that confirmed would pass
	r, body := e.do(t, "POST", "/settings/system/reset", "admin", url.Values{"csrf": {"tok"}}, "X-Test-Method", auth.ModeIngress)
	if r.StatusCode != 403 || !strings.Contains(body, "Nothing was reset.") || len(mem.rows) == 0 {
		t.Fatalf("ingress admin: %d, want 403 and the settings kept", r.StatusCode)
	}
}

// Why (#443): the snapshot holds every password hash and the encrypted secrets. A Home Assistant admin has
// nothing to confirm with, so like a header sign-in the download is never one click: the checkbox page
// comes first.
func TestIngressAdminsTickTheCheckboxBeforeASnapshotDownload(t *testing.T) {
	s := snapSetup(t, true)
	r, body := s.do(t, "POST", "/settings/system/snapshot", "admin", url.Values{"csrf": {"tok"}}, "X-Test-Method", auth.ModeIngress)
	if r.StatusCode != 200 || r.Header.Get("Content-Disposition") != "" || !strings.Contains(body, snapAckText) {
		t.Fatalf("first request: %d, want the confirmation page", r.StatusCode)
	}
	r, _ = s.do(t, "POST", "/settings/system/snapshot", "admin", url.Values{"csrf": {"tok"}, "ack": {"1"}}, "X-Test-Method", auth.ModeIngress)
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("ticked: %d %q", r.StatusCode, r.Header.Get("Content-Disposition"))
	}
}

// Why: the Users page renders the Home Assistant row display only (no End sessions form, no account form).
func TestUsersPageShowsHomeAssistantUsersAsDisplayOnly(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages; d.Principals = &memPrincipals{} })
	rec := httptest.NewRecorder()
	h := httpx.Proxy{BasePath: "/tf"}.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithPrincipal(r.Context(), model.Principal{Subject: "local:admin", Name: "admin", Role: model.RoleAdmin, Method: "local"})
		ha := auth.Guard{Reason: "Managed by Home Assistant."}
		rows := []auth.UserRow{
			{Subject: "local:admin", Name: "admin", Method: auth.MethodLocal, Role: "admin", Guards: usersFixture().Users[0].Guards},
			{Subject: "ha:8f3c", Name: "Anna Admin", Method: auth.MethodIngress, Role: "admin", Guards: auth.UserGuards{Role: ha, Disable: ha, Delete: ha, Reset: ha, Profile: ha}},
		}
		pages.Users(w, r.WithContext(ctx), http.StatusOK, auth.UsersPageData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin", Users: rows})
	}))
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tf/users", nil))
	body := rec.Body.String()
	for _, want := range []string{"Managed by Home Assistant", endIngressWhy} {
		if !strings.Contains(body, want) {
			t.Errorf("Home Assistant row lacks %q", want)
		}
	}
	if strings.Contains(body, "Managed by the identity provider") || strings.Contains(body, "SSO") || strings.Contains(body, `action="/tf/users/sessions"`) {
		t.Error("a Home Assistant row must be display only")
	}
}

// ingressGuard is the app's ingress chain reduced to the guard: Ingress, with the test client's loopback
// address as the Supervisor's peer, in front of the real Require.
type ingressGuard struct{ *auth.Service }

func (g ingressGuard) Require(min model.Role) func(http.Handler) http.Handler {
	req := g.Service.Require(min)
	return func(next http.Handler) http.Handler { return g.Ingress(netip.MustParseAddr("127.0.0.1"))(req(next)) }
}

// haAdminHeaders are the headers the Supervisor sends for a Home Assistant administrator.
var haAdminHeaders = map[string]string{
	"X-Remote-User-Id": "8f3c", "X-Remote-User-Display-Name": "Anna Admin", "X-Remote-User-Groups": "system-users,system-admin",
}

// Why (#443, security review of PR #1598): an open stream re-checks its principal every SSERecheck, so a
// revoked user stops receiving live data. A Home Assistant user has no session, and the Supervisor's
// headers of an open stream never change, so re-reading them proves nothing: a stream outliving its
// re-check would keep a user whom Home Assistant no longer lets in. The stream ends at the re-check
// instead; the browser reconnects through the Supervisor, which checks the ingress session and the
// panel's admin rule again. The ended stream must give its slot back, or reconnecting every re-check would
// lock the user out at MaxStreamsPerUser. A header principal on the direct listener has no session either,
// and its proxy headers never change on an open stream, so it ends at the re-check in the same way and
// reconnects through the proxy (#1599); a session stream is re-checked from its session and stays open
// (auth.TestRecheckEndsHeaderStreamsKeepsSessions, TestSSESurvivesSessionRecheck).
func TestIngressEventStreamsEndAtTheReCheck(t *testing.T) {
	a, real := realAuth(t)
	e := setupWith(t, func(d *Deps) {
		real(d)
		d.Guard, d.SSERecheck, d.MaxStreamsPerUser = ingressGuard{a.svc}, 30*time.Millisecond, 1
	})
	for i := range 2 { // the second connect is the browser's reconnect: the slot of the first is free again
		if !streamEndsWithin(t, e.srv.URL+"/tf/events", haAdminHeaders, 3*time.Second) {
			t.Fatalf("connect %d: the event stream of a Home Assistant admin outlived its re-checks", i+1)
		}
	}

	d := setupWith(t, func(d *Deps) { real(d); d.SSERecheck, d.MaxStreamsPerUser = 30*time.Millisecond, 1 })
	for i := range 2 {
		if !streamEndsWithin(t, d.srv.URL+"/tf/events", map[string]string{"X-authentik-username": "ada", "X-authentik-groups": "admins"}, 3*time.Second) {
			t.Fatalf("connect %d: the event stream of a header admin outlived its re-checks", i+1)
		}
	}
}

// streamEndsWithin opens an event stream with hdr, wants it accepted and reports whether the server ended
// it within wait.
func streamEndsWithin(t *testing.T, u string, hdr map[string]string, wait time.Duration) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // also ends the reader below when the stream is still open
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d, want 200", resp.StatusCode)
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }() // ends at the server's close or ours
	select {
	case <-done:
		return true
	case <-time.After(wait):
		return false
	}
}

// Why (#443, security review of PR #1598): the network scan, the firmware builder log and the firmware
// prefetch are admin-only streams that re-check every SSERecheck. For a Home Assistant admin the re-check
// cannot see a revocation in the stream's own headers, so it ends the stream: the browser reconnects
// through the Supervisor, and the handler sends the current state again.
func TestAdminStreamsEndForAHomeAssistantAdmin(t *testing.T) {
	a, _ := realAuth(t)
	var ran, open bool
	h := a.svc.Ingress(netip.MustParseAddr("127.0.0.1"))(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ran, open = true, adminStreamOpen(r, a.svc)
	}))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/discovery/scan/abc123/stream", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	for k, v := range haAdminHeaders {
		r.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !ran || open {
		t.Fatalf("admitted %v, stream open %v: want the admin stream of a Home Assistant admin to end at its re-check", ran, open)
	}
}

// headerAdminHeaders are the proxy headers of an admin in header mode (realAuth trusts 127.0.0.1).
var headerAdminHeaders = map[string]string{"X-authentik-username": "ada", "X-authentik-groups": "admins"}

// streamBody opens a stream with hdr, wants it accepted and returns all it sent once the server ended it.
func streamBody(t *testing.T, u string, hdr map[string]string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the stream did not end by itself: %v", err)
	}
	return string(body)
}

// Why (#1599, review of PR #1663): a stream without a stored session (header mode, Home Assistant) ends
// at every re-check on purpose. The hub keeps no backlog, so a browser notice (a finished update, a failed
// backup) published while the tab is between two streams never reaches it. With the normal retry of 4 s a
// header-mode tab would be blind about 4 s of every 24 s; the planned end asks for an almost immediate
// reconnect instead. A stream that ends because the user was refused keeps the normal retry: hurrying
// its reconnect gains nothing, the reconnect is refused anyway.
func TestPlannedStreamEndsAskForAQuickReconnect(t *testing.T) {
	quick := "retry: 250\n\n"
	a, real := realAuth(t)
	hdr := setupWith(t, func(d *Deps) { real(d); d.SSERecheck = 30 * time.Millisecond })
	if body := streamBody(t, hdr.srv.URL+"/tf/events", headerAdminHeaders); !strings.HasSuffix(body, quick) {
		t.Fatalf("header stream ended with %q, want the quick retry %q last", body, quick)
	}
	ing := setupWith(t, func(d *Deps) {
		real(d)
		d.Guard, d.SSERecheck = ingressGuard{a.svc}, 30*time.Millisecond
	})
	if body := streamBody(t, ing.srv.URL+"/tf/events", haAdminHeaders); !strings.HasSuffix(body, quick) {
		t.Fatalf("Home Assistant stream ended with %q, want the quick retry %q last", body, quick)
	}

	e := setupWith(t, func(d *Deps) { d.SSERecheck = 30 * time.Millisecond })
	s := openStream(t, e, t.Context())
	defer s.Close()
	e.revoked.Store(true)
	got := make(chan string, 1)
	go func() { b, _ := io.ReadAll(s.body); got <- string(b) }()
	select {
	case body := <-got:
		if strings.Contains(body, quick) {
			t.Fatalf("a revoked session's stream asked for the quick retry: %q", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream stayed open after revocation")
	}
}

// Why (#1599, review of PR #1663): the admin-only streams (network scan, firmware builder log, firmware
// prefetch) re-check through adminStreamOpen. A header admin's proxy headers never change on an open
// stream, so the re-check must end it like any other header stream; the browser reconnects through the
// proxy, which checks the user again.
func TestAdminStreamsEndForAHeaderAdmin(t *testing.T) {
	a, _ := realAuth(t)
	var ran, open bool
	h := a.svc.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ran, open = true, adminStreamOpen(r, a.svc)
	}))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/discovery/scan/abc123/stream", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	for k, v := range headerAdminHeaders {
		r.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !ran || open {
		t.Fatalf("admitted %v, stream open %v: want the admin stream of a header admin to end at its re-check", ran, open)
	}
}

// Why (#1599, review of PR #1663): ending a header admin's scan stream at the re-check must not end the
// scan view. The browser reconnects, and the new stream has to send the running scan's current state
// again, or the page would freeze on the progress it showed before the end.
func TestScanStreamResumesForAHeaderAdmin(t *testing.T) {
	_, real := realAuth(t)
	e, fd := setupDiscovery(t, func(d *Deps) { real(d); d.SSERecheck, d.MaxStreamsPerUser = 30*time.Millisecond, 1 })
	fd.mu.Lock()
	fd.scan.State = discovery.ScanRunning // it runs on, so only the re-check ends the stream
	fd.mu.Unlock()
	for i := range 2 { // the second connect is the browser's reconnect; it also needs the first slot back
		if body := streamBody(t, e.srv.URL+"/tf/discovery/scan/abc123/stream", headerAdminHeaders); !strings.Contains(body, "event: scan-progress") {
			t.Fatalf("connect %d sent %q, want the running scan's progress", i+1, body)
		}
	}
}
