package work

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/worklink"
)

const (
	linkToken = "people-link-token-0123456789abcdefghijk"
	refA      = "ref_aaaaaaaaaaaaaaaaaaaaaaaa"
	refB      = "ref_bbbbbbbbbbbbbbbbbbbbbbbb"
)

func linkHarness(t *testing.T, project, token string) *harness {
	t.Helper()
	cfg := DefaultConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "work.db")
	cfg.ActionItems.Project = project
	cfg.RateLimit.AuthFailuresPerMin = 0
	clk := &clock{t: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	app, err := NewApp(cfg, Secrets{AdminToken: bootstrap, PeopleToken: token}, Options{Now: clk.Now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	h := &harness{t: t, app: app, clk: clk, h: app.Handler()}
	h.mustDo(201, "POST", "/v1/projects", bootstrap, map[string]any{"key": "TEAM", "name": "Team"})
	h.mustDo(201, "POST", "/v1/projects", bootstrap, map[string]any{"key": "SEC", "name": "Security"})
	return h
}

func linkReq(ref, title string) map[string]any {
	return map[string]any{"ref": ref, "title": title, "assignee": "user:rep", "priority": "P2", "due_date": "2026-12-01"}
}

func TestActionItemRoutesAdmitOnlyThePeopleCredential(t *testing.T) {
	h := linkHarness(t, "TEAM", linkToken)
	writer := h.newToken("service", "w", []string{PermWrite})
	for _, path := range []string{worklink.PathCreate, worklink.PathStatus} {
		for name, tok := range map[string]string{"none": "", "the administrator": bootstrap, "a writer": writer, "a guess": strings.Repeat("x", 40)} {
			if r := h.do("POST", path, tok, linkReq(refA, "t")); r.Code != http.StatusUnauthorized {
				t.Errorf("%s with %s = %d", path, name, r.Code)
			}
		}
	}
	// And that credential opens nothing else.
	for _, c := range [][2]string{{"GET", "/v1/me"}, {"GET", "/v1/projects"}, {"GET", "/v1/issues"}, {"GET", "/v1/issues/TEAM-1"},
		{"POST", "/v1/projects/TEAM/issues"}, {"GET", "/v1/erasures"}, {"GET", "/v1/tokens"}, {"GET", "/v1/audit"}} {
		if r := h.do(c[0], c[1], linkToken, nil); r.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with the people credential = %d", c[0], c[1], r.Code)
		}
	}
	// A tracker without the credential has the routes closed to everyone.
	closed := linkHarness(t, "TEAM", "")
	for _, tok := range []string{"", linkToken, bootstrap} {
		if r := closed.do("POST", worklink.PathCreate, tok, linkReq(refA, "t")); r.Code != http.StatusUnauthorized {
			t.Errorf("without a credential configured = %d", r.Code)
		}
	}
}

func TestActionItemIssueIsMadeOnce(t *testing.T) {
	h := linkHarness(t, "TEAM", linkToken)
	m := h.mustDo(201, "POST", worklink.PathCreate, linkToken, linkReq(refA, "Write the handover"))
	if m["key"] != "TEAM-1" || m["created"] != true {
		t.Fatalf("%v", m)
	}
	m = h.mustDo(200, "POST", worklink.PathCreate, linkToken, linkReq(refA, "Another title"))
	if m["key"] != "TEAM-1" || m["created"] != false {
		t.Fatalf("%v", m)
	}
	issue := h.mustDo(200, "GET", "/v1/issues/TEAM-1", bootstrap, nil)
	if issue["title"] != "Write the handover" || issue["assignee"] != "user:rep" || issue["reporter"] != actionItemsSubject ||
		issue["description"] != "" || issue["type"] != "task" || issue["priority"] != "P2" || issue["due_date"] != "2026-12-01" {
		t.Fatalf("%v", issue)
	}
	if l, _ := issue["labels"].([]any); len(l) != 0 {
		t.Fatalf("labels %v", l)
	}
	// The reference is not shown to the tracker's readers.
	for _, path := range []string{"/v1/issues/TEAM-1", "/v1/issues/TEAM-1/activity", "/v1/audit"} {
		if r := h.do("GET", path, bootstrap, nil); strings.Contains(string(r.Body), refA) {
			t.Errorf("%s shows the reference", path)
		}
	}
}

// The status answer is the state of the issues made through the connection and nothing more.
func TestActionItemStatusShowsOnlyItsOwnIssues(t *testing.T) {
	h := linkHarness(t, "TEAM", linkToken)
	h.mustDo(201, "POST", "/v1/projects/SEC/issues", bootstrap, map[string]any{"type": "task", "title": "Secret"})
	h.mustDo(201, "POST", worklink.PathCreate, linkToken, linkReq(refA, "Handover"))
	h.mustDo(200, "PATCH", "/v1/issues/TEAM-1", bootstrap, map[string]any{"assignee": "user:someone-else", "title": "Renamed"})
	r := h.do("POST", worklink.PathStatus, linkToken, map[string]any{"refs": []string{refA, refB}})
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil || len(out.Items) != 1 {
		t.Fatalf("%s %v", r.Body, err)
	}
	var keys []string
	for k := range out.Items[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if got := strings.Join(keys, ","); got != "category,due_date,key,priority,ref,status" {
		t.Fatalf("fields %s", got)
	}
	// A reference is not an issue key.
	h.mustDo(422, "POST", worklink.PathStatus, linkToken, map[string]any{"refs": []string{"SEC-1"}})
	h.mustDo(422, "POST", worklink.PathStatus, linkToken, map[string]any{"refs": make([]string, worklink.MaxRefs+1)})
}

func TestActionItemRefusals(t *testing.T) {
	none := linkHarness(t, "", linkToken)
	if m := none.mustDo(409, "POST", worklink.PathCreate, linkToken, linkReq(refA, "t")); m["code"] != worklink.CodeNotConfigured {
		t.Fatalf("%v", m)
	}
	missing := linkHarness(t, "NOPE", linkToken)
	if m := missing.mustDo(409, "POST", worklink.PathCreate, linkToken, linkReq(refA, "t")); m["code"] != worklink.CodeProject {
		t.Fatalf("%v", m)
	}
	h := linkHarness(t, "TEAM", linkToken)
	for name, change := range map[string]map[string]any{
		"P0":              {"priority": "P0"},
		"no priority":     {"priority": ""},
		"no title":        {"title": ""},
		"no assignee":     {"assignee": ""},
		"itself":          {"assignee": actionItemsSubject},
		"a bad date":      {"due_date": "tomorrow"},
		"a bad reference": {"ref": "TEAM-1"},
	} {
		in := linkReq(refA, "t")
		for k, v := range change {
			in[k] = v
		}
		if r := h.do("POST", worklink.PathCreate, linkToken, in); r.Code != 422 {
			t.Errorf("%s = %d %s", name, r.Code, r.Body)
		}
	}
	for _, extra := range []string{"project", "description", "labels", "reporter"} {
		in := linkReq(refA, "t")
		in[extra] = "x"
		if r := h.do("POST", worklink.PathCreate, linkToken, in); r.Code != 400 {
			t.Errorf("%s accepted: %d", extra, r.Code)
		}
	}
	h.mustDo(200, "PATCH", "/v1/projects/TEAM", bootstrap, map[string]any{"archived": true})
	if m := h.mustDo(409, "POST", worklink.PathCreate, linkToken, linkReq(refA, "t")); m["code"] != worklink.CodeProject {
		t.Fatalf("%v", m)
	}
}

// Retention deletes the issue; a late retry does not bring it back.
func TestActionItemIssueIsNotMadeAgainAfterItIsDeleted(t *testing.T) {
	s, _ := newTestStore(t)
	mustProject(t, s, "TEAM")
	ctx := context.Background()
	in := worklink.CreateRequest{Ref: refA, Title: "t", Assignee: "user:rep", Priority: "P3"}
	if _, err := s.CreateActionIssue(ctx, "TEAM", in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM issues`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateActionIssue(ctx, "TEAM", in); !errors.Is(err, errActionGone) {
		t.Fatalf("%v", err)
	}
	got, err := s.ActionIssues(ctx, []string{refA})
	if err != nil || len(got) != 1 || !got[0].Gone || got[0].Key != "" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestActionItemAssigneeIsErasedWithTheirOtherTraces(t *testing.T) {
	s, _ := newTestStore(t)
	mustProject(t, s, "TEAM")
	ctx := context.Background()
	if _, err := s.CreateActionIssue(ctx, "TEAM", worklink.CreateRequest{Ref: refA, Title: "t", Assignee: "user:rep", Priority: "P2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ErasePerson(ctx, admin, "user:rep"); err != nil {
		t.Fatal(err)
	}
	is, err := s.GetIssue(ctx, admin, "TEAM-1")
	if err != nil || is.Assignee == nil || !pseudonymRe.MatchString(*is.Assignee) {
		t.Fatalf("%+v %v", is, err)
	}
	var invalid *InvalidError
	if _, err := s.ErasePerson(ctx, admin, actionItemsSubject); !errors.As(err, &invalid) {
		t.Fatalf("the service identity was erased: %v", err)
	}
	if _, _, err := s.CreateToken(ctx, admin, NewToken{Kind: KindService, Subject: actionItemsSubject, Scopes: []string{PermRead}}); !errors.As(err, &invalid) {
		t.Fatalf("a token took the service identity: %v", err)
	}
}

// Asking how issues stand cannot use up the allowance for making them.
func TestActionItemReadsAndCreatesHaveTheirOwnAllowance(t *testing.T) {
	h := linkHarness(t, "TEAM", linkToken)
	h.app.srv.limiter = newRateLimiter(2, time.Minute, 100, h.clk.Now)
	status := map[string]any{"refs": []string{refA}}
	for range 2 {
		h.mustDo(200, "POST", worklink.PathStatus, linkToken, status)
	}
	h.mustDo(429, "POST", worklink.PathStatus, linkToken, status)
	h.mustDo(201, "POST", worklink.PathCreate, linkToken, linkReq(refA, "t"))
}

// docs/people.md: how to find what was made from 1:1s before erasing someone.
func TestActionItemIssuesAreFoundByReporter(t *testing.T) {
	h := linkHarness(t, "TEAM", linkToken)
	h.mustDo(201, "POST", worklink.PathCreate, linkToken, linkReq(refA, "t"))
	h.mustDo(201, "POST", "/v1/projects/SEC/issues", bootstrap, map[string]any{"type": "task", "title": "Other"})
	r := h.do("GET", "/v1/issues?q=reporter%3Acan%3Apeople", bootstrap, nil)
	if r.Code != 200 || !strings.Contains(string(r.Body), "TEAM-1") || strings.Contains(string(r.Body), "SEC-1") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
}

func TestPeopleTokenIsChecked(t *testing.T) {
	env := map[string]string{"CAN_WORK_ADMIN_TOKEN": bootstrap}
	for _, tc := range []struct {
		tok string
		ok  bool
	}{{"", true}, {linkToken, true}, {"short", false}, {bootstrap, false}} {
		env["CAN_WORK_PEOPLE_TOKEN"] = tc.tok
		if _, err := SecretsFromEnv(func(k string) string { return env[k] }); (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.tok, err)
		}
	}
}
