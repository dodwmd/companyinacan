package adminapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/outhook"
)

func TestWebhookAPI(t *testing.T) {
	h := newPHarness(t)
	h.api.Webhooks = outhook.New(h.db, audit.New(h.db), outhook.Options{Now: func() time.Time { return *h.now }})
	root := h.login("root")
	body := map[string]any{"name": "crm", "url": "https://hooks.example.com/x", "events": []string{"lead.created.v1"}}
	code, out := h.call(root, "POST", "/api/v1/webhooks", body)
	if code != 201 || !strings.Contains(out, `"secret":"whsec_`) {
		t.Fatalf("create = %d %s", code, out)
	}
	var made struct {
		Webhook webhookView `json:"webhook"`
		Secret  string      `json:"secret"`
	}
	_ = json.Unmarshal([]byte(out), &made)
	id := made.Webhook.ID
	if code, out = h.call(root, "GET", "/api/v1/webhooks", nil); code != 200 || strings.Contains(out, "whsec_") || !strings.Contains(out, `"event_types"`) {
		t.Fatalf("list = %d %s", code, out)
	}
	if code, out = h.call(root, "POST", "/api/v1/webhooks/"+id+"/rotate-secret", nil); code != 200 || !strings.Contains(out, "whsec_") {
		t.Fatalf("rotate = %d %s", code, out)
	}
	if code, _ = h.call(root, "POST", "/api/v1/webhooks/"+id+"/disable", nil); code != 204 {
		t.Fatalf("disable = %d", code)
	}
	if code, _ = h.call(root, "POST", "/api/v1/webhooks/"+id+"/enable", nil); code != 204 {
		t.Fatalf("enable = %d", code)
	}
	if code, _ = h.call(root, "POST", "/api/v1/webhooks/replace-key", nil); code != 204 {
		t.Fatalf("replace key = %d", code)
	}
	if code, out = h.call(root, "GET", "/api/v1/webhooks", nil); code != 200 || !strings.Contains(out, `"disabled_reason":"secret"`) {
		t.Fatalf("after replacing the key = %d %s", code, out)
	}
	body["url"] = "http://hooks.example.com"
	if code, _ = h.call(root, "POST", "/api/v1/webhooks", body); code != 400 {
		t.Fatalf("http address = %d", code)
	}
	alice := h.login("alice") // no roles
	if code, _ = h.call(alice, "GET", "/api/v1/webhooks", nil); code != 403 {
		t.Fatalf("without the permission = %d", code)
	}
	root = h.login("root")
	*h.now = h.now.Add(11 * time.Minute)
	if code, _ = h.call(root, "POST", "/api/v1/webhooks/replace-key", nil); code != 403 {
		t.Fatalf("replace key with an old sign-in = %d", code)
	}
	if code, _ = h.call(root, "DELETE", "/api/v1/webhooks/"+id, nil); code != 403 {
		t.Fatalf("with an old sign-in = %d", code)
	}
	root = h.login("root")
	if code, _ = h.call(root, "DELETE", "/api/v1/webhooks/"+id, nil); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ = h.call(root, "DELETE", "/api/v1/webhooks/"+id, nil); code != 404 {
		t.Fatalf("delete again = %d", code)
	}
}
