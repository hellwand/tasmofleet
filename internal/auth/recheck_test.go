package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/testutil/oidcmock"
)

// refreshGate wraps the IdP client: it counts refresh-token grants and can
// make them fail, like an IdP that revoked the user's grant.
type refreshGate struct {
	next    http.RoundTripper
	fail    atomic.Bool
	refresh atomic.Int32
	strip   atomic.Bool // drop refresh_token from the code-exchange response (an IdP without offline_access)
	noID    atomic.Bool // drop id_token from the refresh response
	// afterRefresh, if set, runs once the refresh answer has been read in full, before it is handed on.
	afterRefresh func()
}

func (g *refreshGate) RoundTrip(r *http.Request) (*http.Response, error) {
	refresh := r.Method == http.MethodPost && r.Body != nil && peekGrant(r) == "refresh_token"
	if refresh {
		g.refresh.Add(1)
		if g.fail.Load() {
			return nil, errors.New("idp unreachable (test)")
		}
	}
	resp, err := g.next.RoundTrip(r)
	dropID := refresh && g.noID.Load()
	if err == nil && refresh && g.afterRefresh != nil {
		body, rerr := io.ReadAll(resp.Body)
		if cerr := resp.Body.Close(); rerr == nil {
			rerr = cerr
		}
		if rerr != nil {
			return nil, rerr
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		g.afterRefresh()
	}
	if err != nil || !g.strip.Load() && !dropID || r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/token/") && !strings.Contains(r.URL.Path, "token") {
		return resp, err
	}
	body, rerr := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); rerr == nil {
		rerr = cerr
	}
	if rerr != nil {
		return nil, rerr
	}
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		if g.strip.Load() {
			delete(m, "refresh_token")
		}
		if dropID {
			delete(m, "id_token")
		}
		body, _ = json.Marshal(m) //nolint:errcheck // a map[string]any always marshals
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return resp, nil
}

func recheckEnv(t *testing.T, opts ...envOpt) (*env, *refreshGate) {
	t.Helper()
	g := &refreshGate{}
	e := newEnv(t, ModeOIDC, append([]envOpt{func(o *Options) {
		c := *o.OIDC.HTTPClient
		g.next = c.Transport
		c.Transport = g
		o.OIDC.HTTPClient = &c
	}}, opts...)...)
	return e, g
}

func loginAlice(t *testing.T, e *env, u oidcmock.User) *browser {
	t.Helper()
	b := e.browser()
	if r := b.get(b.startOIDC("/", u)); r.code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", r.code, r.body)
	}
	return b
}

// Why: without a re-check, a user removed from the admin group at the IdP
// keeps admin rights until SESSION_MAX (spec §15.1).
func TestRecheckAppliesGroupChangesFromTheIdP(t *testing.T) {
	e, g := recheckEnv(t)
	b := loginAlice(t, e, alice)
	if s := e.sessions.all(); len(s) != 1 || s[0].RefreshToken == "" || s[0].RecheckedAt.IsZero() {
		t.Fatalf("the login must keep the refresh token: %+v", s)
	}
	// Within the interval nothing is asked of the IdP.
	e.clock.Advance(14 * time.Minute)
	if r := b.post("/admin-action", nil); r.code != http.StatusOK || g.refresh.Load() != 0 {
		t.Fatalf("before the interval: %d, refreshes %d", r.code, g.refresh.Load())
	}
	// At the IdP alice is demoted to the operator group.
	e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"fleet-ops"} })
	e.clock.Advance(2 * time.Minute)
	if r := b.get("/viewer"); r.code != http.StatusOK {
		t.Fatalf("operator may still read: %d", r.code)
	}
	if g.refresh.Load() != 1 {
		t.Fatalf("refreshes = %d, want 1", g.refresh.Load())
	}
	if r := b.post("/admin-action", nil); r.code != http.StatusForbidden {
		t.Fatalf("the role downgrade was not applied: %d", r.code)
	}
	if s := e.sessions.all()[0]; s.Principal.Role != model.RoleOperator || !s.RecheckedAt.Equal(e.clock.Now()) {
		t.Fatalf("session after re-check: %+v", s)
	}
	// Losing every mapped group ends the session.
	e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"family"} })
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code == http.StatusOK {
		t.Fatal("a user without a mapped group kept the session")
	}
	if n := len(e.sessions.all()); n != 0 {
		t.Fatalf("the ended session was not deleted (%d left)", n)
	}
	if a := e.audit.last(); a.Action != "auth.session.recheck" || a.Result != "denied: no matching group" {
		t.Errorf("audit %+v", a)
	}
}

// Why: if the IdP cannot confirm the user any more (grant revoked, account
// deleted), trusting the stale groups is what the re-check exists to avoid.
func TestRecheckFailureEndsTheSession(t *testing.T) {
	e, g := recheckEnv(t)
	b := loginAlice(t, e, alice)
	g.fail.Store(true)
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code == http.StatusOK {
		t.Fatal("the session survived a failed refresh")
	}
	if len(e.sessions.all()) != 0 {
		t.Fatal("session not deleted")
	}
}

func TestRecheckRejectsOtherSubject(t *testing.T) {
	e, _ := recheckEnv(t)
	b := loginAlice(t, e, alice)
	e.idp.TamperNextIDToken(func(c map[string]any) { c["sub"] = "someone-else" })
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code == http.StatusOK {
		t.Fatal("a refresh that returns another subject was accepted")
	}
}

// Why: rotating refresh tokens are single use; two parallel requests must
// not both spend the token, or the loser would end a healthy session.
func TestRecheckRunsOncePerInterval(t *testing.T) {
	e, g := recheckEnv(t)
	b := loginAlice(t, e, alice)
	e.clock.Advance(16 * time.Minute)
	done := make(chan int, 4)
	for range 4 {
		go func() { done <- b.get("/viewer").code }()
	}
	for range 4 {
		if code := <-done; code != http.StatusOK {
			t.Errorf("parallel request: %d", code)
		}
	}
	if g.refresh.Load() != 1 {
		t.Fatalf("refreshes = %d, want exactly 1", g.refresh.Load())
	}
}

// Why: an IdP that issues no refresh token cannot be re-checked; that must
// not lock everybody out (the session limits still bound it), but it must be
// visible: no RecheckedAt, no refresh traffic.
func TestNoRefreshTokenMeansNoRecheck(t *testing.T) {
	e, g := recheckEnv(t)
	b := loginAlice(t, e, alice)
	e.sessions.mu.Lock()
	for k, s := range e.sessions.m {
		s.RefreshToken = ""
		e.sessions.m[k] = s
	}
	e.sessions.mu.Unlock()
	e.clock.Advance(time.Hour)
	if r := b.get("/viewer"); r.code != http.StatusOK || g.refresh.Load() != 0 {
		t.Fatalf("%d, refreshes %d", r.code, g.refresh.Load())
	}
}

// The same path against the real store: the token round-trips through the
// sealed column and rotates on every re-check.
func TestRecheckWithSQLiteStore(t *testing.T) {
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "t.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) //nolint:errcheck // temp DB
	e, g := recheckEnv(t, func(o *Options) { o.Sessions = db })
	b := loginAlice(t, e, alice)
	e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"fleet-ops"} })
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code != http.StatusOK {
		t.Fatalf("viewer: %d", r.code)
	}
	if r := b.post2(db, "/admin-action"); r.code != http.StatusForbidden {
		t.Fatalf("downgrade through SQLite: %d", r.code)
	}
	if g.refresh.Load() != 1 {
		t.Fatalf("refreshes = %d", g.refresh.Load())
	}
}

// post2 posts with the CSRF token read from a real store (the env's fake
// holds no sessions then).
func (b *browser) post2(db *store.SQLite, path string) resp {
	b.t.Helper()
	s, err := db.GetSession(b.t.Context(), hashID(b.cookie(CookieInsecure)))
	if err != nil {
		b.t.Fatal(err)
	}
	return b.do(http.MethodPost, path, map[string][]string{"csrf": {s.CSRFToken}}, nil)
}

// Why: an IdP that issues no refresh token cannot be re-checked. Trusting
// the stored groups for 12 h would defeat the group revocation, so such a
// session lives one re-check interval and the user signs in again (silently,
// if the IdP session is alive).
func TestSessionWithoutRefreshTokenIsCappedToTheRecheckInterval(t *testing.T) {
	e, g := recheckEnv(t)
	g.strip.Store(true)
	b := loginAlice(t, e, alice)
	s := e.sessions.all()
	if len(s) != 1 || s[0].RefreshToken != "" {
		t.Fatalf("sessions %+v", s)
	}
	if got := s[0].ExpiresAt.Sub(s[0].CreatedAt); got != 15*time.Minute {
		t.Fatalf("session lifetime %v, want the 15 min re-check interval", got)
	}
	e.clock.Advance(14 * time.Minute)
	if r := b.get("/viewer"); r.code != http.StatusOK {
		t.Fatalf("within the interval: %d", r.code)
	}
	e.clock.Advance(2 * time.Minute)
	if r := b.get("/viewer"); r.code == http.StatusOK {
		t.Fatal("a session without refresh token outlived the re-check interval")
	}
	// With a refresh token the session keeps its normal lifetime.
	g.strip.Store(false)
	b = loginAlice(t, e, alice)
	if got := e.sessions.all()[0].ExpiresAt.Sub(e.sessions.all()[0].CreatedAt); got != 12*time.Hour {
		t.Fatalf("normal lifetime %v", got)
	}
	_ = b
}

// principalRow is the principal record of subject as the directory holds it.
func (e *env) principalRow(subject string) store.PrincipalRecord {
	e.dir.mu.Lock()
	defer e.dir.mu.Unlock()
	return e.dir.rows[subject]
}

// Why (#1600): jobs run in a single sign-on user's name only while the role in their principal record was
// confirmed within SESSION_MAX. For OIDC that record used to be written only at sign-in, so an admin who
// stays signed in and whose groups the IdP confirms at every re-check would see their jobs refused after
// SESSION_MAX, and a demotion at the IdP never reached the record that jobs and push read. A successful
// re-check records the confirmed role and time; a successful refresh whose groups map to no role is the
// IdP's no and records the cleared role (as a refused sign-in does), which refuses jobs and push alike.
func TestRecheckRecordsTheRoleTheIdPConfirmed(t *testing.T) {
	e, g := recheckEnv(t)
	b := loginAlice(t, e, alice)
	signedIn := e.principalRow(alice.Subject)
	if signedIn.Role != "admin" || !signedIn.LastLogin.Equal(e.clock.Now()) {
		t.Fatalf("row after sign-in %+v", signedIn)
	}
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code != http.StatusOK || g.refresh.Load() != 1 {
		t.Fatalf("re-check: %d, refreshes %d", r.code, g.refresh.Load())
	}
	if row := e.principalRow(alice.Subject); row.Role != "admin" || !row.LastLogin.Equal(e.clock.Now()) || row.Kind != "sso" {
		t.Fatalf("a confirmed role was not recorded: %+v", row)
	}
	// Demoted at the IdP: the record says operator at once, so a job of alice is no admin job any more.
	e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"fleet-ops"} })
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code != http.StatusOK {
		t.Fatalf("operator re-check: %d", r.code)
	}
	if row := e.principalRow(alice.Subject); row.Role != "operator" || !row.LastLogin.Equal(e.clock.Now()) {
		t.Fatalf("the demotion did not reach the record: %+v", row)
	}
	// No mapped group: the IdP said no; the record is cleared and the session ends.
	e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"family"} })
	e.clock.Advance(16 * time.Minute)
	if r := b.get("/viewer"); r.code == http.StatusOK {
		t.Fatal("a user without a mapped group kept the session")
	}
	if row := e.principalRow(alice.Subject); row.Role != "none" || !row.LastLogin.Equal(e.clock.Now()) {
		t.Fatalf("the IdP's no was not recorded as the cleared role: %+v", row)
	}
}

// Why (#1600, maintainer decision of 2026-12-06): a sign-in the IdP refuses is one of the ends of push and
// jobs for that user. An admin whose groups the IdP no longer maps signs in again and gets the 403; that
// refusal must clear the role in the principal record, which jobs and the push owner check read, or the
// admin's push subscriptions keep receiving events although the IdP said no (header and Home Assistant
// refusals already clear it).
func TestRefusedOIDCSignInClearsTheRecordedRole(t *testing.T) {
	e := newEnv(t, ModeOIDC)
	loginAlice(t, e, alice)
	if row := e.principalRow(alice.Subject); row.Role != "admin" {
		t.Fatalf("row after sign-in %+v", row)
	}
	e.clock.Advance(time.Hour)
	demoted := alice
	demoted.Groups = []string{"family"}
	b := e.browser()
	if r := b.get(b.startOIDC("/", demoted)); r.code != http.StatusForbidden {
		t.Fatalf("sign-in without a mapped group: %d %s", r.code, r.body)
	}
	if row := e.principalRow(alice.Subject); row.Role != "none" || row.Kind != "sso" || !row.LastLogin.Equal(e.clock.Now()) {
		t.Fatalf("the refused sign-in did not clear the recorded role: %+v", row)
	}
}

// Why (#1600, maintainer decision of 2026-12-06): a failed re-check is not the IdP's verdict on the user.
// An IdP outage, a rotated key or a broken answer must not clear the stored role, or every push
// subscription of that admin would be removed (the push owner check reads that record) and nothing tells
// them. Only the session ends, as before. Each failure leaves the principal record exactly as the sign-in
// wrote it. (A refresh answer whose claims cannot be decoded is not reachable through the mock IdP; it
// takes the same end() path as the rows below.)
func TestFailedRecheckLeavesThePrincipalRecordAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt func(e *env, g *refreshGate)
		direct  bool // call the re-check directly; its context ends once the IdP answered
	}{
		"IdP unreachable": {breakIt: func(_ *env, g *refreshGate) { g.fail.Store(true) }},
		"no id_token":     {breakIt: func(_ *env, g *refreshGate) { g.noID.Store(true) }},
		"invalid id_token": {breakIt: func(e *env, _ *refreshGate) {
			e.idp.TamperNextIDToken(func(c map[string]any) { c["aud"] = "someone-else" })
		}},
		"subject changed": {breakIt: func(e *env, _ *refreshGate) {
			e.idp.TamperNextIDToken(func(c map[string]any) { c["sub"] = "someone-else" })
		}},
		"request ended": {breakIt: func(e *env, _ *refreshGate) {
			e.idp.TamperNextIDToken(func(c map[string]any) { c["groups"] = []any{"family"} })
		}, direct: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, g := recheckEnv(t)
			b := loginAlice(t, e, alice)
			before := e.principalRow(alice.Subject)
			tc.breakIt(e, g)
			e.clock.Advance(16 * time.Minute)
			if tc.direct {
				// The IdP answers (no mapped group), and the request ends while the answer is read: that is
				// the client going away, no verdict of the IdP.
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				g.afterRefresh = cancel
				if _, err := e.svc.recheck(ctx, e.sessions.all()[0]); !errors.Is(err, context.Canceled) {
					t.Fatalf("re-check with an ended request: %v", err)
				}
			} else if r := b.get("/viewer"); r.code == http.StatusOK {
				t.Fatal("the session survived a failed re-check")
			}
			if after := e.principalRow(alice.Subject); after != before {
				t.Fatalf("a failed re-check changed the principal record:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}
