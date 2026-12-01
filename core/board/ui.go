package board

// The server-rendered web UI of the board and entity modules (specs/075-board-entity-ui).
// html/template, an embedded stylesheet, no JavaScript. It is a client of the Service exactly like
// the JSON API: every page calls Service methods, which ask the policy layer, so there is no second
// authorisation path. These files decide presentation only and hold no authorisation and no SQL.

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dodwmd/companyinacan/core/lazytmpl"
	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/uikit/session"
)

//go:embed ui/templates ui/static
var uiAssets embed.FS

const (
	uiFormLimit = 256 << 10 // minutes are up to 200000 characters; the Service bounds every field
	uiDeadline  = 45 * time.Second
)

// UI serves the web UI.
type UI struct {
	Svc  *Service
	Auth Authenticator // validates the token presented at login
	Log  *slog.Logger
	// Section is ModuleBoard, ModuleEntity or "" for both.
	Section string
	// Secure sets the Secure attribute (and the __Host- cookie prefix). False only for plain-HTTP
	// local development.
	Secure bool
	// TrustProxy takes the client address for throttling failed logins from X-Forwarded-For.
	TrustProxy bool
	Now        func() time.Time

	IdleTimeout     time.Duration
	AbsoluteTimeout time.Duration
	RecheckEvery    time.Duration

	// Sessions is can-core's launch-ticket API (single sign-on from the admin UI's Apps page).
	// Nil: the ticket routes answer 404 and only pasted tokens sign in.
	Sessions modclient.SessionAPI
	// NoTokenLogin switches the "paste a token" sign-in off (ui.token_login: false).
	NoTokenLogin bool

	once     sync.Once
	sessions *session.Manager[Principal]
	tpl      *lazytmpl.Set // pages are parsed on first use
	failIP   *rateLimiter
	perUser  *rateLimiter
}

type uiRoute struct {
	pattern string
	section string // "" for every section
	h       http.HandlerFunc
}

func (u *UI) routes() []uiRoute {
	all := func(p string, h http.HandlerFunc) uiRoute { return uiRoute{p, "", h} }
	ent := func(p string, fn uiHandler) uiRoute { return uiRoute{p, ModuleEntity, u.authed(fn)} }
	brd := func(p string, fn uiHandler) uiRoute { return uiRoute{p, ModuleBoard, u.authed(fn)} }
	return []uiRoute{
		all("GET /login", u.loginPage),
		all("POST /login", u.loginPost),
		all("GET /login/ticket", u.ticketPage),
		all("POST /login/ticket", u.ticketPost),
		all("POST /logout", u.authed(u.logout)),
		all("GET /{$}", u.authed(u.home)),

		ent("GET /entities", u.entities),
		ent("POST /entities", u.entityCreate),
		ent("GET /entities/{id}", u.entityPage),
		ent("GET /entities/{id}/identifiers", u.identifiers),
		ent("POST /entities/{id}/status", u.entityStatus),
		ent("POST /entities/{id}/contacts", u.contactAdd),
		ent("POST /entities/{id}/documents", u.documentAdd),
		ent("POST /entities/{id}/share-classes", u.shareClassAdd),
		ent("GET /entities/{id}/registers/{register}", u.register),
		ent("POST /entities/{id}/registers/{register}", u.registerRecord),
		ent("POST /entities/{id}/registers/{register}/attest", u.registerAttest),
		ent("GET /entities/{id}/filings", u.entityFilings),
		ent("POST /entities/{id}/obligations", u.obligationAdd),
		ent("GET /entities/{id}/filings/{sub}", u.filingPage),
		ent("POST /entities/{id}/filings/{sub}", u.filingMark),
		ent("GET /filings", u.filings),

		brd("GET /bodies", u.bodies),
		brd("POST /bodies", u.bodyCreate),
		brd("GET /bodies/{id}", u.bodyPage),
		brd("POST /bodies/{id}/members", u.memberAdd),
		brd("POST /bodies/{id}/members/end", u.memberEnd),
		brd("POST /bodies/{id}/meetings", u.meetingSchedule),
		brd("POST /bodies/{id}/resolutions", u.resolutionCreate),
		brd("GET /meetings/{id}", u.meetingPage),
		brd("POST /meetings/{id}/status", u.meetingStatus),
		brd("POST /meetings/{id}/agenda", u.agendaAdd),
		brd("POST /meetings/{id}/attendance", u.attendanceRecord),
		brd("POST /meetings/{id}/pack", u.packAdd),
		brd("POST /meetings/{id}/pack/issue", u.packIssue),
		brd("POST /meetings/{id}/minutes", u.minutesDraft),
		brd("POST /meetings/{id}/actions", u.actionAdd),
		brd("GET /minutes/{id}", u.minutesPage),
		brd("POST /minutes/{id}", u.minutesEdit),
		brd("POST /minutes/{id}/approve", u.minutesApprove),
		brd("GET /resolutions/{id}", u.resolutionPage),
		brd("POST /resolutions/{id}/amend", u.resolutionAmend),
		brd("POST /resolutions/{id}/propose", u.resolutionPropose),
		brd("POST /resolutions/{id}/conflicts", u.resolutionConflict),
		brd("POST /resolutions/{id}/open-vote", u.resolutionOpen),
		brd("POST /resolutions/{id}/vote", u.resolutionVote),
		brd("POST /resolutions/{id}/close", u.resolutionClose),
		brd("POST /resolutions/{id}/withdraw", u.resolutionWithdraw),
		brd("GET /actions", u.myActions),
		brd("POST /actions/{id}", u.actionUpdate),

		all("GET /static/{file}", u.static),
		all("GET /manifest.webmanifest", u.manifest),
	}
}

// served are the routes of this instance's section.
func (u *UI) served() []uiRoute {
	var out []uiRoute
	for _, r := range u.routes() {
		if r.section == "" || u.Section == "" || r.section == u.Section {
			out = append(out, r)
		}
	}
	return out
}

// UIRoutes lists the "METHOD /path" patterns the UI of a section ("" for both) serves; tests compare
// them with specs/075-board-entity-ui/contracts/ui-routes.md and the module manifests.
func UIRoutes(section string) []string {
	var out []string
	for _, r := range (&UI{Section: section}).served() {
		out = append(out, r.pattern)
	}
	return out
}

func (u *UI) init() {
	if u.Now == nil {
		u.Now = time.Now
	}
	if u.Log == nil {
		u.Log = slog.Default()
	}
	if u.IdleTimeout <= 0 {
		u.IdleTimeout = session.DefaultIdle
	}
	if u.AbsoluteTimeout <= 0 {
		u.AbsoluteTimeout = session.DefaultAbsolute
	}
	if u.RecheckEvery <= 0 {
		u.RecheckEvery = session.DefaultRecheck
	}
	u.sessions = u.newSessions()
	u.failIP = newRateLimiter(10, 0.2, 10000, nil)
	u.perUser = newRateLimiter(120, 20, 10000, nil)
	funcs := template.FuncMap{
		"t":     u.msg,
		"date":  fmtDate,
		"label": u.label,
		"su":    func(p page, id string) stepUpForm { return stepUpForm{SSO: p.SSO, ID: id} },
		"opts":  func(v ...string) []string { return v },
	}
	u.tpl = &lazytmpl.Set{FS: uiAssets, Dir: "ui/templates", Funcs: funcs}
}

// stepUpForm is what the "stepup" partial needs: whether the session has a token to type again, and a
// prefix that keeps the field ids of two forms on one page apart.
type stepUpForm struct {
	SSO bool
	ID  string
}

// Handler returns the UI handler.
func (u *UI) Handler() http.Handler {
	u.once.Do(u.init)
	mux := http.NewServeMux()
	for _, r := range u.served() {
		mux.HandleFunc(r.pattern, r.h)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		c, _ := u.current(w, r)
		u.renderError(w, r, c, http.StatusNotFound, "err.not_found_title", u.msg("err.not_found"))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), uiDeadline)
		defer cancel()
		r = r.WithContext(ctx)
		session.SetHeaders(w.Header())
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				u.Log.Error("panic in ui handler", "panic", p)
				u.renderError(rec, r, nil, http.StatusInternalServerError, "err.internal_title", u.msg("err.internal"))
			}
			// The path and the query string are left out: they can hold ids.
			u.Log.Info("ui request", "method", r.Method, "route", r.Pattern, "status", rec.status, "ms", time.Since(start).Milliseconds())
		}()
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !session.SameOrigin(r) {
				u.renderError(rec, r, nil, http.StatusForbidden, "err.csrf_title", u.msg("err.csrf"))
				return
			}
			r.Body = http.MaxBytesReader(rec, r.Body, uiFormLimit)
		}
		mux.ServeHTTP(rec, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// uiCtx is what a handler gets: the session, the resolved caller and the request.
type uiCtx struct {
	ss *session.Session[Principal]
	a  Actor
	r  *http.Request
	w  http.ResponseWriter
}

func (c *uiCtx) ctx() context.Context { return c.r.Context() }
func (c *uiCtx) id() string           { return c.r.PathValue("id") }
func (c *uiCtx) sub() string          { return c.r.PathValue("sub") }

// form is a posted field. A browser sends the lines of a textarea as CR LF; the Service takes LF.
func (c *uiCtx) form(n string) string {
	return strings.TrimSpace(strings.ReplaceAll(c.r.PostForm.Get(n), "\r\n", "\n"))
}

// count is a posted small whole number (days, a fraction); an empty field is zero.
func (c *uiCtx) count(n string) (int, error) {
	v := c.form(n)
	if v == "" {
		return 0, nil
	}
	i, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0, invalid("%s must be a whole number", strings.ReplaceAll(n, "_", " "))
	}
	return int(i), nil
}

// number is a posted whole number (shares, bytes); an empty field is zero.
func (c *uiCtx) number(n string) (int64, error) {
	v := c.form(n)
	if v == "" {
		return 0, nil
	}
	i, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, invalid("%s must be a whole number", strings.ReplaceAll(n, "_", " "))
	}
	return i, nil
}

func (c *uiCtx) query(n string) string { return strings.TrimSpace(c.r.URL.Query().Get(n)) }
func (c *uiCtx) redirect(to string)    { http.Redirect(c.w, c.r, to, http.StatusSeeOther) }

// done redirects after a successful post. to is built from fixed paths and ids the Service accepted.
func (c *uiCtx) done(to, flash string) error {
	c.redirect(to + "?ok=" + url.QueryEscape(flash))
	return nil
}

// confirmed refuses a post whose "are you sure" box is not ticked.
func (c *uiCtx) confirmed() error {
	if c.form("confirm") != "yes" {
		return &uiError{http.StatusBadRequest, "stepup.confirm_required"}
	}
	return nil
}

type uiHandler func(c *uiCtx) error

// authed wraps a handler: it needs a live session, the per-subject limit, the CSRF token on unsafe
// methods, and turns Service errors into pages.
func (u *UI) authed(fn uiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := u.current(w, r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if !u.perUser.allow(c.ss.Subject) {
			w.Header().Set("Retry-After", "5")
			u.renderError(w, r, c, http.StatusTooManyRequests, "err.busy_title", u.msg("err.busy"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := r.ParseForm(); err != nil || !session.Equal(r.PostForm.Get("csrf"), c.ss.CSRF) {
				u.renderError(w, r, c, http.StatusForbidden, "err.csrf_title", u.msg("err.csrf"))
				return
			}
		}
		if err := fn(c); err != nil {
			status, title, msg := u.explain(r, err)
			u.renderError(w, r, c, status, title, msg)
		}
	}
}

// uiError is a refusal of the UI itself (an unconfirmed form, a failed step-up).
type uiError struct {
	status int
	key    string
}

func (e *uiError) Error() string { return e.key }

// explain turns an error into the status, heading and message of a page. The messages of the
// Service's refusals are its own words, as the JSON API gives them.
func (u *UI) explain(r *http.Request, err error) (int, string, string) {
	var inv *InvalidError
	var ue *uiError
	switch {
	case errors.As(err, &ue):
		return ue.status, "err.stepup_title", u.msg(ue.key)
	case errors.As(err, &inv):
		return http.StatusBadRequest, "err.invalid_title", inv.Msg
	case errors.Is(err, ErrIdentityUnavailable):
		return http.StatusServiceUnavailable, "err.unavailable_title", u.msg("err.directory")
	case errors.Is(err, ErrIdentityRequired):
		return http.StatusForbidden, "err.forbidden_title", u.msg("err.identity")
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "err.not_found_title", u.msg("err.not_found")
	case errors.Is(err, ErrSeparation):
		return http.StatusForbidden, "err.separation_title", u.msg("err.separation")
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden, "err.forbidden_title", u.msg("err.forbidden")
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, "err.conflict_title", err.Error()
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(err.Error(), "database is locked"):
		return http.StatusServiceUnavailable, "err.unavailable_title", u.msg("err.unavailable")
	}
	u.Log.Error("ui internal error", "route", r.Pattern, "error", err)
	return http.StatusInternalServerError, "err.internal_title", u.msg("err.internal")
}

type navItem struct {
	Href, Label string
	Current     bool
}

// page is the data every template receives.
type page struct {
	Lang   string
	Title  string
	Nav    []navItem
	CSRF   string
	Authed bool
	SSO    bool
	Flash  string
	// Notice says why steps that need a named person are missing, with a directory.
	Notice string
	Data   any
}

func (u *UI) entitySection() bool { return u.Section != ModuleBoard }
func (u *UI) boardSection() bool  { return u.Section != ModuleEntity }

func (u *UI) nav(path string) []navItem {
	items := []struct {
		show      bool
		href, key string
	}{
		{true, "/", "nav.home"},
		{u.entitySection(), "/entities", "nav.entities"},
		{u.entitySection(), "/filings", "nav.filings"},
		{u.boardSection(), "/bodies", "nav.bodies"},
		{u.boardSection(), "/actions", "nav.actions"},
	}
	var out []navItem
	for _, it := range items {
		if it.show {
			out = append(out, navItem{Href: it.href, Label: u.msg(it.key), Current: path == it.href || (it.href != "/" && strings.HasPrefix(path, it.href+"/"))})
		}
	}
	return out
}

// view renders a page for a signed-in caller.
func (u *UI) view(c *uiCtx, name, titleKey string, data any) error {
	u.render(c.w, c.r, c, http.StatusOK, name, titleKey, data)
	return nil
}

func (u *UI) render(w http.ResponseWriter, r *http.Request, c *uiCtx, status int, name, titleKey string, data any) {
	pg := page{Lang: "en", Title: u.msg(titleKey), Data: data}
	if c != nil {
		pg.Authed, pg.CSRF, pg.SSO = true, c.ss.CSRF, c.ss.SSO()
		path := ""
		if status < 400 {
			path = r.URL.Path // an error page must not show which section the path belongs to
		}
		pg.Nav = u.nav(path)
		switch {
		case c.a.DirectoryDown:
			pg.Notice = u.msg("err.directory")
		case c.a.NeedPerson && c.a.PersonID == "":
			pg.Notice = u.msg("limit.unlinked")
		}
		if k := r.URL.Query().Get("ok"); status < 400 && strings.HasPrefix(k, "flash.") {
			pg.Flash = uiMessagesEN[k]
		}
	}
	t, err := u.tpl.Get(name)
	if err != nil {
		panic("board ui: template " + name + ": " + err.Error())
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", pg); err != nil {
		u.Log.Error("ui render", "template", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

type errData struct {
	Heading, Message, RequestID string
	Authed                      bool
}

func newRequestID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (u *UI) renderError(w http.ResponseWriter, r *http.Request, c *uiCtx, status int, titleKey, msg string) {
	u.render(w, r, c, status, "error.html", titleKey, errData{Heading: u.msg(titleKey), Message: msg, RequestID: newRequestID(), Authed: c != nil})
}

// ---- home ----------------------------------------------------------------------------------

type homeData struct {
	Entity, Board, Unlinked bool
}

func (u *UI) home(c *uiCtx) error {
	return u.view(c, "home.html", "home.title", homeData{Entity: u.entitySection(), Board: u.boardSection(),
		Unlinked: u.boardSection() && c.a.PersonID == "" && !c.a.NeedPerson})
}

// ---- login and logout ----------------------------------------------------------------------

func (u *UI) clientHost(r *http.Request) string {
	// Behind a proxy the last entry of the last X-Forwarded-For line is the one the proxy added.
	if vs := r.Header.Values("X-Forwarded-For"); u.TrustProxy && len(vs) > 0 {
		parts := strings.Split(vs[len(vs)-1], ",")
		if ip := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(ip) != nil {
			return ip
		}
	}
	return clientHost(r)
}

type loginData struct {
	CSRF, Error string
	// TokenLogin is whether the paste-a-token form is offered (ui.token_login).
	TokenLogin bool
}

func (u *UI) loginForm(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	tok := u.sessions.LoginCSRF(w, r)
	u.render(w, r, nil, status, "login.html", "login.title", loginData{CSRF: tok, Error: errMsg, TokenLogin: !u.NoTokenLogin})
}

func (u *UI) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.current(w, r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	u.loginForm(w, r, http.StatusOK, "")
}

func (u *UI) loginPost(w http.ResponseWriter, r *http.Request) {
	modclient.LimitPublicForm(w, r) // anyone can post here
	if u.NoTokenLogin {             // pasted-token sign-in is off (ui.token_login: false): launch tickets only
		u.loginForm(w, r, http.StatusForbidden, u.msg("login.token_off"))
		return
	}
	if err := r.ParseForm(); err != nil {
		u.renderError(w, r, nil, http.StatusBadRequest, "err.invalid_title", u.msg("err.bad_form"))
		return
	}
	if !u.sessions.CheckLoginCSRF(r) {
		u.loginForm(w, r, http.StatusForbidden, u.msg("login.csrf"))
		return
	}
	// Valid credentials are never throttled: authenticate first, and only a failure draws on the
	// per-address budget, so a flood of bad tokens cannot lock out someone with a good one.
	token := strings.TrimSpace(r.PostForm.Get("token"))
	r, why := watchRefusal(r)
	p, err := u.authenticateToken(r, token)
	if err != nil {
		if !u.failIP.allow(u.clientHost(r)) {
			w.Header().Set("Retry-After", "10")
			u.loginForm(w, r, http.StatusTooManyRequests, u.msg("login.locked"))
			return
		}
		msg := u.msg("login.invalid")
		if why.noRole {
			msg = u.noRoleMessage()
		}
		u.loginForm(w, r, http.StatusUnauthorized, msg)
		return
	}
	u.sessions.Start(w, r, p, token)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (u *UI) logout(c *uiCtx) error {
	u.sessions.End(c.w, c.r)
	c.redirect("/login")
	return nil
}

// ---- static assets -------------------------------------------------------------------------

func (u *UI) static(w http.ResponseWriter, r *http.Request) {
	types := map[string]string{"board.css": "text/css; charset=utf-8", "icon.svg": "image/svg+xml"}
	name := r.PathValue("file")
	ct, ok := types[name]
	b, err := uiAssets.ReadFile("ui/static/" + name)
	if !ok || err != nil {
		u.renderError(w, r, nil, http.StatusNotFound, "err.not_found_title", u.msg("err.not_found"))
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (u *UI) manifest(w http.ResponseWriter, _ *http.Request) {
	b, _ := uiAssets.ReadFile("ui/static/manifest.webmanifest")
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

// ---- presentation --------------------------------------------------------------------------

func fmtDate(s string) string {
	if t, err := time.Parse(dateLayout, s); err == nil {
		return t.Format("2 Jan 2006")
	}
	return s
}

// label looks up a value of a family in the message catalogue ("status", "draft"); a value the
// catalogue does not know is shown as it is.
func (u *UI) label(family, value string) string {
	if v, ok := uiMessagesEN[family+"."+value]; ok {
		return v
	}
	return value
}

func (u *UI) msg(key string) string {
	if v, ok := uiMessagesEN[key]; ok {
		return v
	}
	return key
}
