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
// lock the user out at MaxStreamsPerUser. A direct-listener stream is re-checked as before and stays open.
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

	d := setupWith(t, func(d *Deps) { real(d); d.SSERecheck = 30 * time.Millisecond })
	if streamEndsWithin(t, d.srv.URL+"/tf/events", map[string]string{"X-authentik-username": "ada", "X-authentik-groups": "admins"}, 600*time.Millisecond) { // several re-checks
		t.Fatal("the event stream of a direct-listener admin ended at a re-check")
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
