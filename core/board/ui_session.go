package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/uikit/session"
)

// Sessions of the web UI are those of core/uikit/session (specs/058). A session begins with a
// launch ticket from the admin UI, or with a token pasted at /login. This file says who may sign
// in, how often that is asked again, and how an irreversible action is confirmed. A service account
// is no person and never signs in.

const (
	uiMaxSessions     = 2000
	uiMaxPerSubject   = 5
	uiLoginCSRFMaxAge = 15 * 60
)

var errNotAccepted = errors.New("token not accepted")

// module is the module id can-core launches: it names the launch cookie.
func (u *UI) module() string {
	if u.Section == ModuleEntity {
		return ModuleEntity
	}
	return ModuleBoard
}

func (u *UI) newSessions() *session.Manager[Principal] {
	m := u.module()
	return session.New(session.Config[Principal]{
		Module: m, SessionCookie: "can_" + m + "_session", CSRFCookie: "can_" + m + "_login_csrf",
		Secure:   func(*http.Request) bool { return u.Secure },
		Now:      func() time.Time { return u.Now() },
		Timeouts: func() (time.Duration, time.Duration) { return u.IdleTimeout, u.AbsoluteTimeout },
		Max:      uiMaxSessions, PerSubject: uiMaxPerSubject, CSRFMaxAge: uiLoginCSRFMaxAge,
		Recheck: func(p Principal, _ bool) time.Duration { return u.recheckFor(p) },
		Subject: func(p Principal) string { return p.Subject },
		Reauth:  u.authenticateToken,
		Fresh:   u.authenticateNow,
		SSO: func() modclient.SessionAPI {
			if u.Sessions == nil {
				return nil
			}
			return noteSessions{u.Sessions, m}
		},
		Grant: func(subject string, perms []string) (Principal, bool) {
			p, ok := personalPrincipal(m, subject, perms)
			if !ok {
				return Principal{}, false
			}
			return *p, true
		},
		ValidSubject: canSubjectRe.MatchString,
	})
}

// noteSessions notes a redeemed ticket of somebody whose permissions give no role here.
type noteSessions struct {
	modclient.SessionAPI
	module string
}

func (n noteSessions) RedeemTicket(ctx context.Context, ticket, binding string) (modclient.LaunchSession, error) {
	ls, err := n.SessionAPI.RedeemTicket(ctx, ticket, binding)
	if err == nil && ls.Active && len(rolesFromPermissions(n.module, ls.Permissions)) == 0 {
		noteNoRole(ctx)
	}
	return ls, err
}

// watchRefusal lets the sign-in code of one request say why it refused.
func watchRefusal(r *http.Request) (*http.Request, *refusal) {
	why := &refusal{}
	return r.WithContext(context.WithValue(r.Context(), refusalKey{}, why)), why
}

// noRoleMessage says who can sign in with a can-core credential.
func (u *UI) noRoleMessage() string {
	if u.module() == ModuleEntity {
		return u.msg("login.no_role_entity")
	}
	return u.msg("login.no_role_board")
}

// authenticateToken runs the Authenticator over a pasted token.
func (u *UI) authenticateToken(r *http.Request, token string) (Principal, error) {
	return u.checkToken(r, token, u.Auth.Authenticate)
}

// authenticateNow is authenticateToken without any cached answer, for a step-up.
func (u *UI) authenticateNow(r *http.Request, token string) (Principal, error) {
	if f, ok := u.Auth.(freshAuthenticator); ok {
		return u.checkToken(r, token, f.AuthenticateFresh)
	}
	return u.authenticateToken(r, token)
}

func (u *UI) checkToken(r *http.Request, token string, check func(*http.Request) (*Principal, error)) (Principal, error) {
	if token == "" || len(token) > session.MaxTokenLen || strings.ContainsAny(token, " \r\n\t") {
		return Principal{}, errNotAccepted
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(r.Context())
	req.RemoteAddr = r.RemoteAddr
	req.Header.Set("Authorization", "Bearer "+token)
	p, err := check(req)
	if err != nil || p == nil || len(p.Roles) == 0 || slices.Contains(p.Roles, RoleIntegration) || slices.Contains(p.Roles, RoleAdmin) {
		return Principal{}, errNotAccepted
	}
	return *p, nil
}

// recheckFor is how often a session re-authenticates: every minute for one that can read or change
// board and company records, RecheckEvery for one that sees only its own.
func (u *UI) recheckFor(p Principal) time.Duration {
	return session.Interval(u.RecheckEvery, slices.ContainsFunc(p.Roles, func(r string) bool { return r != RoleEmployee && r != RoleObserver }))
}

// current returns the live session of the request and the caller.
func (u *UI) current(w http.ResponseWriter, r *http.Request) (*uiCtx, bool) {
	ss, p, ok := u.sessions.Current(w, r)
	if !ok {
		return nil, false
	}
	a, err := u.Svc.ResolveActor(r.Context(), &p)
	if err != nil {
		u.sessions.End(w, r)
		return nil, false
	}
	return &uiCtx{ss: ss, a: a, r: r, w: w}, true
}

// stepUp confirms who is at the keyboard before something that cannot be undone, and returns the
// caller as they are now, not as a cache remembers them: the Service call that follows is made as
// that caller. A token session types its token again; a launch-ticket session needs an admin
// sign-in of the last few minutes, confirmed by can-core. The form must also be ticked.
func (u *UI) stepUp(c *uiCtx) (Actor, error) {
	if c.form("confirm") != "yes" {
		return Actor{}, &uiError{http.StatusBadRequest, "stepup.confirm_required"}
	}
	typed := ""
	if !c.ss.SSO() {
		typed = c.form("token")
	}
	p, err := u.sessions.StepUp(c.r, c.ss, typed, nil)
	switch {
	case errors.Is(err, session.ErrStepUpReenter):
		return Actor{}, &uiError{http.StatusBadRequest, "stepup.reenter"}
	case errors.Is(err, session.ErrStepUpStale):
		return Actor{}, &uiError{http.StatusForbidden, "stepup.stale"}
	case err != nil:
		return Actor{}, &uiError{http.StatusForbidden, "stepup.unconfirmed"}
	}
	return u.Svc.ResolveActorFresh(c.ctx(), &p) // who the caller is now, not 15 seconds ago
}

// ---- single sign-on from the admin UI (specs/036-module-ui-sso) ------------------------------

func (u *UI) launchPages(w http.ResponseWriter, r *http.Request, why *refusal) session.LaunchPages {
	return session.LaunchPages{
		SignIn: func(status int, key string) {
			msg := u.msg(key)
			if key == "login.ticket_invalid" && why.noRole {
				msg = u.noRoleMessage()
			}
			u.loginForm(w, r, status, msg)
		},
		Confirm: func(status int, v session.TicketView) {
			u.render(w, r, nil, status, "ticket.html", "ticket.title", v)
		},
		Failed: func() (string, bool) { return "10", !u.failIP.allow(u.clientHost(r)) },
	}
}

// ticketPage is where the admin UI sends the browser. It never consumes the ticket.
func (u *UI) ticketPage(w http.ResponseWriter, r *http.Request) {
	if u.Sessions == nil {
		u.renderError(w, r, nil, http.StatusNotFound, "err.not_found_title", u.msg("err.not_found"))
		return
	}
	u.sessions.TicketPage(w, r, u.launchPages(w, r, &refusal{}))
}

// ticketPost redeems the ticket.
func (u *UI) ticketPost(w http.ResponseWriter, r *http.Request) {
	modclient.LimitPublicForm(w, r) // anyone can post here
	if u.Sessions == nil {
		u.renderError(w, r, nil, http.StatusNotFound, "err.not_found_title", u.msg("err.not_found"))
		return
	}
	if err := r.ParseForm(); err != nil {
		u.renderError(w, r, nil, http.StatusBadRequest, "err.invalid_title", u.msg("err.bad_form"))
		return
	}
	r, why := watchRefusal(r)
	u.sessions.TicketPost(w, r, u.launchPages(w, r, why), nil, ssoLanding)
}

// returnRe is the allowlist for the landing place can-core passes on: a slash, then letters,
// digits, slashes, underscores and hyphens. No dots, query, fragment, scheme or host.
var returnRe = regexp.MustCompile(`^/[A-Za-z0-9/_-]{0,100}$`)

func ssoLanding(ret string) string {
	if !returnRe.MatchString(ret) || strings.Contains(ret, "//") {
		return "/"
	}
	return ret
}
