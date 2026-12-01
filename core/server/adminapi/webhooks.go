package adminapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/dodwmd/companyinacan/core/server/httpx"
	"github.com/dodwmd/companyinacan/core/server/outhook"
	"github.com/dodwmd/companyinacan/core/server/rbac"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// Outbound webhooks (specs/081-outbound-webhooks). platform.webhooks; every change needs a recent
// sign-in or confirmation.

func (s *Server) webhookRoutes() []route {
	p := rbac.PermWebhooks
	return []route{
		{"GET /api/v1/webhooks", s.authedPerm(p, s.listWebhooks)},
		{"POST /api/v1/webhooks", s.authedPerm(p, s.createWebhook)},
		{"POST /api/v1/webhooks/replace-key", s.authedPerm(p, s.replaceWebhookKey)},
		{"POST /api/v1/webhooks/{id}/rotate-secret", s.authedPerm(p, s.rotateWebhook)},
		{"POST /api/v1/webhooks/{id}/enable", s.authedPerm(p, s.setWebhook(true))},
		{"POST /api/v1/webhooks/{id}/disable", s.authedPerm(p, s.setWebhook(false))},
		{"DELETE /api/v1/webhooks/{id}", s.authedPerm(p, s.deleteWebhook)},
	}
}

type webhookView struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Events         []string `json:"events"`
	State          string   `json:"state"`
	DisabledReason string   `json:"disabled_reason,omitempty"`
	Failures       int      `json:"failures"`
	Dropped        int      `json:"dropped"`
	LastSuccessAt  string   `json:"last_success_at,omitempty"`
	LastFailureAt  string   `json:"last_failure_at,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	CreatedAt      string   `json:"created_at"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func viewWebhook(h store.OutboundWebhook) webhookView {
	return webhookView{ID: h.ID, Name: h.Name, URL: h.URL, Events: h.Events, State: h.State, DisabledReason: h.DisabledReason, Failures: h.Failures,
		Dropped: h.Dropped, LastSuccessAt: stamp(h.LastSuccess), LastFailureAt: stamp(h.LastFailure), LastError: h.LastError, CreatedAt: stamp(h.CreatedAt)}
}

func (s *Server) webhookActor(p principal) outhook.Actor {
	return outhook.Actor{Name: p.User.Username, Recent: s.users().Recent(actorOf(p))}
}

func (s *Server) webhookErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, outhook.ErrStepUp):
		httpx.Problem(w, http.StatusForbidden, "this needs a sign-in of the last 10 minutes: sign in again and repeat the request")
	case errors.Is(err, store.ErrNotFound):
		httpx.Problem(w, http.StatusNotFound, "no such webhook")
	case errors.Is(err, outhook.ErrTooMany):
		httpx.Problem(w, http.StatusConflict, err.Error())
	case errors.Is(err, outhook.ErrName), errors.Is(err, outhook.ErrURL), errors.Is(err, outhook.ErrEvents):
		httpx.Problem(w, http.StatusBadRequest, err.Error())
	default:
		s.internal(w, r, err)
	}
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request, _ principal) {
	if s.Webhooks == nil {
		s.unavailable(w)
		return
	}
	list, err := s.Webhooks.List(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	items := make([]webhookView, 0, len(list))
	for _, h := range list {
		items = append(items, viewWebhook(h))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "event_types": outhook.EventTypes()})
}

func (s *Server) createWebhook(w http.ResponseWriter, r *http.Request, p principal) {
	if s.Webhooks == nil {
		s.unavailable(w)
		return
	}
	var b struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if !httpx.DecodeJSON(w, r, &b) {
		return
	}
	h, secret, err := s.Webhooks.Create(r.Context(), s.webhookActor(p), b.Name, b.URL, b.Events)
	if err != nil {
		s.webhookErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"webhook": viewWebhook(h), "secret": secret})
}

func (s *Server) rotateWebhook(w http.ResponseWriter, r *http.Request, p principal) {
	if s.Webhooks == nil {
		s.unavailable(w)
		return
	}
	secret, err := s.Webhooks.Rotate(r.Context(), s.webhookActor(p), r.PathValue("id"))
	if err != nil {
		s.webhookErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"secret": secret})
}

func (s *Server) replaceWebhookKey(w http.ResponseWriter, r *http.Request, p principal) {
	if s.Webhooks == nil {
		s.unavailable(w)
		return
	}
	if err := s.Webhooks.ReplaceKey(r.Context(), s.webhookActor(p)); err != nil {
		s.webhookErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setWebhook(on bool) func(http.ResponseWriter, *http.Request, principal) {
	return func(w http.ResponseWriter, r *http.Request, p principal) {
		if s.Webhooks == nil {
			s.unavailable(w)
			return
		}
		if err := s.Webhooks.SetEnabled(r.Context(), s.webhookActor(p), r.PathValue("id"), on); err != nil {
			s.webhookErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request, p principal) {
	if s.Webhooks == nil {
		s.unavailable(w)
		return
	}
	if err := s.Webhooks.Delete(r.Context(), s.webhookActor(p), r.PathValue("id")); err != nil {
		s.webhookErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
