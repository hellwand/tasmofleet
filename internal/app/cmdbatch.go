package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/store"
)

// principalResolver tells the OTA engine who a stored job creator is now. The
// identity is the pair (sign-in method, subject), because subjects are not
// unique across methods. A local account is read from the account store (role,
// disabled) and only under the reserved "local:" prefix, which no other method
// may use. Single sign-on, header and Home Assistant (ingress) users are known by the role in their
// principal record (written at sign-in and at each successful OIDC re-check, for header and ingress
// users at most every few minutes), and only if the record was written by the same method; an unknown
// method, a missing record, another method's record or no role fails closed.
//
// For jobs (Current) that stored role is valid for maxAge (SESSION_MAX) after it was last confirmed
// (#1600): no session can be older, so a role nobody confirmed for that long is no longer known, and
// the job refuses with ErrRoleExpired. Browser push (isAdmin) reads the stored role without this age
// rule, so notifications never pause for want of a visit (maintainer decision of 2026-12-06).
type principalResolver struct {
	local interface {
		GetLocalUser(ctx context.Context, username string) (store.LocalUser, error)
	}
	dir store.PrincipalStore
	// maxAge and clk drive the age rule of Current; a zero maxAge or a nil clk fails closed there.
	// isAdmin needs neither.
	maxAge time.Duration
	clk    clock.Clock
}

// ErrRoleExpired: the stored role of a single sign-on, header or Home Assistant user was last confirmed
// longer ago than SESSION_MAX (or never with a time), so no job runs in that user's name until they are
// seen again (#1600). It is no principalRefusal: it says nothing about whether the person still is
// someone, it only says TasmoFleet has not seen them for too long.
var ErrRoleExpired = errors.New("sign in again")

const localSubjectPrefix = "local:"

// principalRefusal is a definite answer of the resolver: the principal is not (or no longer) someone (unknown
// method, account gone or disabled, another method's record, no role, never signed in). Any other error
// of Current is either ErrRoleExpired (the role was not confirmed for too long) or a failure to read (the
// store); neither says the person is gone. All fail closed for jobs; only the push channel (isAdmin)
// tells a refusal from a failure to read, and it never sees ErrRoleExpired.
type principalRefusal string

func (r principalRefusal) Error() string { return string(r) }

// Current is the principal a job runs as now: stored applies, and for every method but local the role
// must have been confirmed within maxAge. A confirmation time ahead of the clock (the clock went back) is
// accepted by the same margin, so even a far-future time cannot make a role permanent.
func (r principalResolver) Current(ctx context.Context, method, subject string) (model.Principal, error) {
	p, confirmed, err := r.stored(ctx, method, subject)
	if err != nil || method == auth.ModeLocal {
		return p, err
	}
	if r.maxAge <= 0 || r.clk == nil {
		return model.Principal{}, errors.New("this server cannot tell how old the role of this user is")
	}
	if age := r.clk.Now().Sub(confirmed); confirmed.IsZero() || age > r.maxAge || age < -r.maxAge {
		return model.Principal{}, fmt.Errorf("the role of this user was last confirmed more than SESSION_MAX ago, %w", ErrRoleExpired)
	}
	return p, nil
}

// stored is the principal as the account store or the principal record holds it, with the time the
// record's role was last confirmed (zero for a local account), without any age rule.
func (r principalResolver) stored(ctx context.Context, method, subject string) (model.Principal, time.Time, error) {
	switch method {
	case auth.ModeLocal:
		name, ok := strings.CutPrefix(subject, localSubjectPrefix)
		if !ok {
			return model.Principal{}, time.Time{}, principalRefusal("not a local account")
		}
		u, err := r.local.GetLocalUser(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return model.Principal{}, time.Time{}, principalRefusal(fmt.Sprintf("the account %q is gone", name))
		}
		if err != nil {
			return model.Principal{}, time.Time{}, fmt.Errorf("read the account %q: %w", name, err)
		}
		if u.Disabled {
			return model.Principal{}, time.Time{}, principalRefusal(fmt.Sprintf("the account %q is disabled", name))
		}
		return model.Principal{Subject: subject, Name: name, Role: u.Role, Method: auth.ModeLocal}, time.Time{}, nil
	case auth.ModeOIDC, auth.ModeHeader, auth.ModeIngress:
	default:
		return model.Principal{}, time.Time{}, principalRefusal("the sign-in method of the creator is unknown")
	}
	if strings.HasPrefix(subject, localSubjectPrefix) {
		return model.Principal{}, time.Time{}, principalRefusal("the subject belongs to the local accounts")
	}
	recs, err := r.dir.ListPrincipals(ctx)
	if err != nil {
		return model.Principal{}, time.Time{}, err
	}
	wantKind := auth.KindOf(method)
	for _, rec := range recs {
		if rec.Subject != subject {
			continue
		}
		if rec.Kind != wantKind {
			return model.Principal{}, time.Time{}, principalRefusal("the subject is recorded for another sign-in method")
		}
		role, ok := map[string]model.Role{"admin": model.RoleAdmin, "operator": model.RoleOperator}[rec.Role]
		if !ok {
			return model.Principal{}, time.Time{}, principalRefusal("no role is known for this user")
		}
		return model.Principal{Subject: subject, Name: rec.DisplayName, Role: role, Method: method}, rec.LastLogin, nil
	}
	return model.Principal{}, time.Time{}, principalRefusal("this user has not signed in")
}

// isAdmin is notify.OwnerIsAdmin: whether the owner of a Web Push subscription is an admin now (#610).
// A principalRefusal is a definite no (the subscription is removed); a failure to read is returned as an error
// (the subscription is kept and this push skipped), so a database hiccup does not wipe them all.
// It reads the stored role without the age rule of Current (#1600): push keeps working without a visit
// and stops only on a cleared role, a deactivated or deleted account, or an unsubscribe.
func (r principalResolver) isAdmin(ctx context.Context, method, subject string) (bool, error) {
	p, _, err := r.stored(ctx, method, subject)
	var no principalRefusal
	if errors.As(err, &no) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return p.Role >= model.RoleAdmin, nil
}

// lockedCommandBatch starts "Send command" transactions. Like lockedPolicyFix
// it takes the lock of every device while the jobs are created; a device that
// somebody else holds is left out with the holder named.
type lockedCommandBatch struct {
	e *ota.Engine
	g deviceGuard
}

func (l lockedCommandBatch) Submit(ctx context.Context, actor string, reqs []ota.PolicyRequest) (model.BatchID, []ota.Refusal, error) {
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	var free []ota.PolicyRequest
	var skipped []ota.Refusal
	seen := map[model.DeviceID]bool{}
	for _, r := range reqs {
		if seen[r.DeviceID] {
			free = append(free, r) // the engine reports the duplicate itself
			continue
		}
		seen[r.DeviceID] = true
		release, holder, ok := l.g.acquire(ctx, r.DeviceID, "command")
		if !ok {
			skipped = append(skipped, ota.Refusal{DeviceID: r.DeviceID, Reason: devlock.BusyError{Holder: holder}.Error()})
			continue
		}
		releases = append(releases, release)
		free = append(free, r)
	}
	if len(free) == 0 {
		return 0, skipped, ota.ErrNothingToFix
	}
	id, more, err := l.e.SubmitCommand(ctx, actor, free)
	return id, append(skipped, more...), err
}

// lockedBackupBatch starts "Back up" transactions. Like lockedCommandBatch it
// takes the lock of every device while the jobs are created; a device that
// somebody else holds is left out with the holder named.
type lockedBackupBatch struct {
	e *ota.Engine
	g deviceGuard
}

func (l lockedBackupBatch) Submit(ctx context.Context, actor string, ids []model.DeviceID, opt ota.BackupOptions) (model.BatchID, []ota.Refusal, error) {
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	var free []model.DeviceID
	var skipped []ota.Refusal
	seen := map[model.DeviceID]bool{}
	for _, id := range ids {
		if seen[id] {
			free = append(free, id) // the engine reports the duplicate itself
			continue
		}
		seen[id] = true
		release, holder, ok := l.g.acquire(ctx, id, "backup")
		if !ok {
			skipped = append(skipped, ota.Refusal{DeviceID: id, Reason: devlock.BusyError{Holder: holder}.Error()})
			continue
		}
		releases = append(releases, release)
		free = append(free, id)
	}
	if len(free) == 0 {
		return 0, skipped, ota.ErrNothingToFix
	}
	id, more, err := l.e.SubmitBackupWith(ctx, actor, free, opt)
	return id, append(skipped, more...), err
}
