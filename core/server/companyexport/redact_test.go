package companyexport

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const secretYAML = `schema: 1
name: Acme # was: password LEAK-comment
# old webhook: https://hooks.example/LEAK-headcomment
provider:
  type: ssh
  options:
    secret_access_key: LEAK-sak
    access_key: LEAK-ak
    access_key_id: LEAK-akid
    token_secret_ref: env:CLOUDFLARE_API_TOKEN
x-anchors:
  hook: &hook https://example.net/in/LEAK-anchor
  more: &more
    api_tokens:
      - LEAK-list1
      - name: ci
        value: LEAK-list2
notifications:
  webhooks:
    ops: https://example.net/services/LEAK-ops
    eng: *hook
modules:
  work:
    enabled: true
    settings:
      webhook_url: "https://example.net/h/LEAK-work"
      <<: *more
      rate_limit_per_minute: 60
      trust_proxy: true
  finance:
    settings: {public_base_url: "https://user:LEAK-userinfo@billing.example.com", note: "https://hooks.slack.com/services/LEAK-slack"}
`

func TestRedactYAML(t *testing.T) {
	out, err := redactYAML([]byte(secretYAML))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "LEAK") || strings.Contains(string(out), "#") {
		t.Fatalf("not redacted:\n%s", out)
	}
	var v map[string]any
	if err := yaml.Unmarshal(out, &v); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, kept := range []string{"ops: REDACTED", "env:CLOUDFLARE_API_TOKEN", "rate_limit_per_minute: 60", "trust_proxy: true", "name: Acme"} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("lacks %q:\n%s", kept, out)
		}
	}
	if _, err := redactYAML([]byte("a: &a [*a]\n")); err == nil {
		t.Error("a recursive document was accepted")
	}
}

func TestRedactPatch(t *testing.T) {
	got := redactPatch(`{"ops":[{"path":["modules","work","settings"],"value":{"webhook_url":"https://example.net/LEAK","n":9007199254740993}},` +
		`{"path":["notifications","webhooks"],"value":{"ops":"https://example.net/LEAK2"}},{"path":["name"],"value":"Acme"}]}`)
	if strings.Contains(got, "LEAK") || !strings.Contains(got, "9007199254740993") || !strings.Contains(got, `"Acme"`) || !json.Valid([]byte(got)) {
		t.Fatal(got)
	}
	for _, bad := range []string{"not json LEAK", `{"ops":"LEAK"}`, `{"ops":[{"path":"x","value":"LEAK"}]}`, `{"ops":[],"extra":"LEAK"}`} {
		if got := redactPatch(bad); got != unreadablePatch {
			t.Errorf("%s: %s", bad, got)
		}
	}
}

// No file of an export holds a webhook URL, whether it is in company.yaml or in an edit the admin
// UI recorded.
func TestExportHoldsNoWebhookURL(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(f.s.CompanyFile, []byte(secretYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.db.ExecContext(context.Background(), `INSERT INTO company_changes(id, actor, created_at, base_version, patch_json) VALUES ('c1','root',1,'v',?)`,
		`{"ops":[{"path":["modules","work","settings"],"value":{"webhook_url":"https://example.net/LEAK-patch"}}]}`)
	must(t, err)
	archive, _, err := f.export(t, Options{Only: []string{CorePart}})
	must(t, err)
	files, _ := read(t, archive)
	for name, body := range files {
		if strings.Contains(body, "LEAK") {
			t.Errorf("%s holds a credential:\n%s", name, body)
		}
	}
	for _, name := range []string{"company/records/company_changes.jsonl", "company/records/company_changes.csv"} {
		if !strings.Contains(files[name], "webhook_url") || !strings.Contains(files[name], redacted) {
			t.Errorf("%s: %s", name, files[name])
		}
	}
}
