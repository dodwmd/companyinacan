package companyexport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const secretYAML = `schema: 1
name: Acme # was: password LEAK-comment
# old webhook: https://hooks.example/LEAK-headcomment
domain: acme.example
provider:
  type: ssh
  options:
    secret_access_key: LEAK-sak
    pwd: LEAK-pwd
    smtp_pass: LEAK-smtp
    anything: [{deeper: LEAK-deeper}]
x-anchors:
  hook: &hook https://example.net/in/LEAK-anchor
  more: &more
    api_tokens: [LEAK-list1, {name: ci, value: LEAK-list2}]
notifications:
  webhooks:
    ops: https://example.net/services/LEAK-ops
    eng: *hook
modules:
  work:
    enabled: true
    settings:
      webhook: https://example.net/h/LEAK-work
      webhooks: [https://example.net/h/LEAK-webhooks]
      slack_webhook: LEAK-slackhook
      webhook_uri: LEAK-uri
      secret_key: LEAK-secretkey
      signing_key: LEAK-signing
      encryption_key: LEAK-encryption
      client_secret_value: LEAK-clientsecret
      header: "Authorization: Bearer LEAK-bearer"
      dsn: "postgres://db.example/app?password=LEAK-dsn"
      dsn2: "host=db password=LEAK-dsn2"
      userinfo: https://LEAK-userinfo@billing.example.com
      query: https://example.net/x?token=LEAK-query
      telegram: https://api.telegram.org/botLEAK-telegram/sendMessage
      innocently_named: LEAK-plain
      <<: *more
  finance:
    settings: {nested: {a: LEAK-nested}, "https://example.net/?t=LEAK-key": true}
  people:
    unknown_field: LEAK-unknownfield
sso:
  issuer: https://LEAK-sso@id.example.com/realm?access_token=LEAK-issuerq#LEAK-issuerf
  client_id: can
  client_secret_ref: 9f8e7d6c5b4a39281706
  group_roles: {"/engineering": [work:member]}
site:
  hero:
    headline: Hello
    cta: {label: Go, href: "https://LEAK-cta@example.com/join?sig=LEAK-sig"}
  same_as: ["https://social.example/acme?token=LEAK-sameas", "notaurl:LEAK-opaque"]
backup:
  endpoint: https://LEAK-ep@s3.example.com/LEAK-eppath?x=LEAK-epq
  bucket: acme
  secret_ref: env:S3_KEY
email:
  relay: {host: "user:LEAK-relay@smtp.example.com", port: 587, secret_ref: smtp}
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
	for _, kept := range []string{"name: Acme", "domain: acme.example", "type: ssh", "ops: REDACTED", "pwd: REDACTED", "enabled: true",
		"finance:\n        settings: REDACTED", "issuer: https://id.example.com/realm\n", "client_secret_ref: REDACTED", "work:member",
		"headline: Hello", "href: https://example.com/join\n", "https://social.example/acme\n", "endpoint: https://s3.example.com\n",
		"bucket: acme", "secret_ref: env:S3_KEY", "port: 587"} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("lacks %q:\n%s", kept, out)
		}
	}
	for _, bad := range []string{"a: &a [*a]\n", "a: [LEAK\n", "just LEAK", "- LEAK\n", "name: a\nname: LEAK\n", "name: a\n---\nname: LEAK\n"} {
		if out, err := redactYAML([]byte(bad)); !errors.Is(err, errUnreadable) || len(out) != 0 {
			t.Errorf("%q was accepted: %s %v", bad, out, err)
		}
	}
	for _, empty := range []string{"", "# LEAK\n"} {
		if out, err := redactYAML([]byte(empty)); err != nil || len(out) != 0 {
			t.Errorf("%q: %s %v", empty, out, err)
		}
	}
}

// What the allow-list names is in the schema, and the only things of the schema it does not name
// are the open objects.
func TestAllowListFollowsTheSchema(t *testing.T) {
	b, err := os.ReadFile("../../../schemas/company.v1.schema.json")
	must(t, err)
	var root map[string]any
	must(t, json.Unmarshal(b, &root))
	inSchema := map[string]bool{}
	var walk func(n map[string]any, path string, depth int)
	walk = func(n map[string]any, path string, depth int) {
		if r, ok := n["$ref"].(string); ok {
			at := root
			for _, p := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
				at = at[p].(map[string]any)
			}
			walk(at, path, depth+1)
		}
		inSchema[path] = true
		for _, k := range []string{"oneOf", "anyOf", "allOf"} {
			l, _ := n[k].([]any)
			for _, c := range l {
				walk(c.(map[string]any), path, depth+1)
			}
		}
		props, _ := n["properties"].(map[string]any)
		for k, v := range props {
			if c, ok := v.(map[string]any); ok && depth < 30 {
				walk(c, path+"."+k, depth+1)
			}
		}
		if c, ok := n["additionalProperties"].(map[string]any); ok {
			walk(c, path+".*", depth+1)
		}
		if pp, ok := n["patternProperties"].(map[string]any); ok {
			for _, v := range pp {
				walk(v.(map[string]any), path+".*", depth+1)
			}
		}
		if c, ok := n["items"].(map[string]any); ok {
			walk(c, path+".*", depth+1)
		}
	}
	walk(root, "", 0)
	listed := map[string]bool{}
	var list func(s *shape, path string)
	list = func(s *shape, path string) {
		listed[path] = true
		if s == nil {
			return
		}
		for k, f := range s.fields {
			list(f, path+"."+k)
		}
		if s.kind == kList || s.kind == kNamed {
			list(s.elem, path+".*")
		}
	}
	list(companyShape(), "")
	var extra, missing []string
	for p := range listed {
		if !inSchema[p] {
			extra = append(extra, p)
		}
	}
	for p := range inSchema {
		if !listed[p] {
			missing = append(missing, p)
		}
	}
	slices.Sort(extra)
	slices.Sort(missing)
	if len(extra) > 0 || len(missing) > 0 {
		t.Errorf("allowed but not in the schema: %v\nin the schema but not classified: %v", extra, missing)
	}
}

func TestRedactPatch(t *testing.T) {
	got := redactPatch(`{"ops":[{"path":["modules","work","settings"],"value":{"webhook":"https://example.net/LEAK","n":"LEAK-2"}},` +
		`{"path":["modules","work","settings","deep"],"value":"LEAK-3"},{"path":["notifications","webhooks"],"value":{"ops":"https://example.net/LEAK4"}},` +
		`{"path":["provider","options"],"value":{"server_ram_mb":8192}},{"path":["unknown"],"value":{"a":"LEAK-5"}},` +
		`{"path":["name"],"value":"Acme"},{"path":["modules","work","enabled"],"value":true},{"path":["dns","ttl"],"value":9007199254740993},` +
		`{"path":["modules","crm"],"value":null}]}`)
	if strings.Contains(got, "LEAK") || strings.Contains(got, "8192") || !json.Valid([]byte(got)) {
		t.Fatal(got)
	}
	for _, kept := range []string{`"Acme"`, `"value":true`, "9007199254740993", `"server_ram_mb":"REDACTED"`, `"value":null`} {
		if !strings.Contains(got, kept) {
			t.Errorf("lacks %s: %s", kept, got)
		}
	}
	for _, bad := range []string{"not json LEAK", `["LEAK"]`, `{"ops":"LEAK"}`, `{"ops":["LEAK"]}`, `{"ops":[{"path":"x","value":"LEAK"}]}`,
		`{"ops":[{"path":[],"value":"LEAK"}]}`, `{"ops":[{"path":["https://x/?t=LEAK"],"value":1}]}`, `{"ops":[],"extra":"LEAK"}`,
		`{"ops":[{"path":["name"],"value":1,"was":"LEAK"}]}`} {
		if got := redactPatch(bad); got != unreadablePatch {
			t.Errorf("%s: %s", bad, got)
		}
	}
}

// No file of an export holds a credential, whether it is in company.yaml or in an edit the admin
// UI recorded.
func TestExportHoldsNoCredentialOfCompanyYAML(t *testing.T) {
	f := newFixture(t)
	must(t, os.WriteFile(f.s.CompanyFile, []byte(secretYAML), 0o600))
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

// The hash of an offboarded person's account name does not leave.
func TestExportHoldsNoSubjectHash(t *testing.T) {
	f := newFixture(t)
	_, err := f.db.ExecContext(context.Background(), `INSERT INTO offboarded_parties(party_id, subject_ref, effective_date, recorded_at) VALUES ('per_KEPT','ORACLE','2026-01-01',1)`)
	must(t, err)
	archive, _, err := f.export(t, Options{Only: []string{CorePart}})
	must(t, err)
	files, _ := read(t, archive)
	for name, body := range files {
		if strings.Contains(body, "ORACLE") {
			t.Errorf("%s holds the hash", name)
		}
	}
	if !strings.Contains(files["company/records/offboarded_parties.jsonl"], "per_KEPT") {
		t.Error("the row is missing")
	}
}
