package people

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/worklink"
)

// fakeTracker behaves like the work module's two routes: one issue per reference, for good.
type fakeTracker struct {
	issues    map[string]worklink.Issue
	sent      []worklink.CreateRequest
	down      bool
	loseReply bool  // the issue is made and the answer does not arrive
	refuse    error // answer every create with this
	asked     int   // status questions
	onCreate  func()
	onStatus  func()
}

func newTracker() *fakeTracker { return &fakeTracker{issues: map[string]worklink.Issue{}} }

func (f *fakeTracker) Create(_ context.Context, in worklink.CreateRequest) (*worklink.CreateResponse, error) {
	f.sent = append(f.sent, in)
	if f.onCreate != nil {
		f.onCreate()
	}
	if f.down {
		return nil, worklink.ErrUnavailable
	}
	if f.refuse != nil {
		return nil, f.refuse
	}
	it, had := f.issues[in.Ref]
	if !had {
		it = worklink.Issue{Ref: in.Ref, Key: "TEAM-" + string(rune('1'+len(f.issues))), Status: "To do", Category: "todo", Priority: in.Priority, DueDate: in.DueDate}
		f.issues[in.Ref] = it
	}
	if f.loseReply {
		return nil, worklink.ErrUnavailable
	}
	return &worklink.CreateResponse{Issue: it, Created: !had}, nil
}

func (f *fakeTracker) Status(_ context.Context, refs []string) (map[string]worklink.Issue, error) {
	f.asked++
	if f.onStatus != nil {
		f.onStatus()
	}
	if f.down {
		return nil, worklink.ErrUnavailable
	}
	out := map[string]worklink.Issue{}
	for _, r := range refs {
		if it, ok := f.issues[r]; ok {
			out[r] = it
		}
	}
	return out, nil
}

func (f *fakeTracker) move(ref, status, category string) {
	it := f.issues[ref]
	it.Status, it.Category = status, category
	f.issues[ref] = it
}

type actionEnv struct {
	*env
	tr                    *fakeTracker
	boss, rep             *Person
	bossA, repA, othersA  Actor
	series, first, action string
}

const (
	secretShared  = "SHARED-NOTE-zebra"
	secretPrivate = "PRIVATE-NOTE-walrus"
	secretAgenda  = "AGENDA-okapi"
	secretAction  = "ACTION-TEXT-ibex ask about the diagnosis"
)

func newActionEnv(t *testing.T) *actionEnv {
	t.Helper()
	e := &actionEnv{env: newEnv(t), tr: newTracker()}
	e.s.work = e.tr
	e.boss, e.bossA = e.person("Boss", "", RoleEmployee, RoleManager)
	e.rep, e.repA = e.person("Rep", e.boss.ID, RoleEmployee)
	_, e.othersA = e.person("Other", e.boss.ID, RoleEmployee, RoleManager)
	ser, err := e.s.CreateSeries(e.ctx, e.bossA, e.rep.ID, "weekly")
	e.must(err)
	e.series = ser.ID
	m, err := e.s.ScheduleMeeting(e.ctx, e.bossA, ser.ID, e.clock.Add(24*time.Hour))
	e.must(err)
	e.first = m.ID
	e.must(e.s.SetNotes(e.ctx, e.repA, m.ID, secretShared, false))
	e.must(e.s.SetNotes(e.ctx, e.bossA, m.ID, secretPrivate, true))
	_, err = e.s.AddAgendaItem(e.ctx, e.repA, m.ID, secretAgenda)
	e.must(err)
	it, err := e.s.AddAction(e.ctx, e.bossA, m.ID, secretAction, e.rep.ID, "2026-04-01")
	e.must(err)
	e.action = it.ID
	return e
}

func (e *actionEnv) make(a Actor, title string) (*ActionItem, bool, error) {
	return e.s.CreateActionIssue(e.ctx, a, e.action, ActionIssueInput{Title: title})
}

func (e *actionEnv) meeting(a Actor, id string) *Meeting {
	e.t.Helper()
	m, err := e.s.GetMeeting(e.ctx, a, id)
	e.must(err)
	return m
}

func (e *actionEnv) next() string {
	e.t.Helper()
	m, err := e.s.ScheduleMeeting(e.ctx, e.bossA, e.series, e.clock.Add(8*24*time.Hour))
	e.must(err)
	return m.ID
}

func TestActionIssueAuthorisation(t *testing.T) {
	e := newActionEnv(t)
	_, strangerA := e.person("Stranger", "", RoleEmployee)
	readOnly := e.bossA
	readOnly.Restricted, readOnly.Perms = true, []string{"performance.read", "people.read"}
	for name, who := range map[string]Actor{
		"a colleague who manages others": e.othersA, "a stranger": strangerA, "the HR service account": e.hr,
		"a read-only token of the manager": readOnly,
	} {
		if _, _, err := e.make(who, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want not found", name, err)
		}
	}
	// Someone outside the 1:1 learns nothing about whether a tracker is connected either.
	e.s.work = nil
	if _, _, err := e.make(strangerA, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stranger, not connected: %v", err)
	}
	e.s.work = e.tr
	if len(e.tr.sent) != 0 {
		t.Fatalf("a refused caller reached the tracker: %+v", e.tr.sent)
	}
	// A manager who has been replaced loses it at once.
	other, _ := e.person("NewBoss", "", RoleEmployee, RoleManager)
	_, err := e.s.SetManager(e.ctx, e.hr, e.rep.ID, other.ID)
	e.must(err)
	if _, _, err := e.make(e.bossA, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("former manager: %v", err)
	}
	if len(e.tr.sent) != 0 {
		t.Fatal("the former manager reached the tracker")
	}
}

func TestActionIssueByEitherParticipant(t *testing.T) {
	for _, who := range []string{"manager", "report"} {
		e := newActionEnv(t)
		a := map[string]Actor{"manager": e.bossA, "report": e.repA}[who]
		it, created, err := e.make(a, "Write the handover")
		if err != nil || !created || it.WorkIssueID != "TEAM-1" || it.Work == nil || it.Work.State != WorkLinked || it.Work.Priority != "P2" {
			t.Fatalf("%s: %+v %v %v", who, it, created, err)
		}
		if got := e.tr.sent[0]; got.Assignee != "sso-rep" || got.DueDate != "2026-04-01" || got.Priority != "P2" {
			t.Fatalf("%s: sent %+v", who, got)
		}
	}
}

// The whole of what crosses to the tracker is asserted, byte for byte.
func TestActionIssueSendsNothingElseOfTheOneOnOne(t *testing.T) {
	e := newActionEnv(t)
	boss, due := e.boss.ID, ""
	it, _, err := e.s.CreateActionIssue(e.ctx, e.repA, e.action, ActionIssueInput{Title: "  Write the handover  ", AssigneeID: &boss, DueDate: &due, Priority: "P1"})
	e.must(err)
	b, err := json.Marshal(e.tr.sent)
	e.must(err)
	want := `[{"ref":"` + it.workRef + `","title":"Write the handover","assignee":"sso-boss","priority":"P1"}]`
	if string(b) != want {
		t.Fatalf("sent %s, want %s", b, want)
	}
	for _, secret := range []string{secretShared, secretPrivate, secretAgenda, "ACTION-TEXT", "diagnosis", e.first, e.series, e.action, e.boss.ID, e.rep.ID, "sso-rep"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("%q went to the tracker", secret)
		}
	}
	if !worklink.RefRe.MatchString(it.workRef) {
		t.Errorf("reference %q", it.workRef)
	}
	// The assignee and due date chosen for the issue are the action item's now.
	if it.AssigneeID != e.boss.ID || it.DueDate != "" {
		t.Errorf("item %+v", it)
	}
	// The reference is internal.
	out, err := json.Marshal(it)
	e.must(err)
	if strings.Contains(string(out), it.workRef) {
		t.Errorf("the reference is in the API answer: %s", out)
	}
}

func TestActionIssueTitleIsWrittenNotCopied(t *testing.T) {
	e := newActionEnv(t)
	for _, title := range []string{"", "   ", "two\nlines", strings.Repeat("x", 201)} {
		if _, _, err := e.make(e.bossA, title); err == nil {
			t.Errorf("title %q accepted", title)
		}
	}
	other := "pers_000000000000000000000000"
	for name, in := range map[string]ActionIssueInput{
		"P0":             {Title: "x", Priority: "P0"},
		"assignee":       {Title: "x", AssigneeID: &other},
		"bad due date":   {Title: "x", DueDate: &other},
		"unknown prio":   {Title: "x", Priority: "urgent"},
		"empty assignee": {Title: "x", AssigneeID: new(string)},
	} {
		var inv *InvalidError
		if _, _, err := e.s.CreateActionIssue(e.ctx, e.bossA, e.action, in); !errors.As(err, &inv) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(e.tr.sent) != 0 {
		t.Fatalf("an invalid request reached the tracker: %+v", e.tr.sent)
	}
}

func TestActionIssueRetriesMakeOneIssue(t *testing.T) {
	e := newActionEnv(t)
	e.tr.down = true
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
	e.tr.down, e.tr.loseReply = false, true
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatalf("lost reply: %v", err)
	}
	e.tr.loseReply = false
	it, created, err := e.make(e.repA, "Handover, said differently")
	e.must(err)
	if created || it.WorkIssueID != "TEAM-1" || len(e.tr.issues) != 1 {
		t.Fatalf("%+v created=%v issues=%d", it, created, len(e.tr.issues))
	}
	for _, req := range e.tr.sent {
		if req.Ref != e.tr.sent[0].Ref {
			t.Fatalf("references differ: %+v", e.tr.sent)
		}
	}
	// Once linked, a repeat does not call the tracker again.
	n := len(e.tr.sent)
	if _, created, err := e.make(e.bossA, "again"); err != nil || created || len(e.tr.sent) != n {
		t.Fatalf("repeat: %v %v %d", created, err, len(e.tr.sent))
	}
}

// A lost reply that nobody retries is found again by the status question.
func TestPendingActionIssueIsFoundByItsReference(t *testing.T) {
	e := newActionEnv(t)
	e.tr.loseReply = true
	_, _, err := e.make(e.bossA, "Handover")
	if !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatal(err)
	}
	m := e.meeting(e.repA, e.first)
	if a := m.Actions[0]; a.WorkIssueID != "TEAM-1" || a.Work.State != WorkLinked {
		t.Fatalf("%+v %+v", a, a.Work)
	}
}

func TestRefusedActionIssueCanBeTriedAgain(t *testing.T) {
	e := newActionEnv(t)
	e.tr.refuse = worklink.ErrNotConfigured
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "action_items_project") {
		t.Fatalf("%v", err)
	}
	m := e.meeting(e.bossA, e.first)
	if a := m.Actions[0]; a.Work != nil || a.WorkIssueID != "" {
		t.Fatalf("%+v %+v", a, a.Work)
	}
	e.tr.refuse = nil
	if _, created, err := e.make(e.bossA, "Handover"); err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
}

func TestActionIssueNeedsALinkedAccount(t *testing.T) {
	e := newActionEnv(t)
	_, err := e.s.db.Exec(`UPDATE people SET sso_subject = NULL WHERE id = ?`, e.rep.ID)
	e.must(err)
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "linked account") {
		t.Fatalf("%v", err)
	}
	if len(e.tr.sent) != 0 {
		t.Fatal("called without an assignee")
	}
}

// The tracker decides whether a linked action is done; unfinished ones carry into the next 1:1.
func TestUnfinishedActionIssuesCarryOver(t *testing.T) {
	e := newActionEnv(t)
	it, _, err := e.make(e.bossA, "Handover")
	e.must(err)
	second := e.next()
	m := e.meeting(e.repA, second)
	if len(m.FollowUps) != 1 || m.FollowUps[0].Work.Status != "To do" || !m.WorkTracker {
		t.Fatalf("%+v", m.FollowUps)
	}
	done := "done"
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("closing by hand beside the tracker: %v", err)
	}
	other := "ABC-9"
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &other); !errors.Is(err, ErrConflict) {
		t.Fatalf("relinking: %v", err)
	}
	e.tr.move(it.workRef, "In review", "in_progress")
	if m = e.meeting(e.repA, second); len(m.FollowUps) != 1 || m.FollowUps[0].Work.Status != "In review" {
		t.Fatalf("%+v", m.FollowUps)
	}
	e.tr.move(it.workRef, "Done", "done")
	if m = e.meeting(e.bossA, second); len(m.FollowUps) != 0 {
		t.Fatalf("a finished issue carried over: %+v", m.FollowUps)
	}
	// Reopened in the tracker: it is a follow-up again.
	e.tr.move(it.workRef, "To do", "todo")
	if m = e.meeting(e.bossA, second); len(m.FollowUps) != 1 || m.FollowUps[0].Status != "open" {
		t.Fatalf("%+v", m.FollowUps)
	}
	// Deleted in the tracker: it can be closed by hand.
	delete(e.tr.issues, it.workRef)
	if m = e.meeting(e.bossA, second); m.FollowUps[0].Work.State != WorkGone {
		t.Fatalf("%+v", m.FollowUps[0].Work)
	}
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); err != nil {
		t.Fatal(err)
	}
}

func TestActionIssuesWhileTheTrackerIsDownOrNotConnected(t *testing.T) {
	e := newActionEnv(t)
	it, _, err := e.make(e.bossA, "Handover")
	e.must(err)
	second := e.next()
	done := "done"

	e.tr.down = true
	m := e.meeting(e.repA, second)
	if len(m.FollowUps) != 1 || m.FollowUps[0].Work.State != WorkUnavailable || m.FollowUps[0].Work.Status != "" || m.FollowUps[0].WorkIssueID != it.WorkIssueID {
		t.Fatalf("%+v", m.FollowUps)
	}
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatalf("%v", err)
	}

	// The module is disabled: the 1:1 works as it did before, and the key stays.
	e.s.work = nil
	m = e.meeting(e.repA, second)
	if m.WorkTracker || m.FollowUps[0].Work.State != WorkDisconnected || m.SharedNotes != "" {
		t.Fatalf("%+v", m.FollowUps)
	}
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); err != nil {
		t.Fatal(err)
	}
	more, err := e.s.AddAction(e.ctx, e.bossA, e.first, "Another", e.rep.ID, "")
	e.must(err)
	_, _, err = e.s.CreateActionIssue(e.ctx, e.bossA, more.ID, ActionIssueInput{Title: "x"})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("%v", err)
	}
	for _, got := range e.meeting(e.bossA, e.first).Actions {
		if got.ID == more.ID && got.Work != nil {
			t.Fatalf("%+v", got.Work)
		}
	}
}

// A link typed in by hand is never asked about: it could name any issue in the tracker.
func TestHandTypedLinkIsNeverLookedUp(t *testing.T) {
	e := newActionEnv(t)
	key := "SECRET-7"
	_, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &key)
	e.must(err)
	e.tr.down = true // any call would show as unavailable
	if a := e.meeting(e.repA, e.first).Actions[0]; a.Work != nil || a.WorkIssueID != key {
		t.Fatalf("%+v %+v", a, a.Work)
	}
	e.tr.down = false
	if _, _, err := e.make(e.bossA, "x"); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v", err)
	}
}

func TestErasureRemovesTheLinkToAnIssue(t *testing.T) {
	e := newActionEnv(t)
	_, _, err := e.make(e.bossA, "Handover")
	e.must(err)
	e.must(e.s.PurgeSubject(e.ctx, e.rep.ID, ClassOneOnOne))
	var n int
	e.must(e.s.db.QueryRow(`SELECT COUNT(*) FROM action_items`).Scan(&n))
	if n != 0 {
		t.Fatalf("%d action items left", n)
	}
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after erasure: %v", err)
	}
	if len(e.tr.sent) != 1 {
		t.Fatalf("called again after erasure: %+v", e.tr.sent)
	}
}

func TestActionIssueUI(t *testing.T) {
	u := newUIEnv(t)
	tr := newTracker()
	u.s.work = tr
	boss, bossA := u.person("Boss", "", RoleEmployee, RoleManager)
	rep, repA := u.person("Rep", boss.ID, RoleEmployee)
	_, strangerA := u.person("Stranger", "", RoleEmployee)
	ser, err := u.s.CreateSeries(u.ctx, bossA, rep.ID, "weekly")
	u.must(err)
	m, err := u.s.ScheduleMeeting(u.ctx, bossA, ser.ID, u.clock.Add(time.Hour))
	u.must(err)
	it, err := u.s.AddAction(u.ctx, bossA, m.ID, secretAction, rep.ID, "2026-04-01")
	u.must(err)

	c := u.login(t, repA)
	page := c.do(http.MethodGet, "/meetings/"+m.ID, nil).Body.String()
	for _, want := range []string{`action="/actions/` + it.ID + `/work-issue"`, "Everyone who can see the work tracker can read this"} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q", want)
		}
	}
	if strings.Contains(page, `name="title" required maxlength="200" aria-describedby="wi-hint-`+it.ID+`" value=`) {
		t.Error("the title is prefilled")
	}
	form := url.Values{"title": {"Handover"}, "assignee_id": {rep.ID}, "due_date": {"2026-04-01"}, "priority": {"P2"}}
	noCSRF := url.Values{"title": {"Handover"}}
	if w := c.do(http.MethodPost, "/actions/"+it.ID+"/work-issue", noCSRF); w.Code != http.StatusForbidden || len(tr.sent) != 0 {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
	s := u.login(t, strangerA)
	if w := s.post("/actions/"+it.ID+"/work-issue", maps.Clone(form)); w.Code != http.StatusNotFound || len(tr.sent) != 0 {
		t.Fatalf("stranger: %d", w.Code)
	}
	tr.down = true
	if w := c.post("/actions/"+it.ID+"/work-issue", form); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "safe to try again") {
		t.Fatalf("down: %d %s", w.Code, w.Body)
	}
	tr.down = false
	if w := c.post("/actions/"+it.ID+"/work-issue", form); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	page = c.do(http.MethodGet, "/meetings/"+m.ID, nil).Body.String()
	issues := maps.Clone(tr.issues)
	clear(tr.issues) // the tracker no longer has it
	if gone := c.do(http.MethodGet, "/meetings/"+m.ID, nil).Body.String(); strings.Contains(gone, "TEAM-1") || !strings.Contains(gone, `action="/actions/`+it.ID+`/unlink"`) {
		t.Fatalf("gone page:\n%s", gone)
	}
	maps.Copy(tr.issues, issues)
	if !strings.Contains(page, "Work issue TEAM-1: To do, P2") || strings.Contains(page, "/work-issue\"") || strings.Contains(page, "/actions/"+it.ID+"/status") {
		t.Fatalf("linked page:\n%s", page)
	}
	u.s.work = nil
	page = c.do(http.MethodGet, "/meetings/"+m.ID, nil).Body.String()
	if !strings.Contains(page, "the work tracker is not connected") || strings.Contains(page, "Create a work issue") || !strings.Contains(page, "/actions/"+it.ID+"/status") {
		t.Fatalf("disconnected page:\n%s", page)
	}
}

func TestWorkTrackerConfig(t *testing.T) {
	for cfg, ok := range map[string]bool{
		"": true,
		"work: {url: 'https://work.example.com'}":                                               true,
		"work: {url: 'http://localhost:8080'}":                                                  true,
		"work: {url: 'http://work.mod-work.svc.cluster.local:8080', allow_insecure_http: true}": true,
		"work: {url: 'http://work.mod-work.svc.cluster.local:8080'}":                            false,
		"work: {url: 'https://a:b@work.example.com'}":                                           false,
		"work: {url: 'ftp://work'}":                                                             false,
	} {
		if _, err := ParseConfig([]byte("keyring_file: /k\n" + cfg)); (err == nil) != ok {
			t.Errorf("%q: %v", cfg, err)
		}
	}
}

// A link typed over an unconfirmed request sets the reference aside; clearing it does not lead to
// a second issue.
func TestTypedLinkOverAPendingRequestKeepsItsReference(t *testing.T) {
	e := newActionEnv(t)
	e.tr.loseReply = true
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatal(err)
	}
	e.tr.loseReply = false
	for _, key := range []string{"ABC-1", "ABC-2", ""} {
		if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &key); err != nil {
			t.Fatal(key, err)
		}
	}
	it, created, err := e.make(e.bossA, "Handover")
	e.must(err)
	if created || it.WorkIssueID != "TEAM-1" || len(e.tr.issues) != 1 {
		t.Fatalf("%+v created=%v issues=%d", it, created, len(e.tr.issues))
	}
}

func TestTypedLinkWhileAnIssueIsBeingMade(t *testing.T) {
	e := newActionEnv(t)
	key := "ABC-1"
	e.tr.onCreate = func() {
		if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &key); err != nil {
			t.Error(err)
		}
	}
	if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "TEAM-1") {
		t.Fatalf("%v", err)
	}
	e.tr.onCreate = nil
	none := ""
	_, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &none)
	e.must(err)
	if a := e.meeting(e.repA, e.first).Actions[0]; a.WorkIssueID != "TEAM-1" || a.Work.State != WorkLinked {
		t.Fatalf("the issue was orphaned: %+v %+v", a, a.Work)
	}
}

// A create that finishes between UpdateAction reading the item and writing it is not written over.
func TestTypedLinkDoesNotOverwriteAnIssueJustMade(t *testing.T) {
	e := newActionEnv(t)
	e.s.actionHook = func() {
		e.s.actionHook = nil
		_, _, err := e.make(e.bossA, "Handover")
		e.must(err)
	}
	key := "ABC-1"
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &key); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v", err)
	}
	if a := e.meeting(e.repA, e.first).Actions[0]; a.WorkIssueID != "TEAM-1" || a.Work.State != WorkLinked {
		t.Fatalf("%+v %+v", a, a.Work)
	}
}

// The item records what the issue was made with, even when the answer was lost.
func TestLostReplyKeepsTheAssigneeAndDueDateOfTheIssue(t *testing.T) {
	for _, found := range []string{"page view", "retry"} {
		e := newActionEnv(t)
		e.tr.loseReply = true
		boss, due := e.boss.ID, "2026-05-02"
		_, _, err := e.s.CreateActionIssue(e.ctx, e.bossA, e.action, ActionIssueInput{Title: "Handover", AssigneeID: &boss, DueDate: &due})
		if !errors.Is(err, worklink.ErrUnavailable) {
			t.Fatal(err)
		}
		e.tr.loseReply = false
		var it ActionItem
		if found == "retry" {
			got, created, err := e.make(e.repA, "Handover") // asks for the item's own values
			e.must(err)
			if created {
				t.Fatal("made twice")
			}
			it = *got
		} else {
			it = e.meeting(e.repA, e.first).Actions[0]
		}
		if it.AssigneeID != boss || it.DueDate != due {
			t.Fatalf("%s: %+v", found, it)
		}
		if a := e.meeting(e.repA, e.first).Actions[0]; a.AssigneeID != boss || a.DueDate != due {
			t.Fatalf("%s, stored: %+v", found, a)
		}
	}
}

func TestReportCannotAssignAReplacedManager(t *testing.T) {
	e := newActionEnv(t)
	other, _ := e.person("NewBoss", "", RoleEmployee, RoleManager)
	_, err := e.s.SetManager(e.ctx, e.hr, e.rep.ID, other.ID)
	e.must(err)
	boss := e.boss.ID
	_, _, err = e.s.CreateActionIssue(e.ctx, e.repA, e.action, ActionIssueInput{Title: "x", AssigneeID: &boss})
	if !errors.Is(err, ErrConflict) || len(e.tr.sent) != 0 {
		t.Fatalf("%v, sent %+v", err, e.tr.sent)
	}
}

// After the tracker was restored from a backup the stored key may name another issue: it is not
// shown, and the link can be removed and a new issue made.
func TestGoneActionIssueHidesItsKeyAndCanBeUnlinked(t *testing.T) {
	e := newActionEnv(t)
	first, _, err := e.make(e.bossA, "Handover")
	e.must(err)
	none := ""
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &none); !errors.Is(err, ErrConflict) {
		t.Fatalf("unlinking an issue that exists: %v", err)
	}
	e.tr.down = true
	if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, nil, &none); !errors.Is(err, worklink.ErrUnavailable) {
		t.Fatalf("unlinking unasked: %v", err)
	}
	e.tr.down = false
	delete(e.tr.issues, first.workRef)
	if a := e.meeting(e.repA, e.first).Actions[0]; a.Work.State != WorkGone || a.WorkIssueID != "" {
		t.Fatalf("%+v %+v", a, a.Work)
	}
	done := "done"
	if it, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); err != nil || it.WorkIssueID != "" {
		t.Fatalf("%+v %v", it, err)
	}
	open := "open"
	it, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &open, &none)
	e.must(err)
	if it.WorkIssueID != "" || it.workRef != "" {
		t.Fatalf("%+v", it)
	}
	again, created, err := e.make(e.bossA, "Handover")
	e.must(err)
	if !created || again.workRef == first.workRef {
		t.Fatalf("%+v %v", again, created)
	}
}

// A definite refusal is not "unconfirmed", and does not stop closing by hand while the tracker is
// away.
func TestRefusedActionIssueDoesNotBlockClosingByHand(t *testing.T) {
	for _, refusal := range []error{worklink.ErrNotConfigured, worklink.ErrProject, worklink.ErrRejected} {
		e := newActionEnv(t)
		e.tr.refuse = refusal
		if _, _, err := e.make(e.bossA, "Handover"); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		e.tr.down = true
		if a := e.meeting(e.repA, e.first).Actions[0]; a.Work != nil {
			t.Fatalf("%v: %+v", refusal, a.Work)
		}
		done := "done"
		if _, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &done, nil); err != nil {
			t.Fatalf("%v: %v", refusal, err)
		}
		// Asking again that goes unanswered is unconfirmed once more.
		open := "open"
		_, err := e.s.UpdateAction(e.ctx, e.repA, e.action, &open, nil)
		e.must(err)
		e.tr.down, e.tr.refuse, e.tr.loseReply = false, nil, true
		_, _, _ = e.make(e.bossA, "Handover")
		e.tr.down = true
		if a := e.meeting(e.repA, e.first).Actions[0]; a.Work == nil || a.Work.State != WorkUnavailable {
			t.Fatalf("%v: %+v", refusal, a.Work)
		}
	}
}

// One person cannot use up the module's allowance at the tracker.
func TestOnePersonCannotUseUpTheTrackerAllowance(t *testing.T) {
	e := newActionEnv(t)
	_, _, err := e.make(e.bossA, "Handover")
	e.must(err)
	for range 3 * trackerReadBurst {
		e.meeting(e.bossA, e.first)
	}
	if e.tr.asked > trackerReadBurst {
		t.Fatalf("%d questions", e.tr.asked)
	}
	if a := e.meeting(e.repA, e.first).Actions[0]; a.Work.State != WorkLinked {
		t.Fatalf("the other participant is starved: %+v", a.Work)
	}
	e.tr.refuse = worklink.ErrRejected
	more, err := e.s.AddAction(e.ctx, e.bossA, e.first, "Another", e.rep.ID, "")
	e.must(err)
	for range 3 * trackerCreateBurst {
		_, _, _ = e.s.CreateActionIssue(e.ctx, e.repA, more.ID, ActionIssueInput{Title: "x"})
	}
	if n := len(e.tr.sent) - 1; n > trackerCreateBurst {
		t.Fatalf("%d creates", n)
	}
}
