package work

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
)

var errEOF = io.EOF

// Secrets are read from the environment, never from the config file.
type Secrets struct {
	AdminToken    string // bootstrap token with every scope (CAN_WORK_ADMIN_TOKEN, >= 32 characters)
	WebhookSecret string // HMAC secret for webhook signatures (CAN_WORK_WEBHOOK_SECRET)
	PeopleToken   string // the people module's credential for 1:1 action items (CAN_WORK_PEOPLE_TOKEN); optional
	CanSecret     string // can-core's signing secret for the events it delivers (CAN_WEBHOOK_SECRET); optional
}

// SecretsFromEnv loads and sanity-checks the secrets.
func SecretsFromEnv(getenv func(string) string) (Secrets, error) {
	s := Secrets{AdminToken: getenv("CAN_WORK_ADMIN_TOKEN"), WebhookSecret: getenv("CAN_WORK_WEBHOOK_SECRET"), PeopleToken: getenv("CAN_WORK_PEOPLE_TOKEN"), CanSecret: getenv("CAN_WEBHOOK_SECRET")}
	var errs []error
	if len(s.AdminToken) < 32 || distinctBytes(s.AdminToken) < 10 {
		errs = append(errs, errors.New("CAN_WORK_ADMIN_TOKEN is required, at least 32 characters with at least 10 different ones (for example `openssl rand -base64 32`)"))
	}
	if s.WebhookSecret != "" && len(s.WebhookSecret) < 16 {
		errs = append(errs, errors.New("CAN_WORK_WEBHOOK_SECRET must be at least 16 characters when set"))
	}
	if s.PeopleToken != "" && (len(s.PeopleToken) < 32 || distinctBytes(s.PeopleToken) < 10 || s.PeopleToken == s.AdminToken) {
		errs = append(errs, errors.New("CAN_WORK_PEOPLE_TOKEN must be at least 32 characters with at least 10 different ones and differ from CAN_WORK_ADMIN_TOKEN"))
	}
	return s, errors.Join(errs...)
}

// Options override collaborators; tests use them to inject fakes.
type Options struct {
	Auth   Authenticator // replaces the built-in token authenticators (introspection seam)
	Logger *slog.Logger
	Now    func() time.Time
	Client *http.Client
	// Can is the can-core client of an installed module (CAN_API_URL): personal access tokens are
	// introspected through it and events are published through it instead of a webhook URL.
	Can *modclient.Client
	// PublicURL is the address people use to reach the tracker (CAN_WORK_PUBLIC_URL); an https URL
	// makes the UI cookies Secure.
	PublicURL string
}

// App wires the store, the webhook dispatcher and the HTTP API.
type App struct {
	cfg        *Config
	store      *Store
	dispatcher *Dispatcher
	handler    http.Handler
	srv        *api // the handler's state
	log        *slog.Logger
	now        func() time.Time
	closeOnce  sync.Once
	closeErr   error
}

// authPenalty is the production delay on a failed authentication from an address over the limit.
const authPenalty = 300 * time.Millisecond

// NewApp builds the application. It opens (and migrates) the database.
func NewApp(cfg *Config, sec Secrets, opt Options) (*App, error) {
	log := opt.Logger
	if log == nil {
		log = slog.Default()
	}
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	if cfg.Webhook.URL != "" && sec.WebhookSecret == "" {
		return nil, errors.New("webhook.url is set but CAN_WORK_WEBHOOK_SECRET is empty")
	}
	store, err := OpenStore(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	store.now = now
	store.events = cfg.Webhook.URL != "" || opt.Can != nil

	auth := opt.Auth
	if auth == nil {
		st := &StaticTokens{}
		st.Add(sec.AdminToken, Principal{Subject: bootstrapSubject, Kind: "static", Permissions: []string{PermAdmin}})
		auth = Chain{st, TokenAuth{Store: store}}
		if opt.Can != nil {
			auth = append(auth.(Chain), &CanAuth{In: &modclient.Introspector{API: opt.Can}})
		}
	}
	app := &App{cfg: cfg, store: store, log: log, now: now}
	if store.events {
		app.dispatcher = &Dispatcher{store: store, URL: cfg.Webhook.URL, Secret: []byte(sec.WebhookSecret), Client: opt.Client, Log: log, Now: now, Can: opt.Can}
	}
	a := &api{
		store: store, auth: auth, log: log, maxBody: cfg.MaxBodyBytes, trustProxy: cfg.TrustProxy,
		limiter:  newRateLimiter(cfg.RateLimit.PerMinute, time.Minute, cfg.RateLimit.MaxTracked, now),
		penalty:  authPenalty,
		failures: newRateLimiter(cfg.RateLimit.AuthFailuresPerMin, time.Minute, cfg.RateLimit.MaxTracked, now),
	}
	if cfg.authPenalty > 0 {
		a.penalty = cfg.authPenalty
	}
	if sec.PeopleToken != "" {
		h := sha256.Sum256([]byte(sec.PeopleToken))
		a.linkHash = &h
	}
	a.actionProject = cfg.ActionItems.Project
	a.forceSecure = cfg.forceSecure(opt.PublicURL)
	a.tokenLogin = cfg.tokenLogin()
	if opt.Can != nil {
		a.sso = opt.Can
		// Events from the people module (specs/079-hire-leave). Without the secret they could not
		// be verified, so the report of leavers' open work is then not offered.
		if len(sec.CanSecret) >= 16 {
			a.canEvents = &modclient.Receiver{Secret: sec.CanSecret, Handle: store.CanEventHandler(), Now: now}
		} else {
			log.Warn("CAN_WEBHOOK_SECRET is missing or short: events about people who left cannot be received")
		}
	}
	if a.ui, err = newWebUI(a, now); err != nil {
		_ = store.Close()
		return nil, err
	}
	app.srv = a
	h := a.handler()
	if opt.Can != nil {
		h = withSummary(h, opt.Can, store, log, a.summaryLimit()) // the business overview (specs/053-business-overview)
	}
	app.handler = withMiddleware(log, h)
	return app, nil
}

// Handler serves the API.
func (a *App) Handler() http.Handler { return a.handler }

// Store exposes the store (tests and tooling).
func (a *App) Store() *Store { return a.store }

// Purge applies retention and returns how many issues were deleted.
func (a *App) Purge(ctx context.Context) (int64, error) {
	return a.store.Purge(ctx, a.cfg.RetentionDays, a.cfg.AuditRetentionDays)
}

// Close closes the database. It is safe to call repeatedly.
func (a *App) Close() error {
	a.closeOnce.Do(func() { a.closeErr = a.store.Close() })
	return a.closeErr
}

func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// Serve runs the API until ctx is cancelled or the server fails, then shuts down
// gracefully: stop accepting, let in-flight requests finish, close the database.
func (a *App) Serve(ctx context.Context, ln net.Listener) error {
	srv := newServer(a.handler)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	bg, stopBg := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); a.purgeLoop(bg) }()
	if a.dispatcher != nil {
		wg.Add(1)
		go func() { defer wg.Done(); a.dispatcher.Run(bg) }()
	}
	a.log.Info("can-work listening", "addr", ln.Addr().String(), "webhook", a.dispatcher != nil)

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a.log.Info("shutting down")
	err := errors.Join(runErr, srv.Shutdown(shutCtx))
	stopBg()
	wg.Wait()
	if err = errors.Join(err, a.Close()); err != nil {
		return err
	}
	a.log.Info("shutdown complete")
	return nil
}

func (a *App) purgeLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := a.Purge(ctx); err != nil && ctx.Err() == nil {
			a.log.Error("retention purge", "error", err)
		} else if n > 0 {
			a.log.Info("retention purge", "deleted", n)
		}
		if err := a.store.ResumeScrub(ctx); err != nil && ctx.Err() == nil {
			a.log.Error("scrubbing after an erasure", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// listen opens a TCP listener for an address like ":8080".
func listen(addr string) (net.Listener, error) {
	if strings.HasPrefix(addr, ":") {
		addr = "0.0.0.0" + addr
	}
	return net.Listen("tcp", addr)
}

func distinctBytes(s string) int {
	var seen [256]bool
	n := 0
	for i := 0; i < len(s); i++ {
		if !seen[s[i]] {
			seen[s[i]] = true
			n++
		}
	}
	return n
}
