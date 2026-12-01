package board

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is the service configuration. Secrets never live in it: tokens come from the
// environment, and the encryption keyring from a mounted file.
type Config struct {
	Listen      string            `yaml:"listen"`
	DBPath      string            `yaml:"db_path"`
	KeyringFile string            `yaml:"keyring_file"`
	Webhook     WebhookConfig     `yaml:"webhook"`
	Introspect  IntrospectConfig  `yaml:"introspect"`
	Retention   map[string]string `yaml:"retention"`
	Directory   DirectoryConfig   `yaml:"directory"`
	UI          UIConfig          `yaml:"ui"`
}

// UIConfig turns on the server-rendered web UI (specs/075-board-entity-ui). It is off by default: the
// service then serves the JSON API only.
type UIConfig struct {
	Enabled bool `yaml:"enabled"`
	// Module picks the pages: "board", "entity" or "" for both (one standalone process holding both
	// records). Under can-core the module id (CAN_MODULE_ID) decides and wins over this.
	Module string `yaml:"module"`
	// InsecureCookies drops the Secure attribute (and the __Host- cookie prefix) for plain-HTTP
	// local development. Leave it false behind TLS.
	InsecureCookies bool `yaml:"insecure_cookies"`
	// TrustProxy reads the client address for failed-login throttling from X-Forwarded-For (the
	// last entry, as appended by the ingress). Set it only behind a proxy you control.
	TrustProxy bool `yaml:"trust_proxy"`
	// IdleMinutes and AbsoluteHours bound a session (defaults 30 minutes and 8 hours).
	IdleMinutes   int `yaml:"idle_minutes"`
	AbsoluteHours int `yaml:"absolute_hours"`
	// TokenLogin keeps the "paste a token" sign-in (default true). With it off the only way into the
	// UI is a launch ticket (specs/036-module-ui-sso).
	TokenLogin *bool `yaml:"token_login"`
}

// tokenLogin reports whether the pasted-token sign-in is offered (default true).
func (c UIConfig) tokenLogin() bool { return c.TokenLogin == nil || *c.TokenLogin }

// DirectoryConfig points at the people module's directory API (specs/077-board-directory-link).
// Without a url a caller has only the person id the credential carries.
type DirectoryConfig struct {
	URL string `yaml:"url"`
	// AllowInsecureHTTP permits a plain-http, non-loopback URL, as an in-cluster Service is.
	AllowInsecureHTTP bool `yaml:"allow_insecure_http"`
}

// WebhookConfig is where outbox events are delivered (can-core's event endpoint).
type WebhookConfig struct {
	URL string `yaml:"url"`
}

// IntrospectConfig points at the token-introspection endpoint that turns user tokens into
// {subject, roles}. Without it only the service-account token authenticates.
type IntrospectConfig struct {
	URL string `yaml:"url"`
	// AllowInsecureHTTP permits a plain-http, non-loopback URL (for example an in-cluster
	// Service protected by NetworkPolicy). The default refuses it: the endpoint receives
	// every user's bearer token.
	AllowInsecureHTTP bool `yaml:"allow_insecure_http"`
}

// Secrets are read from the environment.
type Secrets struct {
	APIToken        string // service-account bearer with the integration role only, used by can-core (CAN_BOARD_API_TOKEN)
	WebhookSecret   string // HMAC secret for outbox deliveries (CAN_BOARD_WEBHOOK_SECRET)
	AdminToken      string // optional second service-account bearer with the admin role only: erasure, legal hold, tombstones (CAN_BOARD_ADMIN_TOKEN)
	IntrospectToken string // credential for the introspection endpoint (CAN_BOARD_INTROSPECT_TOKEN)
	DirectoryToken  string // credential for the people directory (CAN_BOARD_DIRECTORY_TOKEN)
}

// SecretsFromEnv loads and checks the secrets against cfg.
func SecretsFromEnv(getenv func(string) string, cfg *Config) (Secrets, error) {
	s := Secrets{APIToken: getenv("CAN_BOARD_API_TOKEN"), WebhookSecret: getenv("CAN_BOARD_WEBHOOK_SECRET"), IntrospectToken: getenv("CAN_BOARD_INTROSPECT_TOKEN"), AdminToken: getenv("CAN_BOARD_ADMIN_TOKEN"),
		DirectoryToken: getenv("CAN_BOARD_DIRECTORY_TOKEN")}
	var errs []error
	if len(s.APIToken) < 24 {
		errs = append(errs, errors.New("CAN_BOARD_API_TOKEN is required and must be at least 24 characters"))
	}
	if s.AdminToken != "" && (len(s.AdminToken) < 24 || s.AdminToken == s.APIToken) {
		errs = append(errs, errors.New("CAN_BOARD_ADMIN_TOKEN must be at least 24 characters and differ from CAN_BOARD_API_TOKEN"))
	}
	if cfg.Webhook.URL != "" && len(s.WebhookSecret) < 16 {
		errs = append(errs, errors.New("webhook.url is set but CAN_BOARD_WEBHOOK_SECRET is missing or shorter than 16 characters"))
	}
	if cfg.Directory.URL != "" && len(s.DirectoryToken) < 24 {
		errs = append(errs, errors.New("directory.url is set but CAN_BOARD_DIRECTORY_TOKEN is missing or shorter than 24 characters"))
	}
	return s, errors.Join(errs...)
}

// LoadConfig reads and validates a config file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // operator-supplied config path
	if err != nil {
		return nil, err
	}
	c, err := ParseConfig(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// ParseConfig decodes strictly (unknown keys are errors), applies defaults and validates.
func ParseConfig(data []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if c.Listen == "" {
		c.Listen = ":8082"
	}
	if c.DBPath == "" {
		c.DBPath = "/data/board.db"
	}
	var errs []error
	if c.KeyringFile == "" {
		errs = append(errs, errors.New("keyring_file is required: sensitive fields are always encrypted"))
	}
	for _, u := range []struct{ name, v string }{{"webhook.url", c.Webhook.URL}, {"introspect.url", c.Introspect.URL}, {"directory.url", c.Directory.URL}} {
		if u.v == "" {
			continue
		}
		p, err := url.Parse(u.v)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.User != nil {
			errs = append(errs, fmt.Errorf("%s must be an http(s) URL without credentials", u.name))
		}
	}
	if u, err := url.Parse(c.Introspect.URL); c.Introspect.URL != "" && err == nil && u.Scheme == "http" && !c.Introspect.AllowInsecureHTTP {
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
			errs = append(errs, errors.New("introspect.url must be https (or loopback); set introspect.allow_insecure_http only for a protected in-cluster Service"))
		}
	}
	if u, err := url.Parse(c.Directory.URL); c.Directory.URL != "" && err == nil && u.Scheme == "http" && !c.Directory.AllowInsecureHTTP {
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
			errs = append(errs, errors.New("directory.url must be https (or loopback); set directory.allow_insecure_http only for a protected in-cluster Service"))
		}
	}
	if c.UI.Module != "" && c.UI.Module != ModuleBoard && c.UI.Module != ModuleEntity {
		errs = append(errs, errors.New("ui.module is board, entity or empty (both)"))
	}
	if c.UI.IdleMinutes < 0 || c.UI.IdleMinutes > 24*60 || c.UI.AbsoluteHours < 0 || c.UI.AbsoluteHours > 24*30 {
		errs = append(errs, errors.New("ui.idle_minutes and ui.absolute_hours are out of range"))
	}
	known := map[string]bool{}
	for _, cl := range Classes {
		known[cl] = true
	}
	for cl, v := range c.Retention {
		if !known[cl] {
			errs = append(errs, fmt.Errorf("retention: unknown data class %q (known: %s)", cl, strings.Join(Classes, ", ")))
			continue
		}
		if _, err := ParseRetention(v); err != nil {
			errs = append(errs, fmt.Errorf("retention.%s: %w", cl, err))
		} else if legalClass(cl) && v != "legal" {
			errs = append(errs, fmt.Errorf("retention.%s: minutes, resolutions, registers, filings and the audit trail are the legal record and stay `legal`", cl))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &c, nil
}

// RetentionRules merges the configured retention over the defaults.
func (c *Config) RetentionRules() (map[string]RetentionRule, error) {
	r := DefaultRetention()
	for cl, v := range c.Retention {
		rule, err := ParseRetention(v)
		if err != nil {
			return nil, err
		}
		r[cl] = rule
	}
	return r, nil
}
