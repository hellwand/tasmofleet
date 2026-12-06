package auth

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Texts of the account refusals other sign-in methods keep (#1605 must not change them).
const (
	textLocalName   = "Local accounts set their name in the profile form."
	textIdP         = "Only local accounts are managed here. Your identity comes from the identity provider."
	textHeaderProxy = "Behind a header-authenticating proxy this page is view only: there is nothing to confirm with. Sign in as a local or SSO administrator to change users."
	textConfirm     = "Confirm your identity to change users."
	textLocalStepUp = "A password confirmation is only available for local accounts."
)

// accountWrites are the POST routes that change an account, with a form that would succeed for an
// administrator who is allowed to make the change (and has confirmed it).
func accountWrites() []struct {
	path string
	form url.Values
} {
	return []struct {
		path string
		form url.Values
	}{
		{"/account/password", url.Values{"current": {testPassword}, "new": {newPassword}, "confirm": {newPassword}}},
		{"/account/profile", url.Values{"display_name": {"Mallory"}, "email": {"mallory@example.org"}}},
		{"/account/name", url.Values{"display_name": {"Mallory"}}},
		{"/users", url.Values{"username": {"mallory"}, "password": {"mallory password 1"}, "role": {"admin"}}},
		{"/users/stepup", url.Values{"current": {testPassword}}},
		{"/users/local/ops", url.Values{"action": {"delete"}}},
		{"/users/sessions", url.Values{"subject": {"local:admin"}}},
	}
}

// Why (#1605, safety rule 5, account-lifecycle L12): inside Home Assistant the name, the role and the
// sign-in of a user belong to Home Assistant (Settings › People). A Home Assistant administrator may look
// at the account and Users pages but must not change anything there: a custom display name, a password, a
// local account or someone's sessions changed through ingress would make what TasmoFleet shows drift from
// Home Assistant, and there is no session or password to confirm such a change with. The UI hides the forms
// (#1602); the server must refuse them too, for a request that carries the user's valid CSRF token. The
// answer names Home Assistant, not an identity provider or a header proxy, which do not exist there.
func TestIngressAdminCannotChangeAccounts(t *testing.T) {
	e := localEnv(t)
	e.login("admin", testPassword) // a local session: what POST /users/sessions would end
	h := ingressChain(t, e)
	const subject = "ha:8f3c"
	// The first request records the principal, so SetCustomName would find the row.
	if r := serveIngress(h, ingressReq{method: http.MethodGet, path: "/account", from: supervisor.String(), hdr: haAdmin("8f3c")}); r.Code != http.StatusOK {
		t.Fatalf("GET /account: %d %s", r.Code, r.Body.String())
	}
	if _, ok := e.dir.rows[subject]; !ok {
		t.Fatal("the Home Assistant user has no principals row; the name check below would prove nothing")
	}
	users, sessions := maps.Clone(e.users.users), e.sessions.all()
	for _, c := range accountWrites() {
		t.Run(c.path, func(t *testing.T) {
			c.form.Set(httpx.CSRFField, e.svc.headerToken(subject))
			r := serveIngress(h, ingressReq{method: http.MethodPost, path: c.path, from: supervisor.String(), hdr: haAdmin("8f3c"), form: c.form})
			if r.Code != http.StatusForbidden {
				t.Errorf("status %d, want 403 (Location %q)", r.Code, r.Header().Get("Location"))
			}
			if !strings.Contains(r.Body.String(), ingressAccountText) {
				t.Errorf("the refusal does not name Home Assistant: %s", r.Body.String())
			}
			// The refusals of the other methods (the built-in Users page keeps its own view-only banner).
			for _, wrong := range []string{textIdP, textHeaderProxy, textLocalStepUp, textLocalName} {
				if strings.Contains(r.Body.String(), wrong) {
					t.Errorf("the refusal is %q, which does not fit inside Home Assistant", wrong)
				}
			}
			if got := e.dir.rows[subject].Custom; got != "" {
				t.Errorf("a Home Assistant user stored the display name %q", got)
			}
			if !maps.Equal(users, e.users.users) {
				t.Errorf("a Home Assistant user changed the local accounts: %+v", e.users.users)
			}
			if got := e.sessions.all(); len(got) != len(sessions) {
				t.Errorf("a Home Assistant user ended sessions: %d left of %d", len(got), len(sessions))
			}
		})
	}
	// Looking stays allowed: the guard must not slip onto the GET routes.
	for _, path := range []string{"/account", "/users"} {
		if r := serveIngress(h, ingressReq{method: http.MethodGet, path: path, from: supervisor.String(), hdr: haAdmin("8f3c")}); r.Code != http.StatusOK {
			t.Errorf("GET %s: %d, want 200", path, r.Code)
		}
	}
}

// Why: the Home Assistant sentence is for Home Assistant users only. A local admin who has not confirmed
// is asked to confirm, an SSO or header user still learns that the identity comes from their identity
// provider, and a header admin that there is nothing to confirm with behind the proxy: those answers say
// what the person can do, and #1605 must leave them as they are.
func TestAccountRefusalsOfOtherMethodsKeepTheirTexts(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		e := localEnv(t)
		b := e.login("admin", testPassword)
		for path, want := range map[string]string{
			"/account/name":    textLocalName,
			"/users":           textConfirm,
			"/users/local/ops": textConfirm,
			"/users/sessions":  textConfirm,
		} {
			form := url.Values{"display_name": {"Mallory"}, "username": {"mallory"}, "password": {"mallory password 1"}, "role": {"admin"},
				"action": {"delete"}, "subject": {"local:ops"}}
			r := b.post(path, form)
			if r.code != http.StatusForbidden || !strings.Contains(r.body, want) || strings.Contains(r.body, ingressAccountText) {
				t.Errorf("local admin POST %s: %d, want 403 with %q: %s", path, r.code, want, r.body)
			}
		}
	})
	t.Run("oidc", func(t *testing.T) {
		_, b := oidcAdmin(t)
		for _, path := range []string{"/account/password", "/account/profile"} {
			r := b.do(http.MethodPost, path, url.Values{"csrf": {b.csrfToken()}, "current": {"x"}, "new": {newPassword}, "confirm": {newPassword}}, nil)
			if r.code != http.StatusForbidden || !strings.Contains(r.body, textIdP) || strings.Contains(r.body, ingressAccountText) {
				t.Errorf("OIDC admin POST %s: %d, want 403 with the identity-provider text: %s", path, r.code, r.body)
			}
		}
	})
	t.Run("header", func(t *testing.T) {
		e := newEnv(t, ModeHeader)
		hdr := map[string]string{"X-authentik-username": "boss", "X-authentik-groups": "fleet-admins"}
		for path, want := range map[string]string{
			"/account/password":  textIdP,
			"/account/profile":   textIdP,
			"/users":             textHeaderProxy,
			"/users/local/admin": textHeaderProxy,
			"/users/sessions":    textHeaderProxy,
			"/users/stepup":      textLocalStepUp,
		} {
			form := url.Values{"csrf": {e.svc.headerToken("boss")}, "current": {testPassword}, "new": {newPassword}, "confirm": {newPassword},
				"username": {"mallory"}, "password": {"mallory password 1"}, "role": {"admin"}, "action": {"delete"}, "subject": {"local:admin"}}
			r := e.browser().do(http.MethodPost, path, form, hdr)
			if r.code != http.StatusForbidden || !strings.Contains(r.body, want) || strings.Contains(r.body, ingressAccountText) {
				t.Errorf("header admin POST %s: %d, want 403 with %q: %s", path, r.code, want, r.body)
			}
		}
	})
}

// Why (#1605): the custom display name of POST /account/name is for SSO and header users only. The rule
// used to be a deny-list (refuse local), so Home Assistant users, a sign-in method added later, could set a
// name by default. It is an allow-list now: a sign-in method nobody has weighed for this route is refused,
// and its name stays the one its source sends.
func TestAccountNameRefusesUnknownSignInMethods(t *testing.T) {
	e := newEnv(t, ModeOIDC)
	const subject = "x:1"
	e.dir.rows[subject] = store.PrincipalRecord{Subject: subject, DisplayName: "x"}
	ci := ctxInfo{p: model.Principal{Subject: subject, Name: "x", Method: "future", Role: model.RoleAdmin}}
	req := httptest.NewRequest(http.MethodPost, "/account/name", strings.NewReader(url.Values{"display_name": {"Mallory"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(context.WithValue(req.Context(), infoKey{}, ci))
	w := httptest.NewRecorder()
	e.svc.accountHandlers()["POST /account/name"].ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403 (Location %q)", w.Code, w.Header().Get("Location"))
	}
	if got := e.dir.rows[subject].Custom; got != "" {
		t.Errorf("a principal of an unknown sign-in method stored the display name %q", got)
	}
}
