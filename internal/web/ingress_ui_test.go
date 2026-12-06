package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// The UI of a Home Assistant sign-in (#443). Inside the HA sidebar the Supervisor owns the session, so the
// pages must not promise what a Home Assistant user cannot do: no Sign out that ends nothing, no form for a
// name that Home Assistant sets, no sign-in setting that cannot be confirmed. Everything outside the sidebar
// reads as before, which these tests pin with a local, an SSO and a header viewer next to the Home Assistant one.

// renderAs renders a page the way the server does, for a viewer who signed in with method.
func renderAs(t *testing.T, method string, f func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	p := model.Principal{Subject: "local:admin", Name: "admin", Role: model.RoleAdmin, Method: method}
	if method == auth.ModeIngress {
		p = model.Principal{Subject: "ha:8f3c1b", Name: "Alex Morgan", Role: model.RoleAdmin, Method: method}
	}
	rec := httptest.NewRecorder()
	h := httpx.Proxy{BasePath: "/tf"}.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}))
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tf/x", nil))
	return rec.Body.String()
}

const haLine = "Signed in through Home Assistant"

// haUsersFixture is the Users page a Home Assistant administrator gets: the viewer cannot step up, so the core
// hands the page ViewOnly. Two people have the same name, and their subjects are 32-character ids.
func haUsersFixture() auth.UsersPageData {
	ha := auth.Guard{Reason: "Managed by Home Assistant."}
	g := auth.UserGuards{Role: ha, Disable: ha, Delete: ha, Reset: ha, Profile: ha}
	return auth.UsersPageData{BasePath: "/tf", CSRFToken: "tok", Self: "ha:8f3c1b", ViewOnly: true, Users: []auth.UserRow{
		{Subject: "ha:8f3c1b", Name: "ha:8f3c1b", Method: auth.MethodIngress, Role: "admin", Guards: g},
		{Subject: "ha:0a1b2c3d4e5f60718293a4b5c6d7e8f9", Name: "ha:0a1b2c3d4e5f60718293a4b5c6d7e8f9", Method: auth.MethodIngress, Role: "admin", Guards: g},
	}}
}

// Why: Sign out ends a TasmoFleet session, and a Home Assistant sign-in has none; Home Assistant owns it. A button
// that does nothing invites a click that cannot work, so the line that says how the person signed in takes its place
// (menu, phone sheet and drawer foot). Everybody else keeps Sign out: it is the one way to end a session.
func TestShellOffersSignOutOnlyWhereThereIsASessionToEnd(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages; d.Principals = &memPrincipals{} })
	render := func(method string) string {
		return renderAs(t, method, func(w http.ResponseWriter, r *http.Request) {
			pages.Users(w, r, http.StatusOK, usersFixture())
		})
	}
	for _, method := range []string{"local", "oidc", "header"} {
		got := render(method)
		if n := strings.Count(got, ">Sign out</button>"); n != 3 { // menu, sheet, drawer
			t.Errorf("%s: %d Sign out buttons, want 3", method, n)
		}
		if strings.Contains(got, haLine) {
			t.Errorf("%s: says it is signed in through Home Assistant", method)
		}
	}
	got := render(auth.ModeIngress)
	if i := strings.Index(got, "/logout"); i >= 0 {
		t.Errorf("a Home Assistant sign-in still offers Sign out: %s", got[max(0, i-80):i+80])
	}
	if strings.Contains(got, ">Sign out</button>") {
		t.Error("a Home Assistant sign-in still has a Sign out button")
	}
	if n := strings.Count(got, haLine); n != 3 {
		t.Errorf("the line %q appears %d times, want in the menu, the sheet and the drawer", haLine, n)
	}
	if n := strings.Count(got, `data-visual-mask>Alex Morgan</div>`); n < 1 || !strings.Contains(got, `href="/tf/account"`) {
		t.Errorf("the menu lost the name (%d) or the Account entry", n)
	}
}

// Why (safety rule 5): Home Assistant administrators only view, and they manage people in Home Assistant, not here.
// The old banner sends them to "sign in as a local or SSO admin", which is no place inside the sidebar, and the
// Safeguards card promises rules for changes that nobody there can make. A Home Assistant row has no second line:
// an id of 32 characters says nothing, and two people with the same name stay apart by the page of each.
func TestUsersPageInHomeAssistantIsViewOnlyAndSaysWhereToManagePeople(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages; d.Principals = &memPrincipals{} })
	got := renderAs(t, auth.ModeIngress, func(w http.ResponseWriter, r *http.Request) {
		pages.Users(w, r, http.StatusOK, haUsersFixture())
	})
	for _, want := range []string{"View only.", "managed in Home Assistant, under Settings › People", ">Home Assistant</span>"} {
		if !strings.Contains(got, want) {
			t.Errorf("Home Assistant viewer: the page lacks %q", want)
		}
	}
	for _, no := range []string{"Sign in as a local or SSO admin", "Behind a header-authenticating proxy", `aria-labelledby="users-safe-h"`, "Add local user", `class="urow-sub"`, "Proxy header"} {
		if strings.Contains(got, no) {
			t.Errorf("Home Assistant viewer: the page still has %q", no)
		}
	}
	if n := strings.Count(got, ">Details"); n != 2 {
		t.Errorf("%d Details buttons, want one per row and no menu", n)
	}

	// outside Home Assistant nothing changes: a header viewer keeps the old banner and the Safeguards card
	hdr := haUsersFixture()
	hdr.Users = usersFixture().Users
	hdr.Self = "local:admin"
	got = renderAs(t, "header", func(w http.ResponseWriter, r *http.Request) { pages.Users(w, r, http.StatusOK, hdr) })
	for _, want := range []string{"Behind a header-authenticating proxy there is nothing to confirm a change with. Sign in as a local or SSO admin to change users.", `aria-labelledby="users-safe-h"`} {
		if !strings.Contains(got, want) {
			t.Errorf("header viewer: the page lost %q", want)
		}
	}
	if strings.Contains(got, "Settings › People") {
		t.Error("header viewer: the page points to Home Assistant")
	}
}

// Why: the detail page of a Home Assistant user says where the person is managed. Telling a Home Assistant
// administrator to "sign in as a local or SSO admin" is wrong inside the sidebar, where nobody signs in at
// TasmoFleet. A header viewer of the same page keeps the sentence.
func TestUserDetailInHomeAssistantNamesHomeAssistantNotALocalAdmin(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages; d.Principals = &memPrincipals{} })
	users := haUsersFixture()
	detail := auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: users.Self, ViewOnly: true, User: users.Users[1], Guards: users.Users[1].Guards}
	got := renderAs(t, auth.ModeIngress, func(w http.ResponseWriter, r *http.Request) {
		pages.UserDetail(w, r, http.StatusOK, detail)
	})
	if !strings.Contains(got, "name and administrator status come from Home Assistant") || !strings.Contains(got, "View only.") {
		t.Error("the page does not say that Home Assistant sets the name and the status, view only")
	}
	if strings.Contains(got, "Sign in as a local or SSO admin") {
		t.Error("a Home Assistant viewer is told to sign in as a local or SSO admin")
	}
	if strings.Contains(got, "behind the proxy") {
		t.Error("a Home Assistant viewer reads \"behind the proxy\" next to the disabled actions; nobody sees a proxy in the sidebar")
	}
	got = renderAs(t, "header", func(w http.ResponseWriter, r *http.Request) { pages.UserDetail(w, r, http.StatusOK, detail) })
	if !strings.Contains(got, "Sign in as a local or SSO admin to change users.") {
		t.Error("outside Home Assistant the page lost the sentence")
	}
	if !strings.Contains(got, "behind the proxy") {
		t.Error("outside Home Assistant the disabled actions lost their reason")
	}
}

// Why: the app seeds a local admin (initial_admin_password) and the Users page lists it next to the Home Assistant
// people. A Home Assistant viewer opening that row has no info sentence of the user to show, and the page then had no
// "View only." at all: the disabled buttons stood there unexplained.
func TestUserDetailOfALocalUserInHomeAssistantStillSaysViewOnly(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages; d.Principals = &memPrincipals{} })
	users := usersFixture()
	detail := auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: "ha:8f3c1b", ViewOnly: true, User: users.Users[0], Guards: users.Users[0].Guards}
	got := renderAs(t, auth.ModeIngress, func(w http.ResponseWriter, r *http.Request) {
		pages.UserDetail(w, r, http.StatusOK, detail)
	})
	for _, want := range []string{"View only.", "Settings › People"} {
		if !strings.Contains(got, want) {
			t.Errorf("local user seen from Home Assistant lacks %q", want)
		}
	}
	for _, no := range []string{"Sign in as a local or SSO admin", "behind the proxy"} {
		if strings.Contains(got, no) {
			t.Errorf("local user seen from Home Assistant still says %q", no)
		}
	}
}

// Why: the display name of a Home Assistant user is the one Home Assistant sends, and the person manages it
// there. The override form that a header user has would store a name that the next sign-in does not use, and an
// email row would show a permanent dash because Home Assistant never sends one.
func TestAccountPageOfAHomeAssistantUserIsFactsOnly(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages })
	d := auth.PasswordPageData{BasePath: "/tf", CSRFToken: "tok", NameForm: true, DisplayName: "Alex Morgan"}
	got := renderAs(t, auth.ModeIngress, func(w http.ResponseWriter, r *http.Request) { pages.ChangePassword(w, r, http.StatusOK, d) })
	for _, want := range []string{"Alex Morgan", ">Home Assistant<", "set in Home Assistant, under Settings › People"} {
		if !strings.Contains(got, want) {
			t.Errorf("Home Assistant account page lacks %q", want)
		}
	}
	for _, no := range []string{`action="/tf/account/name"`, ">Email<", "Change password"} {
		if strings.Contains(got, no) {
			t.Errorf("Home Assistant account page still has %q", no)
		}
	}
	got = renderAs(t, "header", func(w http.ResponseWriter, r *http.Request) { pages.ChangePassword(w, r, http.StatusOK, d) })
	if !strings.Contains(got, `action="/tf/account/name"`) || !strings.Contains(got, ">Email<") || strings.Contains(got, "Settings › People") {
		t.Error("header account page changed")
	}
}

// signinTab is the HTML of the Sign-in tab as the person gets it.
func signinTab(t *testing.T, e *env, method string) string {
	t.Helper()
	r, body := e.do(t, "GET", "/settings/system?tab=signin", "admin", nil, "X-Test-Method", method)
	if r.StatusCode != 200 {
		t.Fatalf("sign-in tab: status %d", r.StatusCode)
	}
	i := strings.Index(body, `id="sec-signin"`)
	j := strings.Index(body, `id="sec-`+"advanced"+`"`)
	if i < 0 || j < i {
		t.Fatal("the page has no Sign-in tab")
	}
	return body[i:j]
}

// Why (#443, safety rule 5): in the Home Assistant app the sidebar is a sign-in of its own, fixed by the profile,
// and AUTH_MODE decides only the optional direct port. Without these words an administrator takes "Sign-in mode"
// and "Roles" for settings of the sidebar. An administrator who came in through the sidebar cannot confirm a
// change (sysStepUp), so the cards show their values as text instead of controls whose save the server would
// refuse after the fact; a secret shows only that a value is stored. Outside the app nothing changes.
func TestSigninTabInTheHomeAssistantApp(t *testing.T) {
	const secret = "fake-oidc-secret-443"
	e := sysEnvStored(t, map[string]store.SystemSetting{
		"OIDC_ISSUER":        {Key: "OIDC_ISSUER", Value: "https://idp.example/"},
		"OIDC_CLIENT_SECRET": {Key: "OIDC_CLIENT_SECRET", Value: secret, Secret: true, Target: "https://idp.example:443"},
	}, "TASMOFLEET_INGRESS_LISTEN=:8099")

	// an administrator on the direct port (a local one): controls as before, with the sidebar row and the words
	direct := signinTab(t, e, "local")
	for _, want := range []string{"Home Assistant sidebar", "Home Assistant app", "Direct port", "On the direct port the local admin always works as a fallback.",
		"A Home Assistant sign-in is always Admin.", `name="v.AUTH_MODE"`, "Asks you to confirm", "Test sign-in provider"} {
		if !strings.Contains(direct, want) {
			t.Errorf("direct-port admin: the tab lacks %q", want)
		}
	}
	if strings.Contains(direct, "View only.") || strings.Contains(direct, "How people sign in") {
		t.Error("direct-port admin: the tab is view only or keeps the old label")
	}

	// an administrator from the sidebar: values as text, nothing to confirm, nothing to test
	got := signinTab(t, e, auth.ModeIngress)
	for _, want := range []string{"View only.", "open the direct port and sign in as a local admin", "Home Assistant sidebar", "Direct port", `class="sf-ro`, "A value is stored", "https://idp.example/"} {
		if !strings.Contains(got, want) {
			t.Errorf("sidebar admin: the tab lacks %q", want)
		}
	}
	for _, no := range []string{`name="v.AUTH_MODE"`, `name="v.OIDC_`, `name="v.ADMIN_GROUPS"`, "Asks you to confirm", "Needs restart", "Test sign-in provider", "Reset to default", secret} {
		if strings.Contains(got, no) {
			t.Errorf("sidebar admin: the tab still has %q", no)
		}
	}

	// Why: with INGRESS_LISTEN empty the app is not in Home Assistant, and the tab must read exactly as before: there is
	// no sidebar to explain, and "Direct port" would name the only port there is.
	e = sysEnvStored(t, map[string]store.SystemSetting{})
	for _, method := range []string{"local", auth.ModeIngress} {
		got := signinTab(t, e, method)
		for _, no := range []string{"Home Assistant", "Direct port", "On the direct port"} {
			if strings.Contains(got, no) {
				t.Errorf("%s without INGRESS_LISTEN: the tab names %q", method, no)
			}
		}
		if !strings.Contains(got, "How people sign in") || !strings.Contains(got, "Asks you to confirm") {
			t.Errorf("%s without INGRESS_LISTEN: the tab lost its label or its badge", method)
		}
	}
}
