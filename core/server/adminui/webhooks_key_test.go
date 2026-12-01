package adminui

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/server/store"
)

func TestWebhooksPageSealingKeyAndHints(t *testing.T) {
	p := newPUI(t)
	withWebhooks(p)
	root := p.loginAs("root")
	post := func(path string, form url.Values) resp {
		form.Set("csrf", root.csrf)
		return p.do("POST", path, form, root.with()...)
	}
	page := p.do("GET", "/webhooks", nil, root.with()...)
	if !strings.Contains(page.body, "rewrite its backup script before adding a webhook") {
		t.Error("no hint about an older backup script")
	}
	post("/webhooks", url.Values{"name": {"crm"}, "url": {"https://hooks.example.com/x"}, "events": {"lead.created.v1"}})
	list, err := p.ui.Webhooks.List(context.Background())
	must(t, err)
	page = p.do("GET", "/webhooks", nil, root.with()...)
	if !strings.Contains(page.body, `action="/webhooks/replace-key"`) {
		t.Fatal("no way to replace the sealing key")
	}
	if probs := a11yProblems(page.body); len(probs) > 0 {
		t.Error(probs)
	}
	must(t, p.db.InTx(context.Background(), txDisable(list[0].ID, store.ReasonRestore)))
	if page = p.do("GET", "/webhooks", nil, root.with()...); !strings.Contains(page.body, "first make a new secret") {
		t.Error("a restore does not say to make a new secret first")
	}
	must(t, p.db.InTx(context.Background(), func(tx *sql.Tx) error { return store.EnableOutboundTx(context.Background(), tx, list[0].ID) }))
	if r := post("/webhooks/replace-key", url.Values{}); r.StatusCode != 303 {
		t.Fatalf("replace: %d", r.StatusCode)
	}
	if list, err = p.ui.Webhooks.List(context.Background()); err != nil || list[0].DisabledReason != store.ReasonSecret {
		t.Errorf("%v %v", list, err)
	}
	*p.now = p.now.Add(11 * time.Minute)
	if r := post("/webhooks/replace-key", url.Values{}); r.Header.Get("Location") != "/reauth?next=%2Fwebhooks" {
		t.Errorf("with an old sign-in: %d", r.StatusCode)
	}
}
