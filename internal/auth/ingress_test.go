package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// supervisor is the ingress peer of these tests: the address the Supervisor's proxy connects from.
var supervisor = netip.MustParseAddr("172.30.32.2")

// ingressChain is what package app mounts on the ingress listener, reduced to auth: Ingress, the
// CSRF check, the account and Users routes on IngressMountPaths (as app.ingressHandler mounts them) and a
// few routes (an operator page, an admin action, the health check).
func ingressChain(t *testing.T, e *env) http.Handler {
	t.Helper()
	csrf, err := httpx.NewCSRF(e.svc)
	if err != nil {
		t.Fatal(err)
	}
	show := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := FromContext(r.Context())
		_, _ = fmt.Fprintf(w, "ok subject=%s role=%s method=%s name=%s", p.Subject, roleName(p.Role), p.Method, p.Name) // test response
	})
	mux := http.NewServeMux()
	routes := e.svc.Routes()
	for _, p := range e.svc.IngressMountPaths() {
		mux.Handle(p, routes)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }) // test response
	mux.Handle("GET /viewer", e.svc.Require(model.RoleOperator)(show))
	mux.Handle("POST /admin-action", e.svc.Require(model.RoleAdmin)(show))
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "css\n") }) // test response
	return e.svc.Ingress(supervisor, "/healthz", "/readyz", "/static/")(csrf.Middleware(mux))
}

type ingressReq struct {
	method, path, from string
	hdr                map[string]string
	form               url.Values
}

func serveIngress(h http.Handler, q ingressReq) *httptest.ResponseRecorder {
	var body io.Reader
	if q.form != nil {
		body = strings.NewReader(q.form.Encode())
	}
	r := httptest.NewRequest(q.method, "http://tasmofleet.local"+q.path, body)
	r.RemoteAddr = q.from + ":40000"
	if q.form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range q.hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// haAdmin are the headers the Supervisor sends for a Home Assistant administrator (2026.10.4+).
func haAdmin(id string) map[string]string {
	return map[string]string{
		"X-Remote-User-Id": id, "X-Remote-User-Name": "anna", "X-Remote-User-Display-Name": "Anna Admin",
		"X-Remote-User-Groups": "system-users,system-admin",
	}
}

const (
	textAdminsOnly = "Only Home Assistant administrators can open TasmoFleet."
	textSidebar    = "Open TasmoFleet from the Home Assistant sidebar. If you did, update the Home Assistant Supervisor to 2026.10.4 or later."
)

// Why (#443, product decision on #209): the ingress listener believes the X-Remote-User-* headers, so
// only the Supervisor's proxy may speak to it, and only Home Assistant administrators may use TasmoFleet
// through it. Every other caller gets a 403 page that says what to do, never a sign-in page: there is no
// TasmoFleet account behind ingress, and no way to fall back to a cookie or a password.
func TestIngressAdmitsOnlyHomeAssistantAdminsFromTheSupervisor(t *testing.T) {
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	noGroups := haAdmin("u1")
	delete(noGroups, "X-Remote-User-Groups")
	noID := haAdmin("")
	user := haAdmin("u2")
	user["X-Remote-User-Groups"] = "system-users"
	for _, c := range []struct {
		name string
		from string
		hdr  map[string]string
		code int
		want string
	}{
		{"admin from the Supervisor", supervisor.String(), haAdmin("8f3c"), 200, "ok subject=ha:8f3c role=admin method=ingress name=Anna Admin"},
		{"admin headers from another peer", "172.30.32.3", haAdmin("8f3c"), 403, textSidebar},
		{"admin headers from loopback", "127.0.0.1", haAdmin("8f3c"), 403, textSidebar},
		{"no user id (old Supervisor)", supervisor.String(), noID, 403, textSidebar},
		{"no groups header (old Supervisor)", supervisor.String(), noGroups, 403, textSidebar},
		{"no headers at all", supervisor.String(), nil, 403, textSidebar},
		{"ordinary Home Assistant user", supervisor.String(), user, 403, textAdminsOnly},
		{"group name that only contains the admin group", supervisor.String(), withGroups("u3", "system-admins"), 403, textAdminsOnly},
		{"groups as a JSON list", supervisor.String(), withGroups("u4", `["system-admin"]`), 403, textAdminsOnly},
		{"empty groups", supervisor.String(), withGroups("u5", " , "), 403, textSidebar},
		{"admin group with spaces", supervisor.String(), withGroups("u6", "system-users , system-admin "), 200, "subject=ha:u6 role=admin"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: c.from, hdr: c.hdr})
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
				t.Fatalf("%d %q, want %d containing %q", w.Code, w.Body.String(), c.code, c.want)
			}
			if c.code != 200 && (w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "") {
				t.Errorf("a refusal must not lead to a sign-in page or set a cookie: %v", w.Header())
			}
		})
	}
}

// Why: the name on the pages and in the audit log comes from Home Assistant: the display name, else the user
// name, else the id. A name that breaks the display rules (control characters) is dropped like an IdP's.
func TestIngressNameFallsBackToUserNameThenID(t *testing.T) {
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	noDisplay := haAdmin("n1")
	delete(noDisplay, "X-Remote-User-Display-Name")
	bad := haAdmin("n2")
	bad["X-Remote-User-Display-Name"], bad["X-Remote-User-Name"] = "Anna\u0007", ""
	for _, c := range []struct {
		hdr  map[string]string
		want string
	}{{noDisplay, "name=anna"}, {bad, "name=n2"}} {
		w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: c.hdr})
		if !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%q, want %q", w.Body.String(), c.want)
		}
	}
}

// Why: on ingress the Supervisor signs every request in. A sign-in, single sign-on, sign-out or setup route
// there would offer a second way in (a local password, an IdP) behind the Supervisor's proxy, so only the
// account and Users pages of Routes are mounted, and each of them exists in Routes.
func TestIngressMountsNoSignInRoutes(t *testing.T) {
	e := newEnv(t, ModeLocal)
	all := e.svc.MountPaths()
	for _, p := range e.svc.IngressMountPaths() {
		if !slices.Contains(all, p) {
			t.Errorf("%s is not a route of Routes", p)
		}
		for _, banned := range []string{"/login", "/oidc", "/logout", "/setup"} {
			if strings.HasPrefix(p, banned) {
				t.Errorf("%s is mounted on ingress", p)
			}
		}
	}
	if !slices.Contains(e.svc.IngressMountPaths(), "/users") || !slices.Contains(e.svc.IngressMountPaths(), "/account") {
		t.Error("the account and Users pages must exist on ingress")
	}
}

func withGroups(id, groups string) map[string]string {
	h := haAdmin(id)
	h["X-Remote-User-Groups"] = groups
	return h
}

// Why: the Supervisor checks the app's health through the same port without any user. /healthz and
// /readyz answer it without identity, but nobody else may reach even those: the peer check comes first.
func TestIngressHealthNeedsThePeerButNoUser(t *testing.T) {
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/healthz", from: supervisor.String()}); w.Code != 200 {
		t.Errorf("healthz from the Supervisor: %d %s", w.Code, w.Body.String())
	}
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/healthz", from: "10.0.0.9"}); w.Code != 403 {
		t.Errorf("healthz from another peer: %d, want 403", w.Code)
	}
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/healthz/x", from: supervisor.String()}); w.Code != 403 {
		t.Errorf("only the exact health paths go without identity: %d", w.Code)
	}
	// The 403 page of a user who is not an admin needs its stylesheet: static files are public, as on the
	// direct listener, but only from the peer and only below the prefix.
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/static/app.css", from: supervisor.String(), hdr: withGroups("u2", "system-users")}); w.Code != 200 {
		t.Errorf("static file for a refused user: %d", w.Code)
	}
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/static/app.css", from: "10.0.0.9"}); w.Code != 403 {
		t.Errorf("static file from another peer: %d, want 403", w.Code)
	}
	if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/static/../viewer", from: supervisor.String()}); w.Code != 403 {
		t.Errorf("a path that leaves /static/ must not pass as static: %d", w.Code)
	}
}

// Why: a session cookie of the direct listener (a local admin, say) must not sign anybody in on
// ingress, and must not override the Home Assistant user the Supervisor names. Ingress has one source
// of identity.
func TestIngressIgnoresSessionCookies(t *testing.T) {
	e := newEnv(t, ModeLocal)
	b := e.login("admin", testPassword)
	var cookie string
	for _, c := range b.c.Jar.Cookies(mustURL(t, e.srv.URL+"/")) {
		cookie += c.Name + "=" + c.Value + "; "
	}
	if cookie == "" {
		t.Fatal("the local sign-in set no cookie")
	}
	h := ingressChain(t, e)
	w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: map[string]string{"Cookie": cookie}})
	if w.Code != 403 || !strings.Contains(w.Body.String(), textSidebar) {
		t.Errorf("cookie only: %d %q, want the 403 page", w.Code, w.Body.String())
	}
	hdr := haAdmin("8f3c")
	hdr["Cookie"] = cookie
	w = serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: hdr})
	if !strings.Contains(w.Body.String(), "subject=ha:8f3c") {
		t.Errorf("cookie and HA user: %q, want the HA user", w.Body.String())
	}
}

// Why: an ingress admin has no session, so the CSRF token is derived from the subject like a header
// user's. A form with it goes through; one without it is refused with 403, never sent to /login (which
// does not exist on ingress).
func TestIngressUnsafeRequestsNeedTheSubjectsToken(t *testing.T) {
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	ok := serveIngress(h, ingressReq{method: http.MethodPost, path: "/admin-action", from: supervisor.String(), hdr: haAdmin("8f3c"),
		form: url.Values{httpx.CSRFField: {e.svc.headerToken("ha:8f3c")}}})
	if ok.Code != 200 {
		t.Errorf("POST with the token: %d %s", ok.Code, ok.Body.String())
	}
	other := serveIngress(h, ingressReq{method: http.MethodPost, path: "/admin-action", from: supervisor.String(), hdr: haAdmin("8f3c"),
		form: url.Values{httpx.CSRFField: {e.svc.headerToken("ha:someone-else")}}})
	if other.Code != 403 || other.Header().Get("Location") != "" {
		t.Errorf("POST with another subject's token: %d %v", other.Code, other.Header())
	}
}

// Why: the Users page, queued jobs and Web Push read the role of a Home Assistant user from the principals
// table. The row must say "ingress" (not "header", which a job would refuse, and not "sso"), and a user who
// is no longer an admin must get a row without a role at once, so what they queued fails closed. The refusal
// is audited once per window, not on every request.
func TestIngressRecordsThePrincipalAndAuditsRefusals(t *testing.T) {
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: haAdmin("8f3c")})
	row := e.dir.rows["ha:8f3c"]
	if row.Kind != MethodIngress || row.Role != "admin" || row.DisplayName != "Anna Admin" {
		t.Fatalf("principal row %+v, want kind ingress, role admin, the display name", row)
	}
	n := len(e.audit.ev)
	demoted := withGroups("8f3c", "system-users")
	for range 3 {
		serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: demoted})
	}
	if row := e.dir.rows["ha:8f3c"]; row.Role != "none" || row.Kind != MethodIngress {
		t.Errorf("after the demotion the row is %+v, want no role", row)
	}
	if got := len(e.audit.ev) - n; got != 1 {
		t.Fatalf("%d audit rows for three refused requests, want 1", got)
	}
	if a := e.audit.last(); a.Action != "auth.login.ingress" || a.Actor != "ha:8f3c" || !strings.HasPrefix(a.Result, "denied") {
		t.Errorf("audit %+v", a)
	}
	// Promoted again at once: the row follows on the next request, not after the debounce window.
	serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: haAdmin("8f3c")})
	if row := e.dir.rows["ha:8f3c"]; row.Role != "admin" {
		t.Errorf("after the promotion the row is %+v, want admin", row)
	}
	// ... and a second demotion inside the same window is written again.
	serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: demoted})
	if row := e.dir.rows["ha:8f3c"]; row.Role != "none" {
		t.Errorf("after the second demotion the row is %+v, want no role", row)
	}
	if g := principalGuards(MethodIngress); g.Role.Allowed || g.Role.Reason != "Managed by Home Assistant." {
		t.Errorf("Users page guards of a Home Assistant user: %+v", g.Role)
	}
}

// Why (#443 security review): the refusal window of a Home Assistant user gates the write that takes the
// admin role off its principals row, which queued jobs and Web Push read. A header-mode user on the direct
// listener chooses its own name; whatever that name is, it must not open or hold that window, or a demoted
// Home Assistant admin keeps the admin role with no audit row.
func TestHeaderUsersCannotHoldAHomeAssistantRefusalWindow(t *testing.T) {
	for name, header := range map[string]string{
		"admitted header user": "refused:ha:8f3c", // the key the window used to share with header users
		"reserved header user": "ha:8f3c",         // refused itself, audited in a window of its own
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, ModeHeader)
			h := ingressChain(t, e)
			serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: haAdmin("8f3c")})
			if row := e.dir.rows["ha:8f3c"]; row.Role != "admin" {
				t.Fatalf("principal row %+v, want admin", row)
			}
			e.browser().do(http.MethodGet, "/viewer", nil, map[string]string{"X-authentik-username": header, "X-authentik-groups": "fleet-admins"})
			n := len(e.audit.ev)
			serveIngress(h, ingressReq{method: http.MethodGet, path: "/viewer", from: supervisor.String(), hdr: withGroups("8f3c", "system-users")})
			if row := e.dir.rows["ha:8f3c"]; row.Role != "none" {
				t.Errorf("after the demotion the row is %+v, want no role", row)
			}
			if got := len(e.audit.ev) - n; got != 1 || e.audit.last().Action != "auth.login.ingress" {
				t.Errorf("%d audit rows for the demoted request (last %+v), want one auth.login.ingress", got, e.audit.last())
			}
		})
	}
}

// Why: a header user picks its own name and is refused on every request, so the refusal windows must stay
// bounded in memory however many names arrive; a window lost to the bound only costs one more audit row.
func TestRefusalWindowsStayBounded(t *testing.T) {
	e := newEnv(t, ModeHeader)
	for i := range 1500 {
		if !e.svc.firstRefusal(refusal{refusalReserved, fmt.Sprintf("local:u%d", i)}) {
			t.Fatalf("refusal %d: a new subject must open its window", i)
		}
	}
	if n := len(e.svc.refused); n > 1024 {
		t.Fatalf("%d refusal windows kept, want at most 1024", n)
	}
	key := refusal{refusalIngress, "ha:8f3c"}
	if !e.svc.firstRefusal(key) || e.svc.firstRefusal(key) {
		t.Error("an open window must suppress the second audit row")
	}
}

// Why (#443): "ha:<id>" is the namespace of Home Assistant users. An identity provider or proxy user named
// "ha:<id>" would otherwise share the principal row, the audit trail and the queued jobs of that Home
// Assistant admin.
func TestHomeAssistantSubjectsAreReserved(t *testing.T) {
	e := newEnv(t, ModeHeader)
	hdr := map[string]string{"X-authentik-username": "ha:8f3c", "X-authentik-groups": "fleet-admins"}
	r := e.browser().do(http.MethodGet, "/viewer", nil, hdr)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "reserved") || !strings.Contains(r.body, "ha:") {
		t.Fatalf("header user ha:8f3c: %d %s, want a 403 naming the reserved prefix", r.code, r.body)
	}
	if _, ok := e.dir.rows["ha:8f3c"]; ok {
		t.Error("the header user wrote the principal row of the HA user")
	}
}

// Why: the three places that turn a sign-in method into a principals kind, and the three step-up
// exemptions, used to be copies that each fell back to "header". One mapping, one predicate.
func TestKindOfAndNoStepUp(t *testing.T) {
	for method, kind := range map[string]string{ModeLocal: MethodLocal, ModeOIDC: MethodSSO, ModeHeader: MethodHeader, ModeIngress: MethodIngress} {
		if got := KindOf(method); got != kind {
			t.Errorf("KindOf(%q) = %q, want %q", method, got, kind)
		}
	}
	for method, exempt := range map[string]bool{ModeLocal: false, ModeOIDC: false, ModeHeader: true, ModeIngress: true, "": false, "other": false} {
		if got := NoStepUp(model.Principal{Method: method}); got != exempt {
			t.Errorf("NoStepUp(%q) = %v, want %v", method, got, exempt)
		}
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// Why (#443, security review of PR #1598): an open event stream re-checks its principal every SSERecheck so
// a revoked user stops receiving live data. A Home Assistant user has no session, and the Supervisor's
// headers of an open stream never change: re-reading them would keep a demoted or signed-out user's stream
// open until it happens to reconnect. Recheck ends every ingress stream instead (ErrIngressRecheck, an
// ErrUnauthenticated), even when the headers would still say admin; the browser reconnects through the
// Supervisor, which checks again. A session is still re-checked from its cookie and stays valid.
func TestRecheckEndsHomeAssistantStreamsKeepsSessions(t *testing.T) {
	e := newEnv(t, ModeLocal)
	var p model.Principal
	var err error
	h := e.svc.Ingress(supervisor)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p, err = e.svc.Recheck(r)
	}))
	serveIngress(h, ingressReq{method: http.MethodGet, path: "/events", from: supervisor.String(), hdr: haAdmin("8f3c")})
	if !errors.Is(err, ErrUnauthenticated) || p.Subject != "" {
		t.Errorf("Home Assistant admin re-checked: %+v %v, want ErrUnauthenticated: the stream ends", p, err)
	}

	b := e.login("admin", testPassword)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+"/events", nil)
	for _, c := range b.c.Jar.Cookies(mustURL(t, e.srv.URL+"/")) {
		r.AddCookie(c)
	}
	if p, err := e.svc.Recheck(r); err != nil || p.Subject != "local:admin" {
		t.Errorf("local session re-checked: %+v %v, want local:admin", p, err)
	}
	if _, err := e.svc.Recheck(httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+"/events", nil)); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("no session re-checked: %v, want ErrUnauthenticated", err)
	}
}

// Why (#443, security review of PR #1598): on the ingress listener the Supervisor is the only source of
// identity. The health checks and static files pass there without the Supervisor's user headers, but they
// must not fall back to what the direct listener believes: a session cookie, the pre-session login cookie
// (whose value would pass the CSRF check) or a proxy's identity header in header mode (the Supervisor
// forwards a client's other headers unchanged). Each would make an unauthenticated request look signed in.
func TestIngressAnonymousPathsNeverReadSessions(t *testing.T) {
	e := newEnv(t, ModeHeader, func(o *Options) {
		o.Proxy.TrustedProxies = append(o.Proxy.TrustedProxies, netip.PrefixFrom(supervisor, 32))
	})
	b := e.login("admin", testPassword)
	var cookie string
	for _, c := range b.c.Jar.Cookies(mustURL(t, e.srv.URL+"/")) {
		cookie += c.Name + "=" + c.Value + "; "
	}
	if cookie == "" {
		t.Fatal("the local sign-in set no cookie")
	}
	pre := e.svc.preCookie(httptest.NewRequest(http.MethodGet, "/", nil)) + "=pre-token"
	type seen struct {
		p          model.Principal
		err, again error
		csrf       string
	}
	var got seen
	h := e.svc.Ingress(supervisor, "/healthz")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got.p, got.err = e.svc.Principal(r)
		_, got.again = e.svc.Recheck(r)
		got.csrf = e.svc.CSRFToken(r)
	}))
	for name, hdr := range map[string]map[string]string{
		"session cookie":   {"Cookie": cookie},
		"pre-login cookie": {"Cookie": pre},
		"proxy header":     {"X-authentik-username": "boss", "X-authentik-groups": "fleet-admins"},
	} {
		got = seen{}
		if w := serveIngress(h, ingressReq{method: http.MethodGet, path: "/healthz", from: supervisor.String(), hdr: hdr}); w.Code != http.StatusOK {
			t.Fatalf("%s: /healthz %d", name, w.Code)
		}
		if !errors.Is(got.err, ErrUnauthenticated) || got.p.Subject != "" {
			t.Errorf("%s: Principal on an anonymous ingress path = %+v %v, want ErrUnauthenticated", name, got.p, got.err)
		}
		if !errors.Is(got.again, ErrUnauthenticated) {
			t.Errorf("%s: Recheck on an anonymous ingress path = %v, want ErrUnauthenticated", name, got.again)
		}
		if got.csrf != "" {
			t.Errorf("%s: CSRFToken on an anonymous ingress path = %q, want none", name, got.csrf)
		}
	}
}

// Why (#443, security review of PR #1598): "ha:" and "local:" are reserved so that no identity provider can
// share a subject with a Home Assistant user or a local account. The check runs at sign-in, so a single
// sign-on session stored before the upgrade with such a subject would stay valid: on every request it
// rewrites the principals row of the Home Assistant user as its own (keeping that user's admin role for
// its jobs) and writes its audit rows under that subject. Such a session ends on its next use.
func TestStoredSessionsWithAReservedSubjectEnd(t *testing.T) {
	e := newEnv(t, ModeOIDC)
	for _, subject := range []string{"ha:8f3c", "local:admin"} {
		raw := "raw-" + subject
		sess := store.Session{
			IDHash: hashID(raw), CSRFToken: "t", CreatedAt: e.clock.Now(), LastSeen: e.clock.Now(),
			ExpiresAt: e.clock.Now().Add(time.Hour),
			Principal: model.Principal{Subject: subject, Name: "mallory", Groups: []string{"fleet-admins"}, Role: model.RoleAdmin, Method: ModeOIDC},
		}
		if err := e.sessions.CreateSession(t.Context(), sess); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: CookieInsecure, Value: raw})
		if p, err := e.svc.Principal(r); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("stored SSO session with subject %s: %+v %v, want ErrUnauthenticated", subject, p, err)
		}
		if _, err := e.sessions.GetSession(t.Context(), hashID(raw)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("stored SSO session with subject %s was kept: %v", subject, err)
		}
	}
	// An ordinary single sign-on session is untouched by the rule.
	sess := store.Session{
		IDHash: hashID("raw-ok"), CSRFToken: "t", CreatedAt: e.clock.Now(), LastSeen: e.clock.Now(), ExpiresAt: e.clock.Now().Add(time.Hour),
		Principal: model.Principal{Subject: "sub-alice", Groups: []string{"fleet-admins"}, Role: model.RoleAdmin, Method: ModeOIDC},
	}
	if err := e.sessions.CreateSession(t.Context(), sess); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieInsecure, Value: "raw-ok"})
	if p, err := e.svc.Principal(r); err != nil || p.Subject != "sub-alice" {
		t.Errorf("ordinary SSO session: %+v %v, want sub-alice", p, err)
	}
}

// Why (#444): while the Supervisor in front cannot be trusted to name the user, not even a request that says "admin"
// may pass, and nothing about that user may be recorded. The health check must answer, or the watchdog restarts the app
// in a loop, and a peer that is not the Supervisor learns nothing more than before.
func TestIngressGateClosesTheListenerButNotTheHealthCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t, ModeLocal)
	h := ingressChain(t, e)
	title := "Update the Supervisor"
	e.svc.o.IngressGate = func(context.Context) (string, string) { return title, "This one is too old." }
	req := func(path, from string) *httptest.ResponseRecorder {
		return serveIngress(h, ingressReq{method: http.MethodGet, path: path, from: from, hdr: haAdmin("u1")})
	}
	if w := req("/viewer", "172.30.32.2"); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "This one is too old.") {
		t.Errorf("closed gate: %d %s", w.Code, w.Body)
	}
	if w := req("/healthz", "172.30.32.2"); w.Code != http.StatusOK {
		t.Errorf("health check behind a closed gate: %d", w.Code)
	}
	if w := req("/viewer", "10.0.0.9"); w.Code != http.StatusForbidden {
		t.Errorf("another peer: %d, want 403", w.Code)
	}
	title = ""
	if w := req("/viewer", "172.30.32.2"); w.Code != http.StatusOK {
		t.Errorf("open gate: %d %s", w.Code, w.Body)
	}
}
