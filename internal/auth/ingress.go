package auth

import (
	"context"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
)

// Home Assistant ingress (#443, umbrella #209). Inside a Home Assistant app the sidebar opens TasmoFleet
// through the Supervisor's ingress proxy, which connects from one fixed address (INGRESS_PEER), strips
// any copies a client sent and adds the X-Remote-User-* headers of the signed-in Home Assistant user.
// Package app mounts the UI a second time on its own listener (INGRESS_LISTEN) behind Ingress; the
// direct listener never runs this code and never reads these headers.

// ModeIngress is the sign-in method (model.Principal.Method) of a Home Assistant user who came in through
// ingress. It is not an AUTH_MODE: the ingress listener runs next to whatever the direct listener uses.
const ModeIngress = "ingress"

// MethodIngress is the principals kind (UserRow.Method) of a Home Assistant user.
const MethodIngress = "ingress"

// The headers the Supervisor sets on every ingress request (Supervisor 2026.10.4 or later).
const (
	haUserIDHeader      = "X-Remote-User-Id"
	haUserNameHeader    = "X-Remote-User-Name"
	haDisplayNameHeader = "X-Remote-User-Display-Name"
	haGroupsHeader      = "X-Remote-User-Groups" // comma separated
)

// haAdminGroup is the group of Home Assistant administrators. Only they may use TasmoFleet through ingress
// (product decision on #209: no operator role for other Home Assistant users).
const haAdminGroup = "system-admin"

// haSubjectPrefix starts the subject of every Home Assistant user: "ha:<user id>". Like "local:" it is
// reserved, so an identity provider or proxy cannot present one (reservedSubject).
const haSubjectPrefix = "ha:"

// The two refusals of the ingress listener. Neither leads to a sign-in page: there is none on ingress.
const (
	ingressNoIdentityTitle = "Open TasmoFleet from Home Assistant"
	ingressNoIdentityText  = "Open TasmoFleet from the Home Assistant sidebar. If you did, update the Home Assistant Supervisor to 2026.10.4 or later."
	ingressNotAdminTitle   = "Home Assistant administrators only"
	ingressNotAdminText    = "Only Home Assistant administrators can open TasmoFleet."
)

// KindOf is the principals kind of a sign-in method: what the Users page, the audit names and the jobs'
// creator check store and compare. It is the one mapping; every other place calls it.
func KindOf(method string) string {
	switch method {
	case ModeLocal:
		return MethodLocal
	case ModeOIDC:
		return MethodSSO
	case ModeIngress:
		return MethodIngress
	}
	return MethodHeader
}

// NoStepUp reports whether p signs in through a proxy that is the only authority: a header principal or a
// Home Assistant user. They hold no session and TasmoFleet has nothing to re-check, so they never get a
// step-up prompt; pages that need one ask for an explicit acknowledgement or are view only instead.
func NoStepUp(p model.Principal) bool { return p.Method == ModeHeader || p.Method == ModeIngress }

// IngressMountPaths are the routes of Routes that exist on the ingress listener: the own account page and
// the Users pages. Sign-in, single sign-on, sign-out and the setup link do not: the Supervisor signs every
// request in, and there is no session to start or end.
func (s *Service) IngressMountPaths() []string {
	return []string{"/account", "/account/password", "/account/profile", "/account/name", "/users", "/users/"}
}

// Ingress is the authentication of the ingress listener. It replaces Middleware there:
//   - a peer other than peer gets 403, whatever it asks for;
//   - the paths in anonymous pass without identity: an exact path, or with a trailing "/" every clean path
//     under it (the health checks, the static files the 403 page itself needs, as on the direct listener);
//   - every other request needs the Supervisor's user id and groups; without them it gets 403 (the app was
//     not opened from the sidebar, or the Supervisor is too old to send them);
//   - a user whose groups do not hold system-admin gets 403 (audited once per window), and the principals
//     row is rewritten without a role. With panel_admin the Supervisor refuses such a user itself, so this
//     runs only when a refused request does reach TasmoFleet; until one does, which panel_admin normally
//     prevents, the row keeps the admin role (in practice indefinitely), as for single sign-on and header
//     users whose proxy refuses them;
//   - a Supervisor older than 2026.10.2 forwards an X-Remote-User-Groups that the client sent and has no
//     panel_admin check, so a non-admin can claim system-admin; 2026.10.4 strips and sets the header.
//     Options.IngressGate refuses every user with 503 until the Supervisor said it is new enough;
//   - an administrator is a TasmoFleet admin with subject "ha:<id>"; the CSRF token is derived from it.
//
// Session cookies, the pre-session login cookie and header-mode identity headers are never read, not even
// on the anonymous paths: every request carries a context marked as ingress (ctxInfo.ingress), so resolve,
// Require, CSRFToken and Recheck see only the Supervisor's user or nobody.
func (s *Service) Ingress(peer netip.Addr, anonymous ...string) func(http.Handler) http.Handler {
	pin := httpx.Proxy{TrustedProxies: []netip.Prefix{netip.PrefixFrom(peer.Unmap(), peer.Unmap().BitLen())}}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			base := httpx.BasePath(r.Context())
			if !peer.IsValid() || !pin.Trusted(r) {
				s.o.Pages.Message(w, r, http.StatusForbidden, MessageData{BasePath: base, Title: ingressNoIdentityTitle, Text: ingressNoIdentityText})
				return
			}
			if anonymousPath(anonymous, r.URL.Path) {
				ctx := context.WithValue(r.Context(), infoKey{}, ctxInfo{err: ErrUnauthenticated, ingress: true})
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if s.o.IngressGate != nil {
				if title, text := s.o.IngressGate(r.Context()); title != "" {
					s.o.Pages.Message(w, r, http.StatusServiceUnavailable, MessageData{BasePath: base, Title: title, Text: text})
					return
				}
			}
			p, ok := s.ingressPrincipal(r)
			if !ok {
				s.o.Pages.Message(w, r, http.StatusForbidden, MessageData{BasePath: base, Title: ingressNoIdentityTitle, Text: ingressNoIdentityText})
				return
			}
			if p.Role != model.RoleAdmin {
				s.ingressRefused(r, p)
				s.o.Pages.Message(w, r, http.StatusForbidden, MessageData{BasePath: base, Title: ingressNotAdminTitle, Text: ingressNotAdminText})
				return
			}
			ctx := context.WithValue(r.Context(), infoKey{}, ctxInfo{p: p, csrf: s.headerToken(p.Subject), ingress: true})
			ctx = WithPrincipal(ctx, p)
			s.ingressAdmitted(r.Context(), p)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// anonymousPath reports whether p is one of the paths in list: equal to an entry, or, for an entry that ends
// in "/", a clean path below it ("/static/../users" is not below "/static/").
func anonymousPath(list []string, p string) bool {
	for _, a := range list {
		if p == a || strings.HasSuffix(a, "/") && strings.HasPrefix(p, a) && path.Clean(p) == p {
			return true
		}
	}
	return false
}

// ingressPrincipal reads the Home Assistant user from the Supervisor's headers. ok is false without a
// user id or without any group: then the request did not come from the sidebar of a Supervisor that
// sends them. The role is admin exactly when one comma-separated group is system-admin, else none.
func (s *Service) ingressPrincipal(r *http.Request) (model.Principal, bool) {
	id := strings.TrimSpace(r.Header.Get(haUserIDHeader))
	groups := splitGroups(r.Header.Get(haGroupsHeader), ",")
	if id == "" || len(groups) == 0 {
		return model.Principal{}, false
	}
	p := model.Principal{Subject: haSubjectPrefix + id, Groups: groups, Method: ModeIngress, Role: model.RoleNone}
	if p.Name = s.cleanIdPName(r.Header.Get(haDisplayNameHeader), "ingress display name"); p.Name == "" {
		if p.Name = s.cleanIdPName(r.Header.Get(haUserNameHeader), "ingress user name"); p.Name == "" {
			p.Name = id
		}
	}
	if slices.Contains(groups, haAdminGroup) {
		p.Role = model.RoleAdmin
	}
	return p, true
}

// ingressAdmitted records an administrator for the Users page and the jobs' creator check, at most once per
// headerSeenEvery (noteHeaderSeen). It also ends a refusal window, so a demotion after this request is
// written at once again (ingressRefused).
func (s *Service) ingressAdmitted(ctx context.Context, p model.Principal) {
	s.seenMu.Lock()
	delete(s.refused, refusal{refusalIngress, p.Subject})
	s.seenMu.Unlock()
	s.noteHeaderSeen(ctx, p)
}

// ingressRefused records a Home Assistant user who is not an administrator: once per headerSeenEvery an
// audit row and the principals row without a role (a demoted admin's queued jobs then fail closed). It
// also drops the debounce of the admitted user, so a promotion back is written on the next request.
func (s *Service) ingressRefused(r *http.Request, p model.Principal) {
	if !s.firstRefusal(refusal{refusalIngress, p.Subject}) {
		return
	}
	s.seenMu.Lock()
	delete(s.seen, p.Subject)
	s.seenMu.Unlock()
	s.record(r, p.Subject, "auth.login.ingress", "denied: not a Home Assistant administrator", nil)
	s.noteLogin(r.Context(), p)
}
