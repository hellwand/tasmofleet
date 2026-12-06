package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

type fakeLocal map[string]store.LocalUser

func (f fakeLocal) GetLocalUser(_ context.Context, name string) (store.LocalUser, error) {
	if u, ok := f[name]; ok {
		return u, nil
	}
	return store.LocalUser{}, store.ErrNotFound
}

type fakeDir []store.PrincipalRecord

// resolverNow is the time of the resolver tests; a role confirmed at resolverNow is fresh.
var resolverNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// withSessionMax gives r the job lifetime of a stored role the server runs with (SESSION_MAX 12 h) and a
// clock at resolverNow.
func withSessionMax(r principalResolver) principalResolver {
	r.maxAge, r.clk = 12*time.Hour, fixedClock{now: resolverNow}
	return r
}

func (f fakeDir) UpsertPrincipal(context.Context, store.PrincipalRecord) error { return nil }
func (f fakeDir) ListPrincipals(context.Context) ([]store.PrincipalRecord, error) {
	return f, nil
}

// Why (security review): the subject alone does not say who someone is. A local
// admin and a header operator can spell the same subject; a job created by the
// operator must never run with the admin's role, and the admin's job must run
// as the admin whatever a header user of the same name is.
func TestResolverSeparatesSignInMethodsThatShareASubject(t *testing.T) {
	r := withSessionMax(principalResolver{
		local: fakeLocal{"alice": {Username: "alice", Role: model.RoleAdmin}},
		dir: fakeDir{
			{Subject: "local:alice", Kind: "header", Role: "operator", DisplayName: "alice", LastLogin: resolverNow}, // a header user claiming the local spelling
			{Subject: "alice", Kind: "header", Role: "operator", LastLogin: resolverNow},
			{Subject: "sso-1", Kind: "sso", Role: "admin", LastLogin: resolverNow},
		},
	})
	ctx := context.Background()

	// the header operator "local:alice" is never resolved to the local admin
	if p, err := r.Current(ctx, "header", "local:alice"); err == nil {
		t.Fatalf("a header user must not resolve under the local prefix: %+v", p)
	}
	// the local admin's own job runs as the local admin, not as the header record
	p, err := r.Current(ctx, "local", "local:alice")
	if err != nil || p.Role != model.RoleAdmin || p.Method != "local" {
		t.Fatalf("local admin: %+v %v", p, err)
	}
	// a plain header operator stays an operator (the engine then refuses the step)
	if p, err := r.Current(ctx, "header", "alice"); err != nil || p.Role != model.RoleOperator {
		t.Fatalf("header operator: %+v %v", p, err)
	}
	// the same subject claimed as another method is ambiguous: refused
	if _, err := r.Current(ctx, "oidc", "alice"); err == nil {
		t.Fatal("an OIDC job for a subject recorded as a header user must fail closed")
	}
	if _, err := r.Current(ctx, "header", "sso-1"); err == nil {
		t.Fatal("a header job for a subject recorded as SSO must fail closed")
	}
	if p, err := r.Current(ctx, "oidc", "sso-1"); err != nil || p.Role != model.RoleAdmin {
		t.Fatalf("sso admin: %+v %v", p, err)
	}
	// local method needs the local prefix; jobs from before the method was stored never resolve
	if _, err := r.Current(ctx, "local", "alice"); err == nil {
		t.Fatal("a local job needs the local: subject")
	}
	for _, m := range []string{"", "future"} {
		if _, err := r.Current(ctx, m, "local:alice"); err == nil {
			t.Fatalf("method %q must not resolve", m)
		}
	}
}

// Why (#443): a job an admin queued from the Home Assistant sidebar must run as that admin, and only as
// long as the principals table says they are one: a "none" row (they lost system-admin) or a row of
// another method for the same subject refuses the job.
func TestResolverKnowsHomeAssistantAdmins(t *testing.T) {
	r := withSessionMax(principalResolver{dir: fakeDir{
		{Subject: "ha:8f3c", Kind: "ingress", Role: "admin", DisplayName: "Anna", LastLogin: resolverNow},
		{Subject: "ha:demoted", Kind: "ingress", Role: "none", LastLogin: resolverNow},
		{Subject: "ha:hdr", Kind: "header", Role: "admin", LastLogin: resolverNow},
	}})
	ctx := context.Background()
	p, err := r.Current(ctx, "ingress", "ha:8f3c")
	if err != nil || p.Role != model.RoleAdmin || p.Method != "ingress" || p.Name != "Anna" {
		t.Fatalf("ingress admin: %+v %v", p, err)
	}
	if _, err := r.Current(ctx, "header", "ha:8f3c"); err == nil {
		t.Error("a header job for a Home Assistant subject must fail closed")
	}
	if _, err := r.Current(ctx, "ingress", "ha:hdr"); err == nil {
		t.Error("an ingress job for a subject recorded by the header method must fail closed")
	}
	if _, err := r.Current(ctx, "ingress", "ha:demoted"); err == nil {
		t.Error("a demoted Home Assistant user must not run jobs")
	}
}

// Why: gone, disabled, no role and never signed in all fail closed.
func TestResolverFailsClosed(t *testing.T) {
	r := principalResolver{
		local: fakeLocal{"off": {Username: "off", Role: model.RoleAdmin, Disabled: true}},
		dir:   fakeDir{{Subject: "norole", Kind: "sso"}},
	}
	ctx := context.Background()
	for name, tc := range map[string]struct{ method, subject string }{
		"disabled":        {"local", "local:off"},
		"gone":            {"local", "local:nobody"},
		"no role":         {"oidc", "norole"},
		"never signed in": {"header", "stranger"},
	} {
		if _, err := r.Current(ctx, tc.method, tc.subject); err == nil {
			t.Errorf("%s resolved", name)
		}
	}
}

type failingLocal struct{}

func (failingLocal) GetLocalUser(context.Context, string) (store.LocalUser, error) {
	return store.LocalUser{}, errors.New("database is locked")
}

type failingDir struct{ fakeDir }

func (failingDir) ListPrincipals(context.Context) ([]store.PrincipalRecord, error) {
	return nil, errors.New("database is locked")
}

// Why (#610): a Web Push subscription is removed when its owner is no longer an admin, and kept when the
// role could not be read. If a store failure counted as "no longer an admin", one database hiccup during
// an event would delete every subscription; if a refusal counted as a failure, a demoted or deleted admin's
// browser would keep its row forever.
func TestPushOwnerCheckTellsAStoreFailureFromARefusal(t *testing.T) {
	ctx := context.Background()
	r := principalResolver{
		local: fakeLocal{"admin": {Username: "admin", Role: model.RoleAdmin}, "op": {Username: "op", Role: model.RoleOperator},
			"off": {Username: "off", Role: model.RoleAdmin, Disabled: true}},
		dir: fakeDir{{Subject: "sso-admin", Kind: "sso", Role: "admin"}, {Subject: "sso-op", Kind: "sso", Role: "operator"}, {Subject: "norole", Kind: "sso"}},
	}
	for name, tc := range map[string]struct {
		method, subject string
		admin           bool
	}{
		"local admin":     {"local", "local:admin", true},
		"sso admin":       {"oidc", "sso-admin", true},
		"local operator":  {"local", "local:op", false},
		"sso operator":    {"oidc", "sso-op", false},
		"disabled":        {"local", "local:off", false},
		"gone":            {"local", "local:nobody", false},
		"no role":         {"oidc", "norole", false},
		"never signed in": {"header", "stranger", false},
		"other method":    {"header", "sso-admin", false},
		"unknown method":  {"", "local:admin", false},
	} {
		admin, err := r.isAdmin(ctx, tc.method, tc.subject)
		if err != nil || admin != tc.admin {
			t.Errorf("%s: admin=%v err=%v, want a definite %v", name, admin, err, tc.admin)
		}
	}
	for name, fr := range map[string]principalResolver{
		"account store": {local: failingLocal{}, dir: fakeDir{}},
		"principals":    {local: fakeLocal{}, dir: failingDir{}},
	} {
		method, subject := "local", "local:admin"
		if name == "principals" {
			method, subject = "oidc", "sso-admin"
		}
		if admin, err := fr.isAdmin(ctx, method, subject); err == nil || admin {
			t.Errorf("%s failing: admin=%v err=%v, want an error (not a definite no)", name, admin, err)
		}
		// the OTA engine still fails closed on it
		if _, err := fr.Current(ctx, method, subject); err == nil {
			t.Errorf("%s failing: Current resolved", name)
		}
	}
}

// Why (#1600): a job of a single sign-on, header or Home Assistant user runs with the role their principal
// record holds, and that record is written only when the user is seen (sign-in, the header write every few
// minutes, ingress admission, the OIDC re-check). Without an age limit, an admin demoted at the IdP, the
// proxy or Home Assistant keeps running jobs as admin for as long as they stay away. The stored role is
// valid for SESSION_MAX after it was last confirmed, as no session can be older; after that the job refuses
// with "sign in again". A local account is read live from the account store and has no such limit.
func TestResolverRoleExpiresForJobsAfterSessionMax(t *testing.T) {
	const sessionMax = 12 * time.Hour
	ago := func(d time.Duration) time.Time { return resolverNow.Add(-d) }
	for name, tc := range map[string]struct {
		confirmed time.Time
		valid     bool
	}{
		"confirmed just now":                {resolverNow, true},
		"inside the window":                 {ago(sessionMax - time.Minute), true},
		"exactly SESSION_MAX ago":           {ago(sessionMax), true},
		"one second past the window":        {ago(sessionMax + time.Second), false},
		"a day ago":                         {ago(24 * time.Hour), false},
		"never confirmed":                   {time.Time{}, false},
		"slightly ahead (clock went back)":  {resolverNow.Add(time.Hour), true},
		"far ahead is not a permanent role": {resolverNow.Add(sessionMax + time.Second), false},
	} {
		for _, tm := range []struct{ method, kind string }{{"oidc", "sso"}, {"header", "header"}, {"ingress", "ingress"}} {
			t.Run(name+"/"+tm.method, func(t *testing.T) {
				r := withSessionMax(principalResolver{dir: fakeDir{{Subject: "u1", Kind: tm.kind, Role: "admin", DisplayName: "Uma", LastLogin: tc.confirmed}}})
				p, err := r.Current(context.Background(), tm.method, "u1")
				if tc.valid {
					if err != nil || p.Role != model.RoleAdmin {
						t.Fatalf("Current = %+v %v, want the stored admin role", p, err)
					}
					return
				}
				if !errors.Is(err, ErrRoleExpired) || p.Role != model.RoleNone {
					t.Fatalf("Current = %+v %v, want ErrRoleExpired and no role", p, err)
				}
				if !strings.HasSuffix(err.Error(), "sign in again") {
					t.Errorf("the reason %q does not tell the user what to do", err)
				}
				// An expired role says nothing about the person: it is no refusal, so nothing treats it as
				// "this user was removed" (the push channel does not read the age at all).
				var no principalRefusal
				if errors.As(err, &no) {
					t.Errorf("ErrRoleExpired must not be a principalRefusal: %v", err)
				}
			})
		}
	}
}

// Why (#1600): the age rule must fail closed when the server did not give the resolver a lifetime or a
// clock, and must leave local accounts alone: their role and disabled flag are read live.
func TestResolverAgeRuleFailsClosedAndSparesLocalAccounts(t *testing.T) {
	ctx := context.Background()
	recs := fakeDir{{Subject: "sso-1", Kind: "sso", Role: "admin", LastLogin: resolverNow}}
	for name, r := range map[string]principalResolver{
		"no lifetime": {dir: recs, clk: fixedClock{now: resolverNow}},
		"no clock":    {dir: recs, maxAge: 12 * time.Hour},
	} {
		if p, err := r.Current(ctx, "oidc", "sso-1"); err == nil {
			t.Errorf("%s: Current resolved %+v", name, p)
		}
	}
	local := fakeLocal{"admin": {Username: "admin", Role: model.RoleAdmin}}
	for name, r := range map[string]principalResolver{
		"with the age rule": withSessionMax(principalResolver{local: local, dir: fakeDir{}}),
		"without it":        {local: local, dir: fakeDir{}},
	} {
		if p, err := r.Current(ctx, "local", "local:admin"); err != nil || p.Role != model.RoleAdmin {
			t.Errorf("%s: local admin = %+v %v", name, p, err)
		}
	}
}

// Why (#1600, maintainer decision of 2026-12-06): browser push keeps working without a visit. The owner
// check of a subscription reads the stored role without the age rule, so an admin who has not been seen for
// longer than SESSION_MAX still gets their notifications; only a cleared role, a deactivated or deleted
// account or an unsubscribe stops them. Guard: it passes before #1600 too and fails if the age rule is
// applied to isAdmin.
func TestPushOwnerCheckIgnoresTheAgeOfTheRole(t *testing.T) {
	r := withSessionMax(principalResolver{dir: fakeDir{
		{Subject: "sso-old", Kind: "sso", Role: "admin", LastLogin: resolverNow.Add(-30 * 24 * time.Hour)},
		{Subject: "ha:old", Kind: "ingress", Role: "admin"}, // never confirmed with a time
		{Subject: "sso-cleared", Kind: "sso", Role: "none", LastLogin: resolverNow.Add(-30 * 24 * time.Hour)},
	}})
	ctx := context.Background()
	for _, tc := range []struct {
		method, subject string
		admin           bool
	}{{"oidc", "sso-old", true}, {"ingress", "ha:old", true}, {"oidc", "sso-cleared", false}} {
		admin, err := r.isAdmin(ctx, tc.method, tc.subject)
		if err != nil || admin != tc.admin {
			t.Errorf("%s: admin=%v err=%v, want a definite %v", tc.subject, admin, err, tc.admin)
		}
	}
}
