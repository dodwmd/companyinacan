package board

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/obs"
	obslog "github.com/dodwmd/companyinacan/core/obs/log"
)

// Version is set at build time with -ldflags "-X .../core/board.Version=...".
var Version = "dev"

const defaultConfigPath = "/etc/can-board/board.yaml"

// Main is the can-board entry point. Exit codes: 0 ok, 1 runtime failure, 2 usage/config/secret problems.
func Main(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("can-board "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", firstNonEmpty(getenv("CAN_BOARD_CONFIG"), defaultConfigPath), "path to the board config file")
	addr := fs.String("addr", "127.0.0.1:8082", "healthcheck: address of the API listener")
	subject := fs.String("subject", "", "purge: opaque subject id (a stakeholder id)")
	class := fs.String("class", "", "purge: data class")

	switch cmd {
	case "version":
		fmt.Fprintf(stdout, "can-board %s\n", Version)
		return 0
	case "serve", "check-config", "healthcheck", "rotate-keys", "purge", "retention", "verify-audit":
	default:
		fmt.Fprintf(stderr, "unknown command %q (serve, check-config, healthcheck, rotate-keys, purge, retention, verify-audit, version)\n", cmd)
		return 2
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if cmd == "healthcheck" {
		return healthcheck(*addr, stderr)
	}
	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 2
	}
	if cmd == "check-config" {
		fmt.Fprintln(stdout, "config ok")
		return 0
	}
	rules, err := cfg.RetentionRules()
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 2
	}
	kr, err := LoadKeyring(firstNonEmpty(getenv("CAN_BOARD_KEY_FILE"), cfg.KeyringFile))
	if err != nil {
		fmt.Fprintf(stderr, "keys: %v\n", err)
		return 2
	}
	log := obslog.New(stderr, obslog.Options{Service: "can-board", Version: Version, Level: getenv("CAN_LOG_LEVEL"), Format: getenv("CAN_LOG_FORMAT")})

	if cmd != "serve" {
		return maintenance(cmd, cfg, kr, rules, *subject, *class, stdout, stderr)
	}

	sec, err := SecretsFromEnv(getenv, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "secrets: %v\n", err)
		return 2
	}
	opt := Options{Keyring: kr, Retention: rules}
	if cfg.Directory.URL != "" {
		opt.Directory = &HTTPDirectory{BaseURL: cfg.Directory.URL, Token: sec.DirectoryToken}
	}
	svc, err := Open(cfg.DBPath, opt)
	if err != nil {
		fmt.Fprintf(stderr, "start: %v\n", err)
		return 2
	}
	defer func() { _ = svc.Close() }()
	if cfg.Directory.URL == "" {
		log.Warn("no people directory: a can-core sign-in names no person, so nobody can vote, approve minutes or attest with one; see modules.<module>.settings.identity: directory in company.yaml (docs/board.md)")
	}

	st := &StaticTokens{}
	st.Add(sec.APIToken, Principal{Subject: "svc-can-core", Roles: []string{RoleIntegration}, Service: true})
	st.Add(sec.AdminToken, Principal{Subject: "svc-can-core-admin", Roles: []string{RoleAdmin}, Service: true})
	auth := authChain(st, cfg.Introspect.URL, sec.IntrospectToken)
	var disp *Dispatcher
	if cfg.Webhook.URL != "" {
		disp = NewDispatcher(cfg.Webhook.URL, []byte(sec.WebhookSecret), log)
	}
	ln, err := listen(cfg.Listen)
	if err != nil {
		fmt.Fprintf(stderr, "listen: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := obs.Setup(ctx, getenv, obs.BuildInfo{Version: Version}, log); err != nil {
		fmt.Fprintf(stderr, "metrics: %v\n", err)
		return 2
	}
	api := &API{Svc: svc, Auth: auth, Log: log}
	handler := api.Handler()
	// Installed under can-core, the business overview asks for the filing counts (specs/053-business-overview).
	can, err := modclient.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "can-core: %v\n", err)
		return 2
	}
	if can != nil {
		handler = withSummary(handler, can, svc, log, api.summaryLimit())
		disp = NewDispatcher("", nil, log) // events go through can-core only
		disp.Can = can
	}
	if cfg.UI.Enabled {
		handler = withUI(handler, newWebUI(cfg, svc, auth, can, getenv("CAN_MODULE_ID"), log).Handler())
	}
	srv := &http.Server{Handler: obs.Instrument(handler), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 16 << 10}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); background(ctx, svc, disp, log) }()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("can-board listening", "addr", ln.Addr().String(), "key_id", kr.ActiveID())
	var runErr error
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runErr = errors.Join(runErr, srv.Shutdown(shut))
	stop()
	wg.Wait()
	if runErr != nil {
		log.Error("exit", "error", runErr)
		return 1
	}
	return 0
}

// newWebUI builds the web UI from the configuration. Its sign-in accepts what the API accepts from
// people and, installed under can-core, can-core's personal access tokens and launch tickets. The
// JSON API does not accept those.
func newWebUI(cfg *Config, svc *Service, auth MultiAuth, can *modclient.Client, moduleID string, log *slog.Logger) *UI {
	section := cfg.UI.Module
	if moduleID == ModuleBoard || moduleID == ModuleEntity {
		section = moduleID // can-core installs the two modules as two instances
	}
	ui := &UI{Svc: svc, Section: section, Log: log, Secure: !cfg.UI.InsecureCookies, TrustProxy: cfg.UI.TrustProxy,
		IdleTimeout: time.Duration(cfg.UI.IdleMinutes) * time.Minute, AbsoluteTimeout: time.Duration(cfg.UI.AbsoluteHours) * time.Hour,
		NoTokenLogin: !cfg.UI.tokenLogin()}
	chain := append(MultiAuth{}, auth...)
	if can != nil {
		if section != "" {
			chain = append(chain, &CanAuth{In: &modclient.Introspector{API: can}, Module: section})
		}
		ui.Sessions = can // single sign-on: launch tickets from the admin UI's Apps page
	}
	ui.Auth = chain
	return ui
}

// authChain is the static tokens and, when a URL is configured, the external introspection endpoint.
// can-core's authentication is appended by the caller.
func authChain(st *StaticTokens, url, token string) MultiAuth {
	auth := MultiAuth{st}
	if url != "" {
		auth = append(auth, withoutCanTokens{&IntrospectAuthenticator{URL: url, Token: token}})
	}
	return auth
}

// withoutCanTokens keeps can-core's personal access tokens from an external introspection endpoint.
// It goes by the prefix alone: a mistyped or cut token is still can-core's.
type withoutCanTokens struct{ in *IntrospectAuthenticator }

// Authenticate implements Authenticator.
func (a withoutCanTokens) Authenticate(r *http.Request) (*Principal, error) {
	if isCanToken(r) {
		return nil, ErrUnauthenticated
	}
	return a.in.Authenticate(r)
}

// AuthenticateFresh implements freshAuthenticator.
func (a withoutCanTokens) AuthenticateFresh(r *http.Request) (*Principal, error) {
	if isCanToken(r) {
		return nil, ErrUnauthenticated
	}
	return a.in.AuthenticateFresh(r)
}

func isCanToken(r *http.Request) bool {
	tok, ok := bearer(r)
	return ok && strings.HasPrefix(tok, modclient.TokenPrefix)
}

// withUI serves the web UI beside the API: /v1 and the health check stay the API's.
func withUI(api, ui http.Handler) http.Handler {
	top := http.NewServeMux()
	top.Handle("/v1/", api)
	top.Handle("GET /healthz", api)
	top.Handle("/", ui)
	return top
}

// background closes lapsed consents, announces filings coming due and runs the retention sweep, and delivers events.
func background(ctx context.Context, svc *Service, d *Dispatcher, log *slog.Logger) {
	due := func() {
		if n, err := svc.ApplyDue(ctx); err != nil && ctx.Err() == nil {
			log.Error("apply due consents and filings", "error", err)
		} else if n > 0 {
			log.Info("applied due consents and filings", "count", n)
		}
	}
	maint := func() {
		due()
		if rep, err := svc.RunRetention(ctx); err != nil && ctx.Err() == nil {
			log.Error("retention sweep", "error", err)
		} else if rep != nil && len(rep.Purged) > 0 {
			log.Info("retention sweep", "purged", rep.Purged)
		}
	}
	maint()
	hour := time.NewTicker(time.Hour)
	defer hour.Stop()
	sweep := time.NewTicker(time.Hour) // consent deadlines and filing dates are in days: an hourly sweep is plenty
	defer sweep.Stop()
	var tick <-chan time.Time
	if d != nil {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			due()
		case <-hour.C:
			maint()
		case <-tick:
			if _, err := svc.DeliverPending(ctx, d); err != nil && ctx.Err() == nil {
				log.Error("deliver events", "error", err)
			}
		}
	}
}

func maintenance(cmd string, cfg *Config, kr *Keyring, rules map[string]RetentionRule, subject, class string, stdout, stderr io.Writer) int {
	svc, err := Open(cfg.DBPath, Options{Keyring: kr, Retention: rules})
	if err != nil {
		fmt.Fprintf(stderr, "start: %v\n", err)
		return 2
	}
	defer func() { _ = svc.Close() }()
	ctx := context.Background()
	switch cmd {
	case "rotate-keys":
		n, err := svc.RotateKeys(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "rotate-keys: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "re-sealed %d value(s) under key %q\n", n, kr.ActiveID())
	case "purge": // the module's purge(subject, class) hook, also replayed from the erasure ledger on restore
		if subject == "" || class == "" {
			fmt.Fprintln(stderr, "purge needs -subject and -class")
			return 2
		}
		classes := []string{class}
		if class == "all" {
			classes = PurgeClasses
		}
		for _, c := range classes {
			if err := svc.PurgeSubject(ctx, subject, c); err != nil {
				fmt.Fprintf(stderr, "purge: %v\n", err)
				return 1
			}
		}
		fmt.Fprintf(stdout, "purged %s for %s\n", strings.Join(classes, ","), subject)
	case "retention":
		rep, err := svc.RunRetention(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "retention: %v\n", err)
			return 1
		}
		_ = json.NewEncoder(stdout).Encode(rep)
	case "verify-audit":
		if err := svc.VerifyAudit(ctx); err != nil {
			fmt.Fprintf(stderr, "audit: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "audit chain ok")
	}
	return 0
}

// healthcheck exists because the distroless image has no curl or shell.
func healthcheck(addr string, stderr io.Writer) int {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		fmt.Fprintf(stderr, "unhealthy: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "unhealthy: status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

func listen(addr string) (net.Listener, error) {
	if strings.HasPrefix(addr, ":") {
		addr = "0.0.0.0" + addr
	}
	return net.Listen("tcp", addr)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
