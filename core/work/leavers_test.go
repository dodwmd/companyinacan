package work

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
	"github.com/dodwmd/companyinacan/core/people"
)

// specs/079-hire-leave: the open work of people who left.

const (
	leaverSecret = "can-webhook-secret-0123456789"
	partyAlice   = "pers_aaaaaaaaaaaaaaaaaaaaaaaa"
	partyBob     = "pers_bbbbbbbbbbbbbbbbbbbbbbbb"
)

func leaverHarness(t *testing.T) *harness {
	t.Helper()
	core := fakecore.New(t, "work")
	cfg := DefaultConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "work.db")
	clk := &clock{t: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	app, err := NewApp(cfg, Secrets{AdminToken: bootstrap, CanSecret: leaverSecret}, Options{Now: clk.Now, Logger: slog.New(slog.DiscardHandler), Can: core.Client(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return &harness{t: t, app: app, clk: clk, h: app.Handler()}
}

// deliver posts an event as can-core does, signed with secret.
func (h *harness) deliver(secret, id, typ, source string, data map[string]any) int {
	h.t.Helper()
	d, err := json.Marshal(data)
	if err != nil {
		h.t.Fatal(err)
	}
	body, err := json.Marshal(modclient.Event{ID: id, Type: typ, Time: h.clk.Now(), Source: source, Data: d})
	if err != nil {
		h.t.Fatal(err)
	}
	now := h.clk.Now()
	return h.do("POST", "/v1/can/events", "", string(body), "X-Can-Timestamp", strconv.FormatInt(now.Unix(), 10),
		"X-Can-Signature", modclient.Sign(secret, now, body)).Code
}

func offboarded(party, subject string) map[string]any {
	d := map[string]any{"party_id": party, "kind": "employee", "effective_date": "2026-11-24"}
	if subject != "" {
		d["subject_ref"] = people.SubjectRef(subject)
	}
	return d
}

func (h *harness) leave(id, party, subject string) {
	h.t.Helper()
	if code := h.deliver(leaverSecret, id, eventOffboarded, "people", offboarded(party, subject)); code != 204 {
		h.t.Fatalf("delivery: %d", code)
	}
}

func (h *harness) leavers(token string) []map[string]any {
	h.t.Helper()
	return items(h.t, h.mustDo(200, "GET", "/v1/reports/leavers", token, nil))
}

// leaverRows is what the tracker holds about leavers.
func (h *harness) leaverRows() string {
	h.t.Helper()
	rs, err := h.app.Store().db.QueryContext(context.Background(), `SELECT party_id || '|' || subject_ref || '|' || left_on FROM leavers ORDER BY party_id`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	var out []string
	for rs.Next() {
		var v string
		if err := rs.Scan(&v); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rs.Err(); err != nil {
		h.t.Fatal(err)
	}
	return strings.Join(out, " ")
}

// seedLeaver: alice has an open issue in ACME and one in SEC, and a resolved one; bob has one.
func (h *harness) seedLeaver() {
	h.t.Helper()
	h.setup()
	for _, in := range []struct{ project, title, assignee string }{
		{"ACME", "Open here", "user:alice"}, {"SEC", "Open there", "user:alice"},
		{"ACME", "Done already", "user:alice"}, {"ACME", "Bob's", "user:bob"},
	} {
		h.mustDo(201, "POST", "/v1/projects/"+in.project+"/issues", bootstrap, map[string]any{"type": "task", "title": in.title, "assignee": in.assignee})
	}
	h.mustDo(200, "POST", "/v1/issues/ACME-2/transitions", bootstrap, map[string]any{"to": "in_progress"})
	h.mustDo(200, "POST", "/v1/issues/ACME-2/transitions", bootstrap, map[string]any{"to": "done"})
}

func TestSubjectRefMatchesThePeopleModule(t *testing.T) {
	for _, s := range []string{"user:alice", "user:sso-0123", "Ann@Example.com", ""} {
		if subjectRef(s) != people.SubjectRef(s) {
			t.Fatalf("%q: %s != %s", s, subjectRef(s), people.SubjectRef(s))
		}
	}
}

func TestOffboardingListsOpenWorkAndChangesNothing(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	if got := h.leavers(bootstrap); len(got) != 0 {
		t.Fatalf("nobody has left: %v", got)
	}
	before := h.mustDo(200, "GET", "/v1/issues/ACME-1", bootstrap, nil)
	h.leave("evt_1", partyAlice, "user:alice")
	got := h.leavers(bootstrap)
	if len(got) != 1 || got[0]["person"] != "user:alice" || got[0]["party_id"] != partyAlice || got[0]["left_on"] != "2026-11-24" || got[0]["open"] != float64(2) {
		t.Fatalf("%v", got)
	}
	after := h.mustDo(200, "GET", "/v1/issues/ACME-1", bootstrap, nil)
	if after["assignee"] != "user:alice" || after["version"] != before["version"] {
		t.Fatalf("an event changed an issue: %v", after)
	}
	// Reassigning is what takes an issue off the list.
	h.mustDo(200, "PATCH", "/v1/issues/ACME-1", bootstrap, map[string]any{"assignee": "user:bob"})
	h.mustDo(200, "PATCH", "/v1/issues/SEC-1", bootstrap, map[string]any{"assignee": nil})
	if got := h.leavers(bootstrap); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestLeaverEventsAreAuthenticatedAndRedeliverySafe(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	if code := h.deliver("another-secret-0123456789abc", "evt_x", eventOffboarded, "people", offboarded(partyAlice, "user:alice")); code != 401 {
		t.Fatalf("forged: %d", code)
	}
	if r := h.do("POST", "/v1/can/events", bootstrap, "{}"); r.Code != 401 {
		t.Fatalf("a token is not a signature: %d", r.Code)
	}
	// Dropped, not retried: another publisher, nonsense, and a person with no account.
	for i, c := range []struct {
		source string
		data   map[string]any
	}{
		{"jobs", offboarded(partyAlice, "user:alice")},
		{"people", map[string]any{"party_id": "user:alice", "subject_ref": people.SubjectRef("user:alice"), "effective_date": "2026-11-24"}},
		{"people", map[string]any{"party_id": partyAlice, "subject_ref": people.SubjectRef("user:alice"), "effective_date": "soon"}},
		{"people", offboarded(partyAlice, "")},
	} {
		if code := h.deliver(leaverSecret, "evt_d"+strconv.Itoa(i), eventOffboarded, c.source, c.data); code != 204 {
			t.Fatalf("case %d: %d", i, code)
		}
	}
	if rows := h.leaverRows(); rows != "" {
		t.Fatalf("kept: %s", rows)
	}
	h.leave("evt_1", partyAlice, "user:alice")
	h.leave("evt_1", partyAlice, "user:alice")
	h.leave("evt_2", partyAlice, "user:alice")
	if got := h.leavers(bootstrap); len(got) != 1 || got[0]["open"] != float64(2) {
		t.Fatalf("%v", got)
	}
	h.mustDo(204, "POST", "/v1/reports/leavers/"+partyAlice+"/dismiss", bootstrap, nil)
	h.mustDo(204, "POST", "/v1/reports/leavers/"+partyAlice+"/dismiss", bootstrap, nil)
	h.leave("evt_3", partyAlice, "user:alice")
	if got := h.leavers(bootstrap); len(got) != 0 {
		t.Fatalf("a redelivery undid a dismissal: %v", got)
	}
	h.mustDo(404, "POST", "/v1/reports/leavers/"+partyBob+"/dismiss", bootstrap, nil)
}

func TestLeaverReportIsForAdministrators(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	h.leave("evt_1", partyAlice, "user:alice")
	writer := h.newToken("personal", "user:carol", []string{PermWrite})
	h.mustDo(403, "GET", "/v1/reports/leavers", writer, nil)
	h.mustDo(403, "POST", "/v1/reports/leavers/"+partyAlice+"/dismiss", writer, nil)
	h.mustDo(401, "GET", "/v1/reports/leavers", "", nil)
	scoped := h.newToken("personal", "user:dan", []string{PermAdmin}, "ACME")
	got := h.leavers(scoped)
	if len(got) != 1 || got[0]["open"] != float64(1) {
		t.Fatalf("a scoped administrator sees their projects only: %v", got)
	}
	h.mustDo(403, "POST", "/v1/reports/leavers/"+partyAlice+"/dismiss", scoped, nil)

	b := newUIBrowser(t, h)
	b.mustLogin(writer)
	if r := b.do("GET", "/ui/team/leavers", nil); r.Code != 403 {
		t.Fatalf("writer page: %d", r.Code)
	}
	if r := b.do("GET", "/ui/team/workload", nil); strings.Contains(r.Body, "/ui/team/leavers") {
		t.Fatal("a writer is offered the page")
	}
	if r := b.post("/ui/team/workload", "/ui/team/leavers/dismiss", url.Values{"party_id": {partyAlice}}); r.Code != 403 {
		t.Fatalf("writer dismiss: %d", r.Code)
	}
}

func TestLeaverPage(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	h.leave("evt_1", partyAlice, "user:alice")
	boss := h.newToken("personal", "user:boss", []string{PermAdmin})
	b := newUIBrowser(t, h)
	b.mustLogin(boss)
	if r := b.do("GET", "/ui/team/workload", nil); !strings.Contains(r.Body, `href="/ui/team/leavers"`) {
		t.Fatal("no tab")
	}
	r := b.do("GET", "/ui/team/leavers", nil)
	if r.Code != 200 || !strings.Contains(r.Body, "Open here") || strings.Contains(r.Body, "Bob&#39;s") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if p := a11yProblems(r.Body); len(p) != 0 {
		t.Errorf("accessibility: %v", p)
	}
	if h := liveHazards(r.Body); len(h) != 0 {
		t.Errorf("hazards: %v", h)
	}
	if r := b.do("POST", "/ui/team/leavers/dismiss", url.Values{"party_id": {partyAlice}}); r.Code != 403 {
		t.Fatalf("no CSRF token: %d", r.Code)
	}
	if r := b.post("/ui/team/leavers", "/ui/team/leavers/dismiss", url.Values{"party_id": {partyAlice}}); r.Code != 303 {
		t.Fatalf("dismiss: %d %s", r.Code, r.Body)
	}
	if r := b.do("GET", "/ui/team/leavers", nil); strings.Contains(r.Body, "Open here") {
		t.Fatal("still listed")
	}
}

func TestLeaverRecordsRespectErasureAndRetention(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	erased := func(id, party string) {
		if code := h.deliver(leaverSecret, id, eventErased, "people", map[string]any{"party_id": party, "erased_on": "2026-11-25"}); code != 204 {
			t.Fatalf("erasure: %d", code)
		}
	}
	// Erased in the directory: forgotten here, also against a late offboarding.
	h.leave("evt_1", partyAlice, "user:alice")
	erased("evt_2", partyAlice)
	erased("evt_2", partyAlice)
	h.leave("evt_3", partyAlice, "user:alice")
	if got, rows := h.leavers(bootstrap), h.leaverRows(); len(got) != 0 || rows != partyAlice+"||" {
		t.Fatalf("%v %q", got, rows)
	}
	// Erased in the tracker: the hash of the identifier goes with the identifier.
	h.leave("evt_4", partyBob, "user:bob")
	h.mustDo(200, "POST", "/v1/people/erase", bootstrap, map[string]any{"subject": "user:bob"})
	if rows := h.leaverRows(); rows != partyAlice+"|| "+partyBob+"||" {
		t.Fatalf("%q", rows)
	}
	h.clk.Advance(1826 * 24 * time.Hour)
	if _, err := h.app.Purge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows := h.leaverRows(); rows != "" {
		t.Fatalf("kept past retention: %q", rows)
	}
}

// A restored database may hold a leaver's record and the identifier nowhere else: the replay of
// the erasure still finds it.
func TestReplayedErasureFindsALeaverRecordOnItsOwn(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	h.leave("evt_1", partyAlice, "user:alice")
	st := h.app.Store()
	for _, q := range []string{`DELETE FROM issues`, `DELETE FROM outbox`, `DELETE FROM idempotency`} {
		if _, err := st.db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if id, err := st.identityOf(context.Background(), erasureSubject("user:alice")); err != nil || id != "" {
		t.Fatalf("the identifier is still somewhere else: %q %v", id, err)
	}
	for i := 0; i < 2; i++ { // replaying again changes nothing more
		res, err := st.PurgeSubject(context.Background(), erasureSubject("user:alice"), ClassPerson, h.clk.Now())
		if err != nil || (i == 0) != (res != nil) {
			t.Fatalf("replay %d: %+v %v", i, res, err)
		}
		if rows := h.leaverRows(); rows != partyAlice+"||" {
			t.Fatalf("replay %d: %q", i, rows)
		}
	}
	var hashes int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM leavers WHERE subject_ref <> '' OR erase_ref <> ''`).Scan(&hashes); err != nil || hashes != 0 {
		t.Fatalf("%d records still hold a hash: %v", hashes, err)
	}
}

// An account the tracker holds nothing of is not recorded at all.
func TestAnAccountUnknownToTheTrackerIsNotRecorded(t *testing.T) {
	h := leaverHarness(t)
	h.seedLeaver()
	h.leave("evt_1", partyAlice, "user:never-here")
	if rows := h.leaverRows(); rows != "" {
		t.Fatalf("%q", rows)
	}
}

// Without can-core or its secret there is no way to hear who left: no endpoint, no tab, an empty list.
func TestLeaversDegradeWithoutThePeopleConnection(t *testing.T) {
	standalone := newHarness(t, nil)
	noSecret, _ := canHarness(t)
	for name, h := range map[string]*harness{"standalone": standalone, "no secret": noSecret} {
		if r := h.do("POST", "/v1/can/events", "", "{}"); r.Code == 204 || r.Code == 200 {
			t.Errorf("%s: events accepted: %d", name, r.Code)
		}
		if got := h.leavers(bootstrap); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
		b := newUIBrowser(t, h)
		b.mustLogin(h.newToken("personal", "user:boss", []string{PermAdmin}))
		if r := b.do("GET", "/ui/team/workload", nil); strings.Contains(r.Body, "/ui/team/leavers") {
			t.Errorf("%s: tab offered", name)
		}
		if r := b.do("GET", "/ui/team/leavers", nil); r.Code != 200 || !strings.Contains(r.Body, "does not hear from a people directory") {
			t.Errorf("%s: %d", name, r.Code)
		}
	}
}
