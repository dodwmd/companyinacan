package outhook

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/work"
)

type schema struct {
	Properties map[string]schema `json:"properties"`
	Const      string            `json:"const"`
	OneOf      []schema          `json:"oneOf"`
}

func (s schema) has(field string) bool {
	if _, ok := s.Properties[field]; ok {
		return true
	}
	return slices.ContainsFunc(s.OneOf, func(o schema) bool { return o.has(field) })
}

// Every allow-listed type, publisher and field is what the published event schema says.
func TestAllowListMatchesTheEventSchemas(t *testing.T) {
	for _, e := range EventTypes() {
		b, err := os.ReadFile("../../../schemas/events/" + e.Type + ".json")
		if err != nil {
			t.Errorf("%s: %v", e.Type, err)
			continue
		}
		var s schema
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		if got := s.Properties["source"].Const; got != e.Source {
			t.Errorf("%s: source %q, the schema says %q", e.Type, e.Source, got)
		}
		for _, f := range e.Fields {
			if !s.Properties["data"].has(f) {
				t.Errorf("%s: the schema has no data field %q", e.Type, f)
			}
		}
	}
}

func TestOnlyDefaultStatusNamesAreSent(t *testing.T) {
	for _, s := range work.DefaultWorkflow().Statuses {
		if !status(s.Name) {
			t.Errorf("default status %q is dropped", s.Name)
		}
	}
	body, err := Payload(store.Event{ID: "evt_1", Type: "work.issue.transitioned.v1", Source: "work",
		DataJSON: `{"issue_key":"OPS-1","project":"OPS","from":"waiting_on_ann","to":"done","to_category":"done"}`})
	if err != nil || strings.Contains(string(body), "ann") || !strings.Contains(string(body), `"to":"done"`) {
		t.Errorf("%s %v", body, err)
	}
}

// Nothing of sign-in, people, feedback, votes and the like may be added without this test being
// looked at, and no field that names a person or holds typed text.
func TestAllowListHoldsNothingPersonal(t *testing.T) {
	prefixes := []string{"person.", "equity.", "board.", "entity.", "review.", "oneonone.", "goal.", "feedback.", "ballot.", "auth.", "login.", "sso.", "identity.",
		"application.", "candidate.", "approval.", "notification.", "timeoff.", "timesheet.", "expense.", "ticket.", "subscriber.", "file.", "provision.", "checklist.", "journal.", "work.comment."}
	fields := []string{"email", "name", "fields", "party_id", "person", "actor", "assignee", "reporter", "approvers", "requester", "title", "description", "changes", "department", "slug", "reason", "ref", "sha256"}
	for _, e := range EventTypes() {
		for _, p := range prefixes {
			if strings.HasPrefix(e.Type, p) {
				t.Errorf("%s may not be subscribed to", e.Type)
			}
		}
		for _, f := range e.Fields {
			if slices.Contains(fields, f) {
				t.Errorf("%s: field %q may not be sent", e.Type, f)
			}
		}
	}
}

func TestPayloadKeepsOnlyAllowedValues(t *testing.T) {
	e := store.Event{ID: "evt_1", Type: "lead.created.v1", Source: "forms", Time: time.Unix(1_700_000_000, 0),
		DataJSON: `{"lead_id":"ld_0123456789abcdef01234567","form_id":"contact","submitted_at":"2026-01-02T03:04:05Z","email":"ann@example.com","name":"Ann","fields":{"message":"private words"},"party_id":"p1","extra":1}`}
	body, err := Payload(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"evt_1","type":"lead.created.v1","time":"2023-11-14T22:13:20Z","source":"forms","data":{"form_id":"contact","lead_id":"ld_0123456789abcdef01234567","submitted_at":"2026-01-02T03:04:05Z"}}`
	if string(body) != want {
		t.Errorf("payload\n%s\nwant\n%s", body, want)
	}
	// A value of another shape under an allowed name stays here.
	inv := store.Event{ID: "evt_2", Type: "invoice.paid.v1", Source: "finance", DataJSON: `{"invoice_id":"ann@example.com","number":"Ann Example","currency":{"n":"Ann"},"total_minor":12345678901234,"paid_minor":-1}`}
	body, err = Payload(inv)
	if err != nil || !strings.Contains(string(body), `"data":{"total_minor":12345678901234}`) {
		t.Errorf("%s %v", body, err)
	}
	// Another module publishing the type, and a type that is not listed, send nothing.
	e.Source = "wiki"
	if _, err := Payload(e); err == nil {
		t.Error("an event of another publisher was accepted")
	}
	if _, err := Payload(store.Event{Type: "person.created.v1", Source: "people", DataJSON: `{}`}); err == nil {
		t.Error("an unlisted type was accepted")
	}
}

func TestAddressRules(t *testing.T) {
	for _, ok := range []string{"https://hooks.example.com/a/b?token=x", "https://example.com", "https://example.com:443/x", "https://Hooks.Example.COM./x"} {
		if _, good := parseURL(ok); !good {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{
		"", "http://example.com/x", "ftp://example.com", "https://", "https:example.com", "https://user:pw@example.com", "https://example.com/#f",
		"https://example.com:8443", "https://example.com:6443", "https://localhost/x", "https://a.localhost", "https://intranet", "https://db.can-data.svc",
		"https://can-core.can-system.svc.cluster.local", "https://printer.local", "https://metadata.google.internal", "https://box.lan", "https://x.home.arpa",
		"https://127.0.0.1", "https://10.0.0.1", "https://93.184.216.34", "https://[::1]", "https://[2606:4700::1]", "https://2130706433", "https://127.1",
		"https://0x7f.0.0.0x1", "https://example..com", "https://exa mple.com", "https://exämple.com", "https://example.com/" + strings.Repeat("a", 500),
	} {
		if _, good := parseURL(bad); good {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestGuardRefusesEverythingThatIsNotAPublicAddress(t *testing.T) {
	g := newGuard([]string{"198.51.99.7", "2606:4700::7", "", "not an address"})
	for _, bad := range []string{
		"0.0.0.0", "127.0.0.1", "127.8.9.10", "10.0.0.1", "10.42.0.1", "10.43.0.1", "172.16.5.4", "192.168.1.1", "100.64.0.1", "100.100.100.200",
		"169.254.169.254", "168.63.129.16", "224.0.0.1", "255.255.255.255", "198.51.99.7",
		"::", "::1", "fe80::1", "fe80::1%eth0", "fd00:ec2::254", "fc00::1", "fec0::1", "ff02::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254",
		"64:ff9b::a9fe:a9fe", "64:ff9b::a83f:8110", "64:ff9b::c633:6307", "2002:7f00:1::1", "2001:db8::1", "2606:4700::7", "5f00::1",
	} {
		if g.allows(netip.MustParseAddr(bad)) {
			t.Errorf("%s allowed", bad)
		}
	}
	for _, ok := range []string{"93.184.216.34", "2606:4700::1111", "64:ff9b::5db8:d822"} {
		if !g.allows(netip.MustParseAddr(ok)) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, port := range []string{"80", "6443", "8443", "25"} {
		if g.control("tcp4", "93.184.216.34:"+port, nil) == nil {
			t.Errorf("port %s allowed", port)
		}
	}
	if err := g.control("tcp4", "93.184.216.34:443", nil); err != nil {
		t.Error(err)
	}
}

// The check is made on the address being connected to, so a name is no way round it. Nothing here
// leaves the machine: the connections are refused before they are made.
func TestClientRefusesAtConnectTime(t *testing.T) {
	c := newGuard(nil).client()
	for _, u := range []string{"https://localhost/x", "https://127.0.0.1/x", "https://[::1]/x", "https://169.254.169.254/latest/meta-data/"} {
		req, _ := http.NewRequest(http.MethodPost, u, nil)
		resp, err := c.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s: connected", u)
		} else if !errors.Is(err, errAddress) {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestClientFollowsNoRedirect(t *testing.T) {
	followed := false
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			followed = true
			return
		}
		http.Redirect(w, r, srv.URL+"/next", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := newGuard(nil).client()
	c.Transport = srv.Client().Transport // the guard would refuse the loopback receiver
	resp, err := c.Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || followed {
		t.Errorf("status %d, followed %v", resp.StatusCode, followed)
	}
}
