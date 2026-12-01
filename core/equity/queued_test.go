package equity

// Grants and exercises through can-core's approvals inbox (specs/076-equity-approvals), against the
// fake can-core and a fake people directory. All names are fake.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modapproval"
	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
)

const (
	apHolder = "pers_0000000000000000000000d1"
	apHR     = "pers_0000000000000000000000d2"
	apDir1   = "pers_0000000000000000000000d3"
	apDir2   = "pers_0000000000000000000000d4"
	apFin    = "pers_0000000000000000000000d5"
	apTemp   = "pers_0000000000000000000000d6"
	apDir3   = "pers_0000000000000000000000d7"
	apOps    = "pers_0000000000000000000000d8"
)

const eventSecret = "webhook-secret-for-tests-0123456789"

type inboxEnv struct {
	*env
	dir  *fakeDir
	core *fakecore.Core
	hook string // the module's event endpoint

	hrA, dir1, dir2, finA, holderA Actor
	stk                            string
}

// newInboxEnv is a directory-mode service wired to can-core. director1 and director2 are the board,
// fin is finance, temp is a person with no equity permission (a delegate), the holder an employee.
func newInboxEnv(t *testing.T) *inboxEnv {
	t.Helper()
	dir := &fakeDir{subjects: map[string]string{
		"user:hr": apHR, "user:director1": apDir1, "user:director2": apDir2,
		"user:fin": apFin, "user:temp": apTemp, "user:holder": apHolder,
		"user:director3": apDir3, "user:ops": apOps,
	}}
	e := &inboxEnv{env: newEnv(t, func(o *Options) { o.Directory = dir }), dir: dir, core: fakecore.New(t, "equity")}
	if !e.s.UseCore(e.core.Client(t), slog.New(slog.NewTextHandler(io.Discard, nil))) {
		t.Fatal("not wired")
	}
	for _, x := range []string{"user:director1", "user:director2", "user:director3"} {
		e.core.Allow(x, permBoard, true)
		e.core.Allow(x, permApprove, true)
	}
	e.core.Allow("user:fin", permApprove, true)

	api := &API{Svc: e.s, Auth: &StaticTokens{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Can: &modclient.Receiver{Secret: eventSecret, Handle: e.s.CanEventHandler()}}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	e.hook = srv.URL + "/v1/can/events"

	actor := func(sub, person string, roles ...string) Actor {
		return Actor{Subject: sub, Roles: roles, PersonID: person, CanCore: true, NeedPerson: true}
	}
	e.hrA = actor("user:hr", apHR, RoleHR)
	e.dir1 = actor("user:director1", apDir1, RoleBoard)
	e.dir2 = actor("user:director2", apDir2, RoleBoard)
	e.finA = actor("user:fin", apFin, RoleFinance)
	e.holderA = actor("user:holder", apHolder, RoleEmployee)

	e.ent = m(e.s.CreateEntity(e.ctx, e.dir1, EntityInput{Name: "Example Pty Ltd", Currency: "USD"}))
	e.class = m(e.s.CreateShareClass(e.ctx, e.dir1, e.ent.ID, ShareClassInput{Name: "Common", Kind: "common", ParMinor: 1, Currency: "USD", Authorised: q(10_000_000)}))
	e.plan = m(e.s.CreatePlan(e.ctx, e.dir1, e.ent.ID, PlanInput{Name: "Plan", ClassID: e.class.ID, Authorised: q(1_000_000), AdoptedOn: "2026-01-01"}))
	st := m(e.s.CreateStakeholder(e.ctx, e.hrA, e.ent.ID, StakeholderInput{Kind: "employee", PersonID: apHolder, Identity: Identity{Name: "Jane Holder"}}))
	m(e.s.VerifyPerson(e.ctx, e.dir1, st.ID))
	e.stk = st.ID
	return e
}

func (e *inboxEnv) sync() {
	e.t.Helper()
	e.must(e.s.SyncApprovals(e.ctx))
}

// submitted is a grant waiting for approval, and the request can-core holds for it.
func (e *inboxEnv) submitted() (string, fakecore.Approval) {
	e.t.Helper()
	id := e.draft(e.hrA, e.stk, q(4800))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	e.sync()
	return id, e.latest()
}

func (e *inboxEnv) latest() fakecore.Approval {
	e.t.Helper()
	all := e.core.Requests()
	if len(all) == 0 {
		e.t.Fatal("no approval request")
	}
	return all[len(all)-1]
}

// event is the signed decision as can-core publishes it.
func (e *inboxEnv) event(apr, outcome string, approvers, onBehalf []string) modclient.Event {
	e.t.Helper()
	ev, ok := e.core.DecideBy(apr, outcome, approvers...)
	if !ok {
		e.t.Fatalf("no approval %s", apr)
	}
	if onBehalf != nil {
		var d map[string]any
		e.must(json.Unmarshal(ev.Data, &d))
		d["on_behalf_of"] = onBehalf
		ev.Data, _ = json.Marshal(d)
	}
	ev.ID = newID("evt")
	return ev
}

func (e *inboxEnv) deliver(ev modclient.Event) int {
	e.t.Helper()
	code, err := fakecore.Deliver(context.Background(), e.hook, eventSecret, ev)
	e.must(err)
	return code
}

func (e *inboxEnv) decide(apr, outcome string, approvers, onBehalf []string) {
	e.t.Helper()
	if code := e.deliver(e.event(apr, outcome, approvers, onBehalf)); code != http.StatusNoContent {
		e.t.Fatalf("delivery = %d", code)
	}
}

func (e *inboxEnv) status(grant string) string {
	e.t.Helper()
	return m(e.s.loadGrant(e.ctx, e.s.db, grant)).Status
}

func (e *inboxEnv) exStatus(id string) string {
	e.t.Helper()
	return m(e.s.loadExercise(e.ctx, e.s.db, id)).Status
}

func (e *inboxEnv) inbox(kind, id string) InboxState {
	e.t.Helper()
	return m(e.s.InboxState(e.ctx, kind, id))
}

func TestInboxGrantNeedsTheVoteAndThenTheBoardStep(t *testing.T) {
	e := newInboxEnv(t)
	id := e.draft(e.hrA, e.stk, q(4800))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	// queued, not yet sent: nothing approves it
	_, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve before the request was sent")
	e.sync()
	a := e.latest()
	if a.Type != "grant" || a.Requester != "user:hr" || !slices.Contains(a.Exclude, "user:hr") || a.Amount != 0 ||
		string(a.Payload) != `{"module_path":"/company/grants/`+id+`"}` || a.Title != "Option grant "+id {
		t.Fatalf("request = %+v %s", a, a.Payload)
	}
	_, err = e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve while open in the inbox")

	e.decide(a.ID, "approved", []string{"user:director1"}, nil)
	// the inbox's approval alone approves nothing: the board step here (with its sign-in check) does
	if got := e.status(id); got != GrantPending {
		t.Fatalf("status after the vote = %s", got)
	}
	if v := e.inbox(apGrant, id); !v.On || !v.MayApprove() {
		t.Fatalf("inbox state = %+v", v)
	}
	_, err = e.s.ApproveGrant(e.ctx, e.hrA, id)
	wantErr(t, err, ErrForbidden, "hr is not the board")
	g, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
	e.must(err)
	row := m(e.s.loadGrant(e.ctx, e.s.db, id))
	// the approver of record is whoever took the step here, as without the inbox; the voter is kept too
	if g.Status != GrantApproved || row.approvedBy != "user:director2" || !slices.Equal(row.inboxApprovers, []string{"user:director1"}) || g.ApprovalRef != a.ID {
		t.Fatalf("grant = %+v approved_by %q", g, row.approvedBy)
	}
	if n := e.count(`SELECT COUNT(*) FROM approval_queue`); n != 0 {
		t.Fatalf("rows left: %d", n)
	}
}

func TestInboxGrantVotersAreHeldToTheBoardRules(t *testing.T) {
	for name, c := range map[string]struct {
		approvers, onBehalf []string
	}{
		"no approver named":                   {nil, nil},
		"approver is not the board":           {[]string{"user:fin"}, nil},
		"delegate without equity.board":       {[]string{"user:temp"}, []string{"user:director1"}},
		"one of two is not the board":         {[]string{"user:director1", "user:temp"}, nil},
		"approver is the submitter":           {[]string{"user:hr"}, nil},
		"delegate voted for the submitter":    {[]string{"user:director1"}, []string{"user:hr"}},
		"delegate voted for the holder":       {[]string{"user:director1"}, []string{"user:holder"}},
		"approver is the holder":              {[]string{"user:holder"}, nil},
		"approver is not in the directory":    {[]string{"user:ghost"}, nil},
		"delegator is not in the directory":   {[]string{"user:director1"}, []string{"user:ghost"}},
		"approver is not a can-core account":  {[]string{"party:director1"}, nil},
		"delegator is the submitter, in caps": {[]string{"user:director1"}, []string{"user:HR"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newInboxEnv(t)
			e.dir.subjects["user:HR"] = apHR
			// the permission is not what refuses the people whose part in the record should
			for _, x := range []string{"user:hr", "user:holder", "user:ghost"} {
				e.core.Allow(x, permBoard, true)
			}
			id, a := e.submitted()
			e.decide(a.ID, "approved", c.approvers, c.onBehalf)
			v := e.inbox(apGrant, id)
			if v.Status != modapproval.Rejected || v.MayApprove() {
				t.Fatalf("inbox state = %+v", v)
			}
			_, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
			wantErr(t, err, ErrConflict, "approve after a vote that does not count")
			if e.status(id) != GrantPending {
				t.Fatal("grant moved")
			}
			// the board sends it back, and it can be asked again
			m(e.s.RejectGrant(e.ctx, e.dir2, id, "ask again"))
			m(e.s.SubmitGrant(e.ctx, e.hrA, id))
			e.sync()
			if b := e.latest(); b.ID == a.ID || b.Ref == a.Ref {
				t.Fatalf("not asked again: %+v", b)
			}
		})
	}
}

// The person pressing the button here is bound too, whatever the inbox said, and so are the voters
// against the record as it is at that moment.
func TestInboxGrantConfirmationStepKeepsSeparationAndRechecks(t *testing.T) {
	e := newInboxEnv(t)
	id, a := e.submitted()
	e.decide(a.ID, "approved", []string{"user:director1"}, nil)

	holderBoard := e.holderA
	holderBoard.Roles = []string{RoleBoard}
	_, err := e.s.ApproveGrant(e.ctx, holderBoard, id)
	wantErr(t, err, ErrSeparation, "the holder approves their own grant")
	submitter := e.hrA
	submitter.Roles = []string{RoleBoard}
	_, err = e.s.ApproveGrant(e.ctx, submitter, id)
	wantErr(t, err, ErrSeparation, "the submitter approves")
	unlinked := e.dir2
	unlinked.PersonID = ""
	_, err = e.s.ApproveGrant(e.ctx, unlinked, id)
	wantErr(t, err, ErrIdentityRequired, "a board account without a person")

	// the voter lost the board role since
	e.core.Allow("user:director1", permBoard, false)
	_, err = e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "the voter is no longer the board")
	e.core.Allow("user:director1", permBoard, true)

	e.core.SetDown(true)
	_, err = e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrApprovalsUnavailable, "can-core down")
	e.core.SetDown(false)
	if e.status(id) != GrantPending {
		t.Fatal("grant moved")
	}
	m(e.s.ApproveGrant(e.ctx, e.dir2, id))
}

func TestInboxStaleDecisionsAfterEdits(t *testing.T) {
	e := newInboxEnv(t)
	id, first := e.submitted()
	// sent back (while queued in the module only after the inbox turned it down), edited, resubmitted
	e.decide(first.ID, "rejected", nil, nil)
	if e.status(id) != GrantPending {
		t.Fatal("an inbox rejection must not change the grant: the event does not say who rejected")
	}
	m(e.s.RejectGrant(e.ctx, e.dir2, id, "too many"))
	qty := q(100)
	m(e.s.UpdateGrant(e.ctx, e.hrA, id, GrantPatch{Quantity: &qty}))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	// the old request's approval arrives late: before and after the new request was sent
	e.decide(first.ID, "approved", []string{"user:director1"}, nil)
	e.sync()
	second := e.latest()
	e.decide(first.ID, "approved", []string{"user:director1"}, nil)
	if v := e.inbox(apGrant, id); v.Status != modapproval.Pending {
		t.Fatalf("a stale decision counted: %+v", v)
	}
	_, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve on a stale decision")

	// a vote already cast is void once the holder record changes
	e.decide(second.ID, "approved", []string{"user:director1"}, nil)
	e.must(e.s.SetIdentity(e.ctx, e.hrA, e.stk, Identity{Name: "Somebody Else"}))
	m(e.s.VerifyPerson(e.ctx, e.dir1, e.stk))
	_, err = e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve a vote cast on the old holder record")
	e.sync()
	third := e.latest()
	if third.ID == second.ID || third.Requester != "user:hr" {
		t.Fatalf("not asked again: %+v", third)
	}
	// a decision whose answer was for another approval id does not count either
	ev := e.event(third.ID, "approved", []string{"user:director1"}, nil)
	var d map[string]any
	e.must(json.Unmarshal(ev.Data, &d))
	d["request_id"] = "apr_other"
	ev.Data, _ = json.Marshal(d)
	e.deliver(ev)
	if v := e.inbox(apGrant, id); v.Status != modapproval.Pending {
		t.Fatalf("another request's decision counted: %+v", v)
	}
	// cancelling the grant withdraws the request in can-core
	m(e.s.CancelGrant(e.ctx, e.hrA, id, ""))
	e.sync()
	if got := e.latest(); got.Status != "approved" && got.Status != "cancelled" {
		t.Fatalf("request left %s", got.Status)
	}
	if n := e.count(`SELECT COUNT(*) FROM approval_queue`); n != 0 {
		t.Fatalf("rows left: %d", n)
	}
}

func TestInboxFailsClosedWhenCanCoreOrTheDirectoryIsDown(t *testing.T) {
	e := newInboxEnv(t)
	e.core.SetDown(true)
	id := e.draft(e.hrA, e.stk, q(4800))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id)) // the submission is accepted
	if err := e.s.SyncApprovals(e.ctx); err == nil {
		t.Fatal("sync with can-core down")
	}
	_, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve while can-core is down")
	if v := e.inbox(apGrant, id); v.Status != modapproval.Queued || v.MayApprove() {
		t.Fatalf("state = %+v", v)
	}
	e.core.SetDown(false)
	e.sync()
	a := e.latest()
	ev := e.event(a.ID, "approved", []string{"user:director1"}, nil)

	e.core.SetDown(true) // the permission cannot be checked: can-core is told to deliver again
	if code := e.deliver(ev); code < 500 {
		t.Fatalf("delivery with the check down = %d", code)
	}
	e.core.SetDown(false)
	e.dir.down = true
	e.s.subjects.m = nil
	if code := e.deliver(ev); code < 500 {
		t.Fatalf("delivery with the directory down = %d", code)
	}
	e.dir.down = false
	if code := e.deliver(ev); code != http.StatusNoContent {
		t.Fatalf("redelivery = %d", code)
	}
	m(e.s.ApproveGrant(e.ctx, e.dir2, id))
}

func TestInboxRefusesUnsignedDecisions(t *testing.T) {
	e := newInboxEnv(t)
	id, a := e.submitted()
	ev := e.event(a.ID, "approved", []string{"user:director1"}, nil)
	code, err := fakecore.Deliver(context.Background(), e.hook, "another-secret-0123456789abcdef", ev)
	e.must(err)
	if code != http.StatusUnauthorized {
		t.Fatalf("unsigned delivery = %d", code)
	}
	ev.Source = "finance" // signed, but not can-core's
	e.deliver(ev)
	if v := e.inbox(apGrant, id); v.Status != modapproval.Pending {
		t.Fatalf("state = %+v", v)
	}
}

// exerciseRequest is an exercise the holder asked for on an active grant, and its request.
func (e *inboxEnv) exerciseRequest() (grant, ex string, a fakecore.Approval) {
	e.t.Helper()
	grant, ap := e.submitted()
	e.decide(ap.ID, "approved", []string{"user:director1"}, nil)
	m(e.s.ApproveGrant(e.ctx, e.dir2, grant))
	m(e.s.ActivateGrant(e.ctx, e.hrA, grant, ""))
	e.advance("2028-01-20")
	ex, _, err := e.s.RequestExercise(e.ctx, e.holderA, grant, q(10), "", nil)
	e.must(err)
	e.sync()
	return grant, ex, e.latest()
}

func TestInboxDecidesExercises(t *testing.T) {
	e := newInboxEnv(t)
	grant, ex, a := e.exerciseRequest()
	if a.Type != "exercise" || a.Requester != "user:holder" || string(a.Payload) != `{"module_path":"/company/exercises/`+ex+`"}` {
		t.Fatalf("request = %+v %s", a, a.Payload)
	}
	_, err := e.s.ApproveExercise(e.ctx, e.finA, ex)
	wantErr(t, err, ErrConflict, "approve before the vote")
	e.decide(a.ID, "approved", []string{"user:fin"}, nil)
	got := m(e.s.loadExercise(e.ctx, e.s.db, ex))
	if got.Status != ExApproved || got.approvedBy != "user:fin" || got.ApprovalRef != a.ID {
		t.Fatalf("exercise = %+v by %q", got.Exercise, got.approvedBy)
	}
	_ = grant

	for name, c := range map[string]struct{ approvers, onBehalf []string }{
		"no equity.approve":              {[]string{"user:temp"}, nil},
		"delegate without the role":      {[]string{"user:temp"}, []string{"user:fin"}},
		"the holder who asked":           {[]string{"user:holder"}, nil},
		"a delegate voting for them":     {[]string{"user:fin"}, []string{"user:holder"}},
		"nobody":                         {nil, nil},
		"somebody without a person (id)": {[]string{"user:ghost"}, nil},
	} {
		id, _, err := e.s.RequestExercise(e.ctx, e.holderA, grant, q(1), "", nil)
		e.must(err)
		e.sync()
		e.core.Allow("user:holder", permApprove, true)
		e.core.Allow("user:ghost", permApprove, true)
		e.decide(e.latest().ID, "approved", c.approvers, c.onBehalf)
		if got := e.exStatus(id); got != ExRequested {
			t.Fatalf("%s: %s", name, got)
		}
		_, err = e.s.ApproveExercise(e.ctx, e.finA, id)
		wantErr(t, err, ErrConflict, name+": approve after a vote that does not count")
		m(e.s.RejectExercise(e.ctx, e.finA, id))
	}
}

func TestInboxExerciseOutcomesThatApproveNothing(t *testing.T) {
	e := newInboxEnv(t)
	grant, first, a := e.exerciseRequest()
	for _, outcome := range []string{"rejected", "cancelled", "expired"} {
		id, apr := first, a.ID
		if outcome != "rejected" {
			var err error
			id, _, err = e.s.RequestExercise(e.ctx, e.holderA, grant, q(1), "", nil)
			e.must(err)
			e.sync()
			apr = e.latest().ID
		}
		e.decide(apr, outcome, nil, nil)
		if got := e.exStatus(id); got != ExRequested {
			t.Fatalf("%s: %s", outcome, got)
		}
		e.sync() // and it is not asked again by itself
		_, err := e.s.ApproveExercise(e.ctx, e.finA, id)
		wantErr(t, err, ErrConflict, outcome)
		m(e.s.RejectExercise(e.ctx, e.finA, id))
	}
	if n := len(e.core.Requests()); n != 4 { // the grant and three exercises
		t.Fatalf("requests = %d", n)
	}
	// a withdrawn exercise cancels its request, and a late approval changes nothing
	id, _, err := e.s.RequestExercise(e.ctx, e.holderA, grant, q(1), "", nil)
	e.must(err)
	e.sync()
	apr := e.latest().ID
	m(e.s.CancelExercise(e.ctx, e.holderA, id))
	e.sync()
	if got := e.latest().Status; got != "cancelled" {
		t.Fatalf("request left %s", got)
	}
	e.decide(apr, "approved", []string{"user:fin"}, nil)
	if got := e.exStatus(id); got != ExCancelled {
		t.Fatalf("status = %s", got)
	}
}

// An approval that cannot be applied (the holder is not confirmed any more) is kept, and the module's
// own step applies it, checking the voters again.
func TestInboxExerciseApprovalKeptWhenItCannotBeApplied(t *testing.T) {
	e := newInboxEnv(t)
	_, ex, a := e.exerciseRequest()
	_, err := e.s.db.Exec(`UPDATE stakeholders SET person_verified_by = NULL WHERE id = ?`, e.stk)
	e.must(err)
	e.decide(a.ID, "approved", []string{"user:fin"}, nil)
	if v := e.inbox(apExercise, ex); e.exStatus(ex) != ExRequested || !v.MayApprove() {
		t.Fatalf("state = %+v", v)
	}
	m(e.s.VerifyPerson(e.ctx, e.dir1, e.stk))
	e.core.SetDown(true)
	_, err = e.s.ApproveExercise(e.ctx, e.dir2, ex)
	wantErr(t, err, ErrApprovalsUnavailable, "can-core down")
	e.core.SetDown(false)
	m(e.s.ApproveExercise(e.ctx, e.dir2, ex))
	if got := m(e.s.loadExercise(e.ctx, e.s.db, ex)); got.Status != ExApproved || got.approvedBy != "user:director2" {
		t.Fatalf("exercise = %+v", got.Exercise)
	}
}

// Records already waiting when the inbox is switched on are asked, and a holder in the web UI sees
// where a grant stands.
func TestInboxQueuesRecordsThatWereAlreadyWaiting(t *testing.T) {
	e := newInboxEnv(t)
	pump, core := e.s.pump, e.s.core
	e.s.pump, e.s.core = nil, nil // before the upgrade
	id := e.draft(e.hrA, e.stk, q(100))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	e.s.pump, e.s.core = pump, core
	if n := len(e.core.Requests()); n != 0 {
		t.Fatalf("requests = %d", n)
	}
	e.sync()
	if a := e.latest(); a.Requester != "user:hr" || a.Type != "grant" {
		t.Fatalf("request = %+v", a)
	}
}

func TestInboxNeedsADirectory(t *testing.T) {
	e := newEnv(t).base()
	core := fakecore.New(t, "equity")
	if e.s.UseCore(core.Client(t), nil) {
		t.Fatal("wired without a directory: a voter could not be compared with the holder")
	}
	id := e.draft(e.hr, e.eveStk.ID, q(100))
	m(e.s.SubmitGrant(e.ctx, e.hr, id))
	e.must(e.s.SyncApprovals(e.ctx))
	m(e.s.ApproveGrant(e.ctx, e.board, id)) // standalone behaviour
	if len(core.Requests()) != 0 {
		t.Fatal("asked can-core")
	}
}

// The pages offer only what can work, and the web UI's approval keeps its confirmation step.
func TestInboxGrantPage(t *testing.T) {
	e := newInboxEnv(t)
	u := &uiEnv{env: e.env, st: &StaticTokens{}}
	u.ui = &UI{Svc: e.s, Auth: MultiAuth{u.st}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	u.ui.Now = func() time.Time { return e.clock }
	u.h = u.ui.Handler()
	id, a := e.submitted()
	c := u.login(t, e.dir2)
	approve := `action="/company/grants/` + id + `/approve"`
	reject := `action="/company/grants/` + id + `/reject"`
	body := c.get("/company/grants/"+id, 200)
	has(t, body, uiMessagesEN["inbox.pending"])
	has(t, body, reject) // turning down is this service's too, at any time
	lacks(t, body, approve)
	e.decide(a.ID, "approved", []string{"user:director1"}, nil)
	body = c.get("/company/grants/"+id, 200)
	has(t, body, uiMessagesEN["inbox.approved"], approve, reject)
	c.post("/company/grants/"+id+"/approve", 400) // no step-up, no approval
	if e.status(id) != GrantPending {
		t.Fatal("approved without confirmation")
	}
	c.confirm("/company/grants/"+id+"/approve", 200)
	if e.status(id) != GrantApproved {
		t.Fatal("not approved")
	}
	if !strings.Contains(c.get("/company/grants/"+id, 200), id) {
		t.Fatal("page")
	}
}

// Whoever approved a grant, in the inbox (also by delegating) or with the step here, cannot then
// record what changes its vesting: forfeiture, milestones, acceleration.
func TestInboxEveryApproverIsBarredFromRecordingVestingFacts(t *testing.T) {
	e := newInboxEnv(t)
	in := e.standardInput(e.stk, q(1000))
	in.Schedule = Schedule{Kind: "tranches", Tranches: []Tranche{{Label: "launch", BasisPoints: 10_000, Milestone: true}},
		Acceleration: []Acceleration{{Name: "sale", Type: "single", Triggers: []string{"change_of_control"}, PercentBP: 10_000}}}
	body, _ := json.Marshal(in)
	id, _, err := e.s.CreateGrant(e.ctx, e.hrA, e.plan.ID, in, "", body)
	e.must(err)
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	e.sync()
	// director1 votes for director2, director3 takes the step here
	e.decide(e.latest().ID, "approved", []string{"user:director1"}, []string{"user:director2"})
	person := map[string]string{"user:director1": apDir1, "user:director2": apDir2, "user:director3": apDir3, "user:ops": apOps}
	admin := func(sub string) Actor {
		return Actor{Subject: sub, Roles: []string{RoleBoard, RoleAdmin}, PersonID: person[sub], CanCore: true, NeedPerson: true}
	}
	m(e.s.ApproveGrant(e.ctx, admin("user:director3"), id))
	row := m(e.s.loadGrant(e.ctx, e.s.db, id))
	if row.approvedBy != "user:director3" || !slices.Equal(row.inboxApprovers, []string{"user:director1", "user:director2"}) {
		t.Fatalf("approved_by %q inbox %v", row.approvedBy, row.inboxApprovers)
	}
	m(e.s.ActivateGrant(e.ctx, e.hrA, id, ""))
	on := e.s.today()
	for sub := range map[string]bool{"user:director1": true, "user:director2": true, "user:director3": true} {
		who := admin(sub)
		_, err := e.s.TerminateGrant(e.ctx, who, id, on, true)
		wantErr(t, err, ErrSeparation, sub+" forfeits")
		wantErr(t, e.s.RecordMilestone(e.ctx, who, id, 0, on), ErrSeparation, sub+" records a milestone")
		wantErr(t, e.s.RecordAcceleration(e.ctx, who, id, "change_of_control", on), ErrSeparation, sub+" records acceleration")
	}
	ops := admin("user:ops")
	e.must(e.s.RecordMilestone(e.ctx, ops, id, 0, on))
	e.must(e.s.RecordAcceleration(e.ctx, ops, id, "change_of_control", on))
	m(e.s.TerminateGrant(e.ctx, ops, id, on, true))
}

// A holder whose account this service knows is not offered the decision, so the policy's fallback can
// take it.
func TestInboxExcludesTheHolderWhereKnown(t *testing.T) {
	e := newInboxEnv(t)
	// director1 is known from having confirmed a holder; now they are granted options themself
	own := m(e.s.CreateStakeholder(e.ctx, e.hrA, e.ent.ID, StakeholderInput{Kind: "founder", PersonID: apDir1, Identity: Identity{Name: "Dee Director"}}))
	m(e.s.VerifyPerson(e.ctx, e.dir2, own.ID))
	id := e.draft(e.hrA, own.ID, q(100))
	m(e.s.SubmitGrant(e.ctx, e.hrA, id))
	e.sync()
	if a := e.latest(); !slices.Contains(a.Exclude, "user:director1") || !slices.Contains(a.Exclude, "user:hr") || slices.Contains(a.Exclude, "user:director2") {
		t.Fatalf("exclude = %v", a.Exclude)
	}
	// an unknown holder is not excluded: their vote is refused, and the grant can be turned down here
	other, a := e.submitted()
	if slices.Contains(a.Exclude, "user:holder") {
		t.Fatalf("exclude = %v", a.Exclude)
	}
	m(e.s.RejectGrant(e.ctx, e.dir2, other, "nobody to decide")) // while open
	e.sync()
	if got := e.core.Requests(); got[len(got)-1].Status != "cancelled" {
		t.Fatalf("request left %s", got[len(got)-1].Status)
	}
}

// What the inbox turned down is not asked again because the holder record was edited.
func TestInboxRejectionSurvivesIdentityEdits(t *testing.T) {
	e := newInboxEnv(t)
	id, a := e.submitted()
	e.decide(a.ID, "rejected", nil, nil)
	e.must(e.s.SetIdentity(e.ctx, e.hrA, e.stk, Identity{Name: "Jane Holder-Smith"}))
	m(e.s.VerifyPerson(e.ctx, e.dir1, e.stk))
	e.sync()
	if n, v := len(e.core.Requests()), e.inbox(apGrant, id); n != 1 || v.Status != modapproval.Rejected {
		t.Fatalf("requests %d, state %+v", n, v)
	}
	_, err := e.s.ApproveGrant(e.ctx, e.dir2, id)
	wantErr(t, err, ErrConflict, "approve a turned down grant")
}

// With more than one voter, the one whose vote decided is the approver of record of an exercise.
func TestInboxExerciseApproverOfRecordIsTheLastVoter(t *testing.T) {
	e := newInboxEnv(t)
	_, ex, a := e.exerciseRequest()
	e.decide(a.ID, "approved", []string{"user:fin", "user:director1"}, nil)
	if got := m(e.s.loadExercise(e.ctx, e.s.db, ex)); got.approvedBy != "user:director1" {
		t.Fatalf("approved_by %q", got.approvedBy)
	}
}
