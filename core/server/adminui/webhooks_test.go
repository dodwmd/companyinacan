package adminui

import (
	"context"
	"database/sql"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/server/outhook"
	"github.com/dodwmd/companyinacan/core/server/store"
)

var whsecRe = regexp.MustCompile(`whsec_[A-Za-z0-9_-]{43}`)

func withWebhooks(p *pui) {
	p.ui.Webhooks = outhook.New(p.db, p.audit, outhook.Options{Now: func() time.Time { return *p.now }})
}

func TestWebhooksPage(t *testing.T) {
	p := newPUI(t)
	withWebhooks(p)
	root := p.loginAs("root")
	post := func(path string, form url.Values) resp {
		form.Set("csrf", root.csrf)
		return p.do("POST", path, form, root.with()...)
	}
	page := p.do("GET", "/webhooks", nil, root.with()...)
	if page.StatusCode != 200 || !strings.Contains(page.body, `action="/webhooks"`) || !strings.Contains(page.body, "lead.created.v1") || strings.Contains(page.body, "person.created.v1") {
		t.Fatalf("%d %s", page.StatusCode, page.body)
	}
	if probs := a11yProblems(page.body); len(probs) > 0 {
		t.Error(probs)
	}
	form := func() url.Values {
		return url.Values{"name": {"crm"}, "url": {"https://hooks.example.com/x"}, "events": {"lead.created.v1", "invoice.paid.v1"}}
	}
	bad := form()
	bad.Set("url", "https://10.0.0.1/x")
	if r := post("/webhooks", bad); r.StatusCode != 400 || whsecRe.MatchString(r.body) || !strings.Contains(r.body, "https on port 443") {
		t.Errorf("a private address: %d", r.StatusCode)
	}
	r := post("/webhooks", form())
	secret := whsecRe.FindString(r.body)
	if r.StatusCode != 200 || secret == "" {
		t.Fatalf("%d %s", r.StatusCode, r.body)
	}
	if probs := a11yProblems(r.body); len(probs) > 0 {
		t.Error(probs)
	}
	list, err := p.ui.Webhooks.List(context.Background())
	must(t, err)
	id := list[0].ID
	if page := p.do("GET", "/webhooks", nil, root.with()...); strings.Contains(page.body, secret) {
		t.Error("the secret is shown again")
	}
	if r := post("/webhooks/"+id+"/rotate", url.Values{}); r.StatusCode != 200 || !whsecRe.MatchString(r.body) || strings.Contains(r.body, secret) {
		t.Errorf("rotate: %d", r.StatusCode)
	}
	for _, step := range []string{"disable", "enable"} {
		if r := post("/webhooks/"+id+"/"+step, url.Values{}); r.StatusCode != 303 {
			t.Errorf("%s: %d", step, r.StatusCode)
		}
	}
	if r := post("/webhooks/wh_missing/enable", url.Values{}); r.StatusCode != 404 {
		t.Errorf("unknown: %d", r.StatusCode)
	}

	// What can-core switched off itself is on the owner's attention list, and only theirs.
	if page := p.do("GET", "/overview", nil, root.with()...); strings.Contains(page.body, "Webhook crm") {
		t.Error("a working webhook is listed")
	}
	must(t, p.db.InTx(context.Background(), txDisable(id, store.ReasonFailures)))
	if page := p.do("GET", "/overview", nil, root.with()...); !strings.Contains(page.body, "Webhook crm") || !strings.Contains(page.body, "after repeated failures") {
		t.Error("not on the attention list")
	}

	// An old sign-in must be proved again before anything changes.
	*p.now = p.now.Add(11 * time.Minute)
	for _, path := range []string{"/webhooks", "/webhooks/" + id + "/rotate", "/webhooks/" + id + "/enable", "/webhooks/" + id + "/delete"} {
		if r := post(path, form()); r.StatusCode != 303 || r.Header.Get("Location") != "/reauth?next=%2Fwebhooks" {
			t.Errorf("%s with an old sign-in: %d %s", path, r.StatusCode, r.Header.Get("Location"))
		}
	}
	if page := p.do("GET", "/webhooks", nil, root.with()...); strings.Contains(page.body, `action="/webhooks`) {
		t.Error("the forms are offered to a stale session")
	}
	if list, _ := p.ui.Webhooks.List(context.Background()); len(list) != 1 || list[0].State != store.WebhookDisabled {
		t.Errorf("changed by a stale session: %v", list)
	}
}

func TestWebhooksAreTheOwners(t *testing.T) {
	p := newPUI(t)
	withWebhooks(p)
	_, err := p.db.ExecContext(context.Background(), `INSERT INTO rbac_assignments(subject, role, scope, granted_by, granted_at) VALUES ('user:alice','operator','','test',0)`)
	must(t, err)
	p.rb.Invalidate()
	alice := p.loginAs("alice")
	for _, route := range p.ui.webhookRoutes() {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		var form url.Values
		if method == "POST" {
			form = url.Values{"csrf": {alice.csrf}}
		}
		if r := p.do(method, strings.ReplaceAll(pattern, "{id}", "wh_x"), form, alice.with()...); r.StatusCode != 403 {
			t.Errorf("%s as an operator: %d", route.pattern, r.StatusCode)
		}
	}
	if page := p.do("GET", "/dashboard", nil, alice.with()...); strings.Contains(page.body, `href="/webhooks"`) {
		t.Error("the link is offered to an operator")
	}
}

func txDisable(id, reason string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error { return store.DisableOutboundTx(context.Background(), tx, id, reason) }
}
