package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1599, the #443 security round): an open event stream re-checks its principal every SSERecheck so a
// revoked user stops receiving live data. In header mode (TRUSTED_PROXIES, forward auth) the identity is the
// proxy's headers on the request, and those of an open stream never change: re-reading them keeps the stream
// of a user the proxy no longer admits (removed from the group, signed out) open until it happens to
// reconnect. Like an ingress stream (#1598), a header stream therefore ends at its re-check
// (ErrHeaderRecheck, an ErrUnauthenticated), even when the headers would still say admin; the browser
// reconnects through the proxy, which checks the user again. A local or OIDC session in the same app is
// re-checked from its stored session and must stay open while valid, and an ingress stream keeps its own
// error, so the rule ends exactly the streams whose identity cannot be re-validated on the server.
func TestRecheckEndsHeaderStreamsKeepsSessions(t *testing.T) {
	headerAdmin := func(t *testing.T) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/events", nil)
		r.RemoteAddr = "127.0.0.1:40000" // the env's trusted proxy
		r.Header.Set("X-authentik-username", "boss")
		r.Header.Set("X-authentik-groups", "fleet-admins")
		return r
	}
	withCookies := func(t *testing.T, e *env, b *browser) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+"/events", nil)
		for _, c := range b.c.Jar.Cookies(mustURL(t, e.srv.URL+"/")) {
			r.AddCookie(c)
		}
		return r
	}
	// throughMiddleware runs Recheck inside the auth middleware, as an event stream does, and checks that
	// the connect-time principal was admitted: the stream was open, the re-check is what ends it.
	throughMiddleware := func(t *testing.T, e *env, r *http.Request, admitted string) (model.Principal, error) {
		var p model.Principal
		var err error
		e.svc.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if at, ok := FromContext(r.Context()); !ok || at.Subject != admitted {
				t.Errorf("connect-time principal %+v, want %s", at, admitted)
			}
			p, err = e.svc.Recheck(r)
		})).ServeHTTP(httptest.NewRecorder(), r)
		return p, err
	}
	for _, tc := range []struct {
		name        string
		recheck     func(t *testing.T) (model.Principal, error)
		wantSubject string // empty: the stream ends
		wantErr     error
	}{
		{
			name: "header admin stream ends at its re-check",
			recheck: func(t *testing.T) (model.Principal, error) {
				e := newEnv(t, ModeHeader)
				return throughMiddleware(t, e, headerAdmin(t), "boss")
			},
			wantErr: ErrHeaderRecheck,
		},
		{
			name: "header request without the middleware's context ends too",
			recheck: func(t *testing.T) (model.Principal, error) {
				e := newEnv(t, ModeHeader)
				return e.svc.Recheck(headerAdmin(t))
			},
			wantErr: ErrHeaderRecheck,
		},
		{
			name: "local session in header mode stays open",
			recheck: func(t *testing.T) (model.Principal, error) {
				e := newEnv(t, ModeHeader)
				return throughMiddleware(t, e, withCookies(t, e, e.login("admin", testPassword)), "local:admin")
			},
			wantSubject: "local:admin",
		},
		{
			name: "OIDC session stays open",
			recheck: func(t *testing.T) (model.Principal, error) {
				e, _ := recheckEnv(t)
				return throughMiddleware(t, e, withCookies(t, e, loginAlice(t, e, alice)), alice.Subject)
			},
			wantSubject: alice.Subject,
		},
		{
			name: "ingress stream keeps its own error",
			recheck: func(t *testing.T) (model.Principal, error) {
				e := newEnv(t, ModeHeader)
				var p model.Principal
				var err error
				h := e.svc.Ingress(supervisor)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					p, err = e.svc.Recheck(r)
				}))
				serveIngress(h, ingressReq{method: http.MethodGet, path: "/events", from: supervisor.String(), hdr: haAdmin("8f3c")})
				return p, err
			},
			wantErr: ErrIngressRecheck,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := tc.recheck(t)
			if tc.wantErr == nil {
				if err != nil || p.Subject != tc.wantSubject {
					t.Fatalf("re-checked: %+v %v, want %s: a valid session stream stays open", p, err, tc.wantSubject)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) || !errors.Is(err, ErrUnauthenticated) || p.Subject != "" {
				t.Fatalf("re-checked: %+v %v, want %v (an ErrUnauthenticated) and no principal: the stream ends", p, err, tc.wantErr)
			}
			for _, other := range []error{ErrHeaderRecheck, ErrIngressRecheck} {
				if !errors.Is(tc.wantErr, other) && errors.Is(err, other) {
					t.Errorf("re-checked: %v, it must not be %v", err, other)
				}
			}
		})
	}
}
