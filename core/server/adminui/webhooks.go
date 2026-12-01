package adminui

// Outbound webhooks (specs/081-outbound-webhooks): the owner (platform.webhooks) subscribes
// outside addresses to company events. Every change needs a recent proof of identity, which the
// service enforces; a signing secret is shown once, in the answer that made it.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/server/outhook"
	"github.com/dodwmd/companyinacan/core/server/rbac"
	"github.com/dodwmd/companyinacan/core/server/store"
)

const webhooksPath = "/webhooks"

func (s *Server) webhookRoutes() []route {
	return []route{
		{"GET /webhooks", s.authedPerm(rbac.PermWebhooks, s.webhooksPage)},
		{"POST /webhooks", s.authedPerm(rbac.PermWebhooks, s.webhookCreate)},
		{"POST /webhooks/replace-key", s.authedPerm(rbac.PermWebhooks, s.webhookChange("flash.webhook_key_replaced", func(r *http.Request, a outhook.Actor) error {
			return s.Webhooks.ReplaceKey(r.Context(), a)
		}))},
		{"POST /webhooks/{id}/rotate", s.authedPerm(rbac.PermWebhooks, s.webhookRotate)},
		{"POST /webhooks/{id}/enable", s.authedPerm(rbac.PermWebhooks, s.webhookChange("flash.webhook_enabled", s.webhookSetter(true)))},
		{"POST /webhooks/{id}/disable", s.authedPerm(rbac.PermWebhooks, s.webhookChange("flash.webhook_disabled", s.webhookSetter(false)))},
		{"POST /webhooks/{id}/delete", s.authedPerm(rbac.PermWebhooks, s.webhookChange("flash.webhook_deleted", func(r *http.Request, a outhook.Actor) error {
			return s.Webhooks.Delete(r.Context(), a, r.PathValue("id"))
		}))},
	}
}

func (s *Server) webhookSetter(on bool) func(*http.Request, outhook.Actor) error {
	return func(r *http.Request, a outhook.Actor) error {
		return s.Webhooks.SetEnabled(r.Context(), a, r.PathValue("id"), on)
	}
}

type webhookRow struct {
	ID, Name, URL, Events    string
	State, StateClass        string
	Enabled                  bool
	LastSuccess, LastFailure time.Time
	LastError                string
	Dropped                  int
}

type webhooksData struct {
	Rows                  []webhookRow
	Types                 []outhook.EventType
	Recent                bool
	StepUpURL, Error      string
	Secret, SecretName    string
	Name, URL             string // what the refused form held
	Max, DisableAfterFail int
}

var webhookReasons = map[string]string{
	store.ReasonOperator: "wh.state_off",
	store.ReasonFailures: "wh.state_failures",
	store.ReasonSecret:   "wh.state_secret",
	store.ReasonRestore:  "wh.state_restore",
}

func (s *Server) webhookActor(sc *sessionCtx) outhook.Actor {
	return outhook.Actor{Name: sc.User.Username, Recent: s.users().Recent(actorOf(sc))}
}

func (s *Server) webhookNav(r *http.Request, sc *sessionCtx, active string) []navItem {
	if s.Webhooks == nil {
		return nil
	}
	if ok, err := s.allowed(r, sc, rbac.PermWebhooks); err != nil || !ok {
		return nil
	}
	return []navItem{{Href: webhooksPath, Label: s.msg("nav.webhooks"), Current: active == "webhooks"}}
}

func (s *Server) renderWebhooks(w http.ResponseWriter, r *http.Request, sc *sessionCtx, status int, d webhooksData) {
	list, err := s.Webhooks.List(r.Context())
	if err != nil {
		s.internal(w, r, sc, err)
		return
	}
	d.Types, d.Max, d.DisableAfterFail = outhook.EventTypes(), outhook.MaxSubscriptions, outhook.DisableAfter
	d.Recent, d.StepUpURL = s.webhookActor(sc).Recent, "/reauth?next="+url.QueryEscape(webhooksPath)
	for _, h := range list {
		row := webhookRow{ID: h.ID, Name: h.Name, URL: h.URL, Events: strings.Join(h.Events, ", "), Enabled: h.State == store.WebhookEnabled,
			LastSuccess: h.LastSuccess, LastFailure: h.LastFailure, LastError: h.LastError, Dropped: h.Dropped}
		switch {
		case !row.Enabled:
			row.State, row.StateClass = s.msg(webhookReasons[h.DisabledReason]), "err"
			if h.DisabledReason == store.ReasonOperator {
				row.StateClass = "neutral"
			}
		case h.Failures > 0:
			row.State, row.StateClass = s.msg("wh.state_failing", h.Failures), "warn"
		default:
			row.State, row.StateClass = s.msg("wh.state_on"), "ok"
		}
		d.Rows = append(d.Rows, row)
	}
	s.render(w, r, status, "webhooks.html", s.page(r, sc, "webhooks", s.msg("wh.title"), d))
}

func (s *Server) webhooksPage(w http.ResponseWriter, r *http.Request, sc *sessionCtx) {
	if s.Webhooks == nil {
		s.fail(w, r, sc, http.StatusServiceUnavailable, "err.unavailable", "err.unavailable_msg")
		return
	}
	s.renderWebhooks(w, r, sc, http.StatusOK, webhooksData{})
}

var webhookErrors = []struct {
	err error
	key string
}{{outhook.ErrName, "wh.err_name"}, {outhook.ErrURL, "wh.err_url"}, {outhook.ErrEvents, "wh.err_events"}, {outhook.ErrTooMany, "wh.err_many"}}

// webhookFail answers a refused change; form is what to show again.
func (s *Server) webhookFail(w http.ResponseWriter, r *http.Request, sc *sessionCtx, err error, form webhooksData) {
	switch {
	case errors.Is(err, outhook.ErrStepUp):
		http.Redirect(w, r, "/reauth?next="+url.QueryEscape(webhooksPath), http.StatusSeeOther)
		return
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, sc, http.StatusNotFound, "err.not_found_title", "err.not_found")
		return
	}
	for _, e := range webhookErrors {
		if errors.Is(err, e.err) {
			form.Error = s.msg(e.key)
			s.renderWebhooks(w, r, sc, http.StatusBadRequest, form)
			return
		}
	}
	s.internal(w, r, sc, err)
}

func (s *Server) webhookCreate(w http.ResponseWriter, r *http.Request, sc *sessionCtx) {
	if s.Webhooks == nil {
		s.fail(w, r, sc, http.StatusServiceUnavailable, "err.unavailable", "err.unavailable_msg")
		return
	}
	name, address := r.PostFormValue("name"), r.PostFormValue("url")
	h, secret, err := s.Webhooks.Create(r.Context(), s.webhookActor(sc), name, address, r.PostForm["events"])
	if err != nil {
		s.webhookFail(w, r, sc, err, webhooksData{Name: name, URL: address})
		return
	}
	s.renderWebhooks(w, r, sc, http.StatusOK, webhooksData{Secret: secret, SecretName: h.Name})
}

func (s *Server) webhookRotate(w http.ResponseWriter, r *http.Request, sc *sessionCtx) {
	if s.Webhooks == nil {
		s.fail(w, r, sc, http.StatusServiceUnavailable, "err.unavailable", "err.unavailable_msg")
		return
	}
	secret, err := s.Webhooks.Rotate(r.Context(), s.webhookActor(sc), r.PathValue("id"))
	if err != nil {
		s.webhookFail(w, r, sc, err, webhooksData{})
		return
	}
	s.renderWebhooks(w, r, sc, http.StatusOK, webhooksData{Secret: secret, SecretName: r.PathValue("id")})
}

func (s *Server) webhookChange(flash string, f func(*http.Request, outhook.Actor) error) func(http.ResponseWriter, *http.Request, *sessionCtx) {
	return func(w http.ResponseWriter, r *http.Request, sc *sessionCtx) {
		if s.Webhooks == nil {
			s.fail(w, r, sc, http.StatusServiceUnavailable, "err.unavailable", "err.unavailable_msg")
			return
		}
		if err := f(r, s.webhookActor(sc)); err != nil {
			s.webhookFail(w, r, sc, err, webhooksData{})
			return
		}
		s.redirect(w, r, webhooksPath, flash)
	}
}

// disabledWebhooks is what outbound webhooks add to the attention list: those switched off by
// can-core or a restore, not by a person.
func (s *Server) disabledWebhooks(ctx context.Context) ([]overviewRow, error) {
	list, err := s.Webhooks.List(ctx)
	if err != nil {
		return nil, err
	}
	area := s.msg("att.webhooks")
	var out []overviewRow
	for _, h := range list {
		if h.State == store.WebhookDisabled && h.DisabledReason != store.ReasonOperator {
			out = append(out, s.item(area, s.msg("att.webhook", h.Name), s.msg(webhookReasons[h.DisabledReason]), webhooksPath, area))
		}
	}
	return out, nil
}
