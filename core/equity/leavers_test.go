package equity

// The equity of people who leave (specs/080-equity-leavers). All names and ids are fake. Events are
// given to the same handler the signed webhook calls.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
)

// leaverEnv has two active grants: eve's 4800 over 48 months with a 12 month cliff from
// 2026-01-15 (100 a month, 90 days to exercise), approved in March 2026, and one of 10 for the
// founder. The clock is then at on.
type leaverEnv struct {
	*env
	grant string
	n     int
}

func newLeaverEnv(t *testing.T, on string, opts ...optFn) *leaverEnv {
	t.Helper()
	e := &leaverEnv{env: newEnv(t, opts...)}
	e.base()
	e.grant = e.active(e.eveStk.ID, q(4800))
	e.advance(on)
	return e
}

// event delivers a people event to the handler. Every call is a new event unless the returned
// event is delivered again with again.
func (e *leaverEnv) event(typ string, data map[string]any) modclient.Event {
	e.t.Helper()
	e.n++
	b, err := json.Marshal(data)
	e.must(err)
	ev := modclient.Event{ID: fmt.Sprintf("evt_%024d", e.n), Type: typ, Time: e.clock.Add(time.Duration(e.n) * time.Second), Source: "people", Data: b}
	e.again(ev)
	return ev
}

func (e *leaverEnv) again(ev modclient.Event) {
	e.t.Helper()
	e.must(e.s.CanEventHandler()(e.ctx, ev))
}

func (e *leaverEnv) status(from, to, on string) modclient.Event {
	e.t.Helper()
	return e.event(evStatusChanged, map[string]any{"party_id": personEve, "kind": "employee", "from": from, "to": to, "effective_date": on})
}

func (e *leaverEnv) offboarded(on string) modclient.Event {
	e.t.Helper()
	return e.event(evOffboarded, map[string]any{"party_id": personEve, "kind": "employee", "effective_date": on})
}

func (e *leaverEnv) look(on string) Leaver {
	e.t.Helper()
	return *m(e.s.Leaver(e.ctx, e.hr2, personEve, on))
}

func (e *leaverEnv) listed() []Leaver {
	e.t.Helper()
	return m(e.s.Leavers(e.ctx, e.hr2, false)).Items
}

// rev is the grant's revision as it is now.
func (e *leaverEnv) rev(grant string) string {
	e.t.Helper()
	return m(grantRevision(e.ctx, e.s.db, m(e.s.loadGrant(e.ctx, e.s.db, grant))))
}

// records is every row an event must never touch.
func (e *leaverEnv) records() string {
	e.t.Helper()
	var out strings.Builder
	for _, table := range []string{"grants", "exercises", "grant_milestones", "grant_accel_events", "ledger", "stakeholders", "outbox", "approval_queue"} {
		rows, err := e.s.db.Query(`SELECT * FROM ` + table + ` ORDER BY 1`)
		e.must(err)
		cols, err := rows.Columns()
		e.must(err)
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			e.must(rows.Scan(ptrs...))
			fmt.Fprintln(&out, table, vals)
		}
		e.must(errors.Join(rows.Err(), rows.Close()))
	}
	return out.String()
}

func TestLeaverEventsChangeNothingButTheList(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	m(e.s.ApplyDue(e.ctx))
	before := e.records()
	e.status("active", "offboarding", "2027-02-01")
	e.status("offboarding", "former", "2027-02-15")
	e.offboarded("2027-02-15")
	e.status("offboarding", "active", "2027-02-16") // published late: former is final
	e.status("former", "active", "2027-02-18")
	e.event(evPersonErased, map[string]any{"party_id": personEve, "erased_on": "2027-02-19"})
	if got := e.records(); got != before {
		t.Fatalf("an event changed the records:\n%s\nwas:\n%s", got, before)
	}
	// nor does reading, dismissing or the periodic sweep
	l := e.look("2027-02-15")
	e.must(e.s.DismissLeaver(e.ctx, e.hr2, personEve, l.Revision, false))
	m(e.s.ApplyDue(e.ctx))
	if got := e.records(); got != before {
		t.Fatalf("looking changed the records:\n%s", got)
	}
}

func TestLeaverFiguresAtTheBoundaries(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	e.offboarded("2027-02-15")
	for _, tc := range []struct {
		on, action, by          string
		vested, lapsing, forego Qty
		warn                    string
	}{
		{"2027-01-14", LeaverTerminate, "", 0, q(4800), q(4800), ""},                 // the day before the cliff
		{"2027-01-15", LeaverTerminate, "2027-04-15", q(1200), q(3600), q(4800), ""}, // the cliff
		{"2027-02-14", LeaverTerminate, "2027-05-15", q(1200), q(3600), q(4800), ""}, // the day before an instalment
		{"2027-02-15", LeaverTerminate, "2027-05-16", q(1300), q(3500), q(4800), ""}, // the instalment
		{"2026-11-22", LeaverTerminate, "", 0, q(4800), q(4800), ""},                 // 90 days back
		{"2026-11-21", LeaverCorrect, "", 0, q(4800), q(4800), ""},                   // 91 days back
		{"2026-01-14", LeaverCancel, "", 0, q(4800), q(4800), WarnBeforeVestStart},   // before vesting starts
		{"2027-03-15", LeaverTerminate, "2027-06-13", q(1400), q(3400), q(4800), WarnFutureDate},
	} {
		l := e.look(tc.on)
		if len(l.Grants) != 1 {
			t.Fatalf("%s: %d grants", tc.on, len(l.Grants))
		}
		g := l.Grants[0]
		if g.Action != tc.action || g.Vested != tc.vested || g.Lapsing != tc.lapsing || g.ExerciseBy != tc.by || g.VestedOpen != tc.vested || g.ForCauseForfeits != tc.forego {
			t.Errorf("%s: action %s vested %s lapsing %s by %q open %s forfeits %s", tc.on, g.Action, g.Vested, g.Lapsing, g.ExerciseBy, g.VestedOpen, g.ForCauseForfeits)
		}
		if tc.warn != "" && !slices.Contains(g.Warnings, tc.warn) {
			t.Errorf("%s: warnings %v lack %s", tc.on, g.Warnings, tc.warn)
		}
		if l.LeavingOn != "2027-02-15" {
			t.Errorf("asking about another date moved the directory's: %s", l.LeavingOn)
		}
	}
	// the directory's date is the default, and the figures agree with the recorded termination
	proposed := e.look("").Grants[0]
	if proposed.TerminationDate != "2027-02-15" || proposed.AsOf != "2027-02-20" {
		t.Fatalf("proposed as of %s", proposed.AsOf)
	}
	// an exercise in progress shows
	ex, _, err := e.s.RequestExercise(e.ctx, e.eve, e.grant, q(100), "", nil)
	e.must(err)
	g := e.look("2027-01-14").Grants[0]
	if g.Reserved != q(100) || !slices.Contains(g.Warnings, WarnPendingExercise) || !slices.Contains(g.Warnings, WarnExercisedUnvest) {
		t.Fatalf("reserved %s warnings %v (%s)", g.Reserved, g.Warnings, ex)
	}
	got := m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, e.look("").Revision, e.rev(e.grant)))
	if got.TerminationDate != "2027-02-15" || got.Status != GrantActive {
		t.Fatalf("grant = %+v", got)
	}
	v := m(e.s.Vesting(e.ctx, e.hr2, e.grant, "2027-02-20"))
	if v.Vested != proposed.Vested || v.Unvested != proposed.Lapsing || v.WindowEnd != proposed.ExerciseBy {
		t.Fatalf("recorded %s/%s/%s, proposed %s/%s/%s", v.Vested, v.Unvested, v.WindowEnd, proposed.Vested, proposed.Lapsing, proposed.ExerciseBy)
	}
	if n := len(e.listed()); n != 0 {
		t.Fatalf("still listed after the confirmation: %d", n)
	}
	rec := e.look("2027-01-01").Grants[0] // a recorded date is what the figures are for, whatever is asked
	if rec.Action != LeaverRecorded || rec.TerminationDate != "2027-02-15" || rec.Vested != q(1300) || rec.ForCauseForfeits != 0 {
		t.Fatalf("recorded = %+v", rec)
	}
}

func TestLeaverExerciseDeadlineStopsAtExpiryAndOtherStatuses(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	in := e.standardInput(e.eveStk.ID, q(48))
	in.ExpiryDate = "2027-03-01"
	body, _ := json.Marshal(in)
	short, _, err := e.s.CreateGrant(e.ctx, e.hr, e.plan.ID, in, "", body)
	e.must(err)
	m(e.s.SubmitGrant(e.ctx, e.hr, short))
	m(e.s.ApproveGrant(e.ctx, e.board, short))
	draft := e.draft(e.hr, e.eveStk.ID, q(7))
	e.offboarded("2027-02-15")
	by := map[string]LeaverGrant{}
	for _, g := range e.look("").Grants {
		by[g.GrantID] = g
	}
	if g := by[short]; g.Action != LeaverActivateOrCancel || g.ExerciseBy != "2027-03-01" || g.Vested != q(13) {
		t.Errorf("approved grant = %+v", g)
	}
	if g := by[draft]; g.Action != LeaverCancel || g.AsOf != "" || g.Vested != 0 {
		t.Errorf("draft = %+v", g)
	}
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, short, "2027-02-15", false, 1, e.rev(short)); !errors.Is(err, ErrConflict) {
		t.Errorf("terminating a grant that is not active = %v", err)
	}
}

func TestLeaverAuthorisationAndSeparationOfDuties(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	e.offboarded("2027-02-15")
	rev := e.look("").Revision
	denied := map[string]Actor{
		"employee": e.eve, "manager": e.max, "finance": e.fin, "board": e.board2,
		"can-core token with no person": {Subject: "user:x", Roles: []string{RoleHR}, CanCore: true},
	}
	for name, a := range denied {
		if _, err := e.s.Leavers(e.ctx, a, false); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s lists: %v", name, err)
		}
		if _, err := e.s.Leaver(e.ctx, a, personEve, ""); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, err := e.s.ConfirmLeaverTermination(e.ctx, a, personEve, e.grant, "2027-02-15", false, rev, e.rev(e.grant)); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s confirms: %v", name, err)
		}
		if err := e.s.DismissLeaver(e.ctx, a, personEve, rev, false); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s dismisses: %v", name, err)
		}
	}
	// hr created and submitted the grant, the board approved it: neither records its termination
	if g := m(e.s.Leaver(e.ctx, e.hr, personEve, "")).Grants[0]; !g.OtherPersonNeeded {
		t.Error("the grantor is not told that somebody else must confirm")
	}
	grantorAdmin := Actor{Subject: e.board.Subject, Roles: []string{RoleAdmin}}
	for name, a := range map[string]Actor{"creator": e.hr, "approver": grantorAdmin, "holder": {Subject: "sso-eve-hr", Roles: []string{RoleHR}, PersonID: personEve}} {
		if _, err := e.s.ConfirmLeaverTermination(e.ctx, a, personEve, e.grant, "2027-02-15", false, rev, e.rev(e.grant)); !errors.Is(err, ErrSeparation) {
			t.Errorf("%s confirms: %v", name, err)
		}
	}
	// whoever approved in the inbox, or had a delegate do so, is in the same chain
	_, err := e.s.db.Exec(`UPDATE grants SET inbox_approvers = '["hr-hana"]' WHERE id = ?`, e.grant)
	e.must(err)
	if !e.look("").Grants[0].OtherPersonNeeded {
		t.Error("an inbox approver is not told")
	}
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, rev, e.rev(e.grant)); !errors.Is(err, ErrSeparation) {
		t.Errorf("inbox approver confirms: %v", err)
	}
	self := Actor{Subject: "sso-eve-hr", Roles: []string{RoleHR}, PersonID: personEve}
	if err := e.s.DismissLeaver(e.ctx, self, personEve, rev, false); !errors.Is(err, ErrSeparation) {
		t.Errorf("dismissing oneself: %v", err)
	}
	// a grant of somebody else is not confirmed through this person's record
	other := e.active(e.founder.ID, q(10))
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.admin, personEve, other, "2027-02-15", false, rev, e.rev(other)); !errors.Is(err, ErrNotFound) {
		t.Errorf("another holder's grant: %v", err)
	}
	if m(e.s.loadGrant(e.ctx, e.s.db, e.grant)).TerminationDate != "" || m(e.s.loadGrant(e.ctx, e.s.db, other)).TerminationDate != "" {
		t.Fatal("a refused confirmation recorded something")
	}
	// reads fail closed without the audit trail
	e.s.audit = failingAuditor{}
	if _, err := e.s.Leavers(e.ctx, e.hr2, false); err == nil {
		t.Error("listed without an audit entry")
	}
	if _, err := e.s.Leaver(e.ctx, e.hr2, personEve, ""); err == nil {
		t.Error("read without an audit entry")
	}
}

func TestLeaverRedeliveryDismissalAndCorrection(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	off := e.status("active", "offboarding", "2027-02-01")
	l := e.look("")
	if l.State != LeaverLeaving || l.LeavingOn != "" || l.Grants[0].Action != LeaverEnterDate || l.Grants[0].AsOf != "" || l.Grants[0].TerminationDate != "" {
		t.Fatalf("offboarding = %+v", l)
	}
	done := e.offboarded("2027-02-15")
	left := e.look("")
	if left.State != LeaverLeft || left.LeavingOn != "2027-02-15" || left.Revision != l.Revision+1 {
		t.Fatalf("left = %+v", left)
	}
	e.must(e.s.DismissLeaver(e.ctx, e.hr2, personEve, left.Revision, false))
	if len(e.listed()) != 0 || len(m(e.s.Leavers(e.ctx, e.hr2, true)).Items) != 1 {
		t.Fatal("dismissal")
	}
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, left.Revision, e.rev(e.grant)); !errors.Is(err, ErrConflict) {
		t.Fatalf("confirming a dismissed leaver: %v", err)
	}
	// the same events again, and the second event about the same fact, change nothing
	e.again(off)
	e.again(done)
	e.status("offboarding", "former", "2027-02-15")
	if got := e.look(""); !got.Dismissed || got.Revision != left.Revision || got.State != LeaverLeft {
		t.Fatalf("after redelivery = %+v", got)
	}
	e.must(e.s.DismissLeaver(e.ctx, e.hr2, personEve, left.Revision, true))
	if len(e.listed()) != 1 {
		t.Fatal("reopen")
	}
	// a newer date puts a dismissed person back, and what was looked at before cannot be confirmed
	e.must(e.s.DismissLeaver(e.ctx, e.hr2, personEve, left.Revision, false))
	e.offboarded("2027-02-19")
	got := e.look("")
	if got.Dismissed || got.LeavingOn != "2027-02-19" || got.Revision != left.Revision+1 {
		t.Fatalf("corrected = %+v", got)
	}
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, left.Revision, e.rev(e.grant)); !errors.Is(err, ErrConflict) {
		t.Fatalf("confirming on a stale record: %v", err)
	}
	if err := e.s.DismissLeaver(e.ctx, e.hr2, personEve, left.Revision, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("dismissing a stale record: %v", err)
	}
	// the older date published late does not come back
	e.offboarded("2027-02-15")
	if got := e.look(""); got.LeavingOn != "2027-02-19" {
		t.Fatalf("an older event won: %+v", got)
	}
	// the person confirming may know better than the directory, and the difference stays visible
	m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-17", false, got.Revision, e.rev(e.grant)))
	if g := e.look("").Grants[0]; !slices.Contains(g.Warnings, WarnDateDiffers) {
		t.Fatalf("warnings = %v", g.Warnings)
	}
}

func TestLeaverCalledOffAndRehired(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	off := e.status("active", "offboarding", "2027-02-01")
	rev := e.look("").Revision
	e.status("offboarding", "active", "2027-02-05")
	e.again(off)
	if l := e.look("2027-02-15"); l.State != LeaverStayed || len(l.Grants) != 0 || len(e.listed()) != 0 {
		t.Fatalf("called off = %+v", l)
	}
	if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, rev+1, e.rev(e.grant)); !errors.Is(err, ErrConflict) {
		t.Fatalf("confirming after the call-off: %v", err)
	}
	// offboarding again, a termination recorded ahead, then called off: the record stays and is shown
	e.status("active", "offboarding", "2027-02-10")
	m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-03-31", false, e.look("").Revision, e.rev(e.grant)))
	e.status("offboarding", "active", "2027-02-18")
	items := e.listed()
	if len(items) != 1 || items[0].State != LeaverStayed || !slices.Contains(items[0].Grants[0].Warnings, WarnStayed) {
		t.Fatalf("listed = %+v", items)
	}
	if m(e.s.loadGrant(e.ctx, e.s.db, e.grant)).TerminationDate != "2027-03-31" {
		t.Fatal("the call-off changed the grant")
	}
	// cancelling the grant is the correction, and ends the item
	m(e.s.CancelGrant(e.ctx, e.hr2, e.grant, "offboarding called off"))
	if len(e.listed()) != 0 {
		t.Fatal("still listed after the grant was cancelled")
	}

	// a rehire says the person was former
	r := newLeaverEnv(t, "2027-02-20")
	r.offboarded("2027-02-15")
	r.status("former", "active", "2027-02-18")
	if l := r.look(""); l.State != LeaverStayed || l.LeavingOn != "" || len(r.listed()) != 0 {
		t.Fatalf("rehired = %+v", l)
	}
}

func TestLeaverErasedAndIgnoredEvents(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	ignored := []modclient.Event{
		{ID: "evt_a", Type: evOffboarded, Source: "work", Data: json.RawMessage(`{"party_id":"` + personEve + `","effective_date":"2027-02-15"}`)},
		{ID: "evt_b", Type: evOffboarded, Source: "people", Data: json.RawMessage(`{"party_id":"eve","effective_date":"2027-02-15"}`)},
		{ID: "evt_c", Type: evOffboarded, Source: "people", Data: json.RawMessage(`{"party_id":"` + personEve + `","effective_date":"soon"}`)},
		{ID: "evt_d", Type: evStatusChanged, Source: "people", Data: json.RawMessage(`{"party_id":"` + personEve + `","from":"onboarding","to":"active","effective_date":"2027-02-15"}`)},
		{ID: "", Type: evOffboarded, Source: "people", Data: json.RawMessage(`{"party_id":"` + personEve + `","effective_date":"2027-02-15"}`)},
	}
	for _, ev := range ignored {
		e.again(ev)
	}
	if n := e.count(`SELECT COUNT(*) FROM leavers`); n != 0 {
		t.Fatalf("%d records from events that say nothing", n)
	}
	done := e.offboarded("2027-02-15")
	e.event(evPersonErased, map[string]any{"party_id": personEve, "erased_on": "2027-02-19"})
	e.again(done)
	e.offboarded("2027-02-20")
	l := e.look("")
	if l.State != LeaverErased || l.LeavingOn != "" || l.Grants[0].Action != LeaverEnterDate {
		t.Fatalf("erased = %+v", l)
	}
	if len(e.listed()) != 1 {
		t.Fatal("an erased person with a live grant must still be handled")
	}
	// the person takes the date from their own records
	m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, l.Revision, e.rev(e.grant)))

	// erasing the holder here drops the record
	e.advance("2027-09-01")
	m(e.s.ApplyDue(e.ctx))
	admin := Actor{Subject: "privacy", Roles: []string{RoleAdmin}}
	m(e.s.RequestErasure(e.ctx, admin, e.eveStk.ID))
	if n := e.count(`SELECT (SELECT COUNT(*) FROM leavers) + (SELECT COUNT(*) FROM leaver_events)`); n != 0 {
		t.Fatalf("%d leaver rows after the holder was erased", n)
	}
}

func TestLeaverRetention(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	e.offboarded("2027-02-15")
	e.event(evOffboarded, map[string]any{"party_id": personMax, "kind": "employee", "effective_date": "2027-02-15"}) // holds nothing
	e.advance("2027-06-01")
	m(e.s.RunRetention(e.ctx))
	if e.count(`SELECT COUNT(*) FROM leaver_events`) != 0 || e.count(`SELECT COUNT(*) FROM leavers`) != 2 {
		t.Fatal("old event ids are pruned, records are not yet")
	}
	e.advance("2035-06-01")
	m(e.s.RunRetention(e.ctx))
	if e.count(`SELECT COUNT(*) FROM leavers WHERE party_id = ?`, personMax) != 0 || e.count(`SELECT COUNT(*) FROM leavers WHERE party_id = ?`, personEve) != 1 {
		t.Fatal("a record about somebody who holds nothing goes; a holder's goes with the holder")
	}
}

// The signed webhook of can-core records leavers also where grant approvals stay in this service
// (no inbox), and refuses what is not signed.
func TestLeaverEventsThroughTheWebhookAndAPI(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	tokens := &StaticTokens{}
	const tok = "token-of-hana-0123456789abcdef"
	tokens.Add(tok, Principal{Subject: e.hr2.Subject, Roles: e.hr2.Roles})
	api := &API{Svc: e.s, Auth: tokens, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Can: &modclient.Receiver{Secret: eventSecret, Handle: e.s.CanEventHandler()}}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	ev := modclient.Event{ID: "evt_000000000000000000000001", Type: evOffboarded, Time: time.Now().UTC(), Source: "people",
		Data: json.RawMessage(`{"party_id":"` + personEve + `","kind":"employee","effective_date":"2027-02-15"}`)}
	if code, err := fakecore.Deliver(e.ctx, srv.URL+"/v1/can/events", "another-secret-0123456789abcdef", ev); err != nil || code/100 == 2 {
		t.Fatalf("unsigned delivery = %d %v", code, err)
	}
	for range 2 {
		if code, err := fakecore.Deliver(e.ctx, srv.URL+"/v1/can/events", eventSecret, ev); err != nil || code != http.StatusNoContent {
			t.Fatalf("delivery = %d %v", code, err)
		}
	}
	call := func(want int, method, path, body string) map[string]any {
		t.Helper()
		r, err := http.NewRequestWithContext(e.ctx, method, srv.URL+path, strings.NewReader(body))
		e.must(err)
		r.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(r)
		e.must(err)
		defer func() { _ = res.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != want {
			t.Fatalf("%s %s = %d %v", method, path, res.StatusCode, out)
		}
		return out
	}
	if n := len(call(200, "GET", "/v1/leavers", "")["items"].([]any)); n != 1 {
		t.Fatalf("%d leavers", n)
	}
	g := call(200, "GET", "/v1/leavers/"+personEve+"?leaving_on=2027-01-15", "")["grants"].([]any)[0].(map[string]any)
	if g["vested"] != "1200" || g["lapsing"] != "3600" || g["exercise_by"] != "2027-04-15" {
		t.Fatalf("grant = %v", g)
	}
	call(204, "POST", "/v1/leavers/"+personEve+"/dismiss", `{"revision":1}`)
	call(204, "POST", "/v1/leavers/"+personEve+"/reopen", `{"revision":1}`)
	path := "/v1/leavers/" + personEve + "/grants/" + e.grant + "/terminate"
	body := func(rev int, grantRev any) string {
		return fmt.Sprintf(`{"termination_date":"2027-02-15","revision":%d,"grant_revision":"%s"}`, rev, grantRev)
	}
	call(409, "POST", path, body(7, g["grant_revision"]))
	call(409, "POST", path, body(1, ""))
	call(200, "POST", path, body(1, g["grant_revision"]))
	call(409, "POST", path, body(1, e.rev(e.grant))) // recorded once
	call(404, "GET", "/v1/leavers/pers_ffffffffffffffffffffffff", "")
}

func TestUILeaversPagesAndStepUp(t *testing.T) {
	u := newUIEnv(t)
	u.base()
	grant := u.active(u.eveStk.ID, q(4800))
	u.advance("2027-02-20")
	e := &leaverEnv{env: u.env}
	e.offboarded("2027-02-15")
	hr := u.login(t, u.hr2)
	list := hr.get("/company/leavers", 200)
	has(t, list, "Eve Example", "Left", "15 Feb 2027")
	page := hr.get("/company/leavers/"+personEve, 200)
	has(t, page, "1,300", "3,500", "16 May 2027", "Review and confirm")
	lacks(t, page, `name="confirm"`)
	has(t, hr.get("/company/leavers/"+personEve+"?on=2027-01-15", 200), "1,200", "3,600")
	hr.get("/company/leavers/"+personEve+"?on=never", 400)
	confirm := hr.get("/company/leavers/"+personEve+"?on=2027-02-15&grant="+grant, 200)
	has(t, confirm, `name="confirm"`, `value="2027-02-15"`)
	path := "/company/leavers/" + personEve + "/grants/" + grant + "/terminate"
	has(t, confirm, "NSO for 4,800, granted 15 Jan 2026", "16 May 2027")
	gr := e.rev(grant)
	has(t, confirm, `name="grant_revision" value="`+gr+`"`)
	has(t, hr.get("/company/leavers/"+personEve+"?on=2027-03-15&grant="+grant, 200), "The date is in the future")
	hr.post(path, 400, "revision", "1", "grant_revision", gr, "termination_date", "2027-02-15") // not confirmed
	if m(u.s.loadGrant(u.ctx, u.s.db, grant)).TerminationDate != "" {
		t.Fatal("recorded without a step-up")
	}
	for name, html := range map[string]string{"list": list, "page": page, "confirm": confirm} {
		for _, p := range a11yProblems(html) {
			t.Errorf("%s: %s", name, p)
		}
	}
	// the grantor sees that somebody else must do it, and is refused
	grantor := u.login(t, u.hr)
	has(t, grantor.get("/company/leavers/"+personEve, 200), "Somebody else must confirm")
	grantor.confirm(path, 403, "revision", "1", "grant_revision", gr, "termination_date", "2027-02-15")
	u.login(t, u.fin).get("/company/leavers", 403)

	hr.post("/company/leavers/"+personEve+"/dismiss", 303, "revision", "1")
	has(t, hr.get("/company/leavers?dismissed=yes", 200), "Eve Example")
	has(t, hr.get("/company/leavers/"+personEve, 200), "Put back on the list")
	hr.post("/company/leavers/"+personEve+"/reopen", 303, "revision", "1")
	hr.confirm(path, 409, "revision", "1", "grant_revision", "stale", "termination_date", "2027-02-15")
	hr.confirm(path, 303, "revision", "1", "grant_revision", gr, "termination_date", "2027-02-15")
	if g := m(u.s.loadGrant(u.ctx, u.s.db, grant)); g.TerminationDate != "2027-02-15" || g.ForCause {
		t.Fatalf("grant = %+v", g.Grant)
	}
	has(t, hr.get("/company/leavers", 200), "Nobody is waiting")
	has(t, hr.get("/company/leavers/"+personEve, 200), "A termination is on record")

	// a window that has already ended is said on the confirmation itself
	in := u.standardInput(u.eveStk.ID, q(48))
	in.PTEPDays = 0
	body, _ := json.Marshal(in)
	short, _, err := u.s.CreateGrant(u.ctx, u.hr, u.plan.ID, in, "", body)
	u.must(err)
	m(u.s.SubmitGrant(u.ctx, u.hr, short))
	m(u.s.ApproveGrant(u.ctx, u.board, short))
	m(u.s.ActivateGrant(u.ctx, u.hr, short, ""))
	has(t, hr.get("/company/leavers/"+personEve+"?on=2027-02-15&grant="+short, 200), `name="confirm"`, "has already ended", "15 Feb 2027")
}

// A recorded trigger dated after the leaving date, under a clause that applies after termination,
// vests once the date is recorded: the preview must say so beforehand, and still afterwards.
func TestLeaverPreviewCountsAccelerationAfterLeaving(t *testing.T) {
	for _, forCause := range []bool{false, true} {
		e := newLeaverEnv(t, "2026-03-20")
		in := e.standardInput(e.eveStk.ID, q(4800))
		in.Schedule.Acceleration = []Acceleration{{Name: "coc", Type: "single", Triggers: []string{"change_of_control"}, PercentBP: 10000, AppliesAfterTermination: true}}
		body, _ := json.Marshal(in)
		id, _, err := e.s.CreateGrant(e.ctx, e.hr, e.plan.ID, in, "", body)
		e.must(err)
		m(e.s.SubmitGrant(e.ctx, e.hr, id))
		m(e.s.ApproveGrant(e.ctx, e.board, id))
		m(e.s.ActivateGrant(e.ctx, e.hr, id, ""))
		e.advance("2027-02-20")
		e.must(e.s.RecordAcceleration(e.ctx, e.hr2, id, "change_of_control", "2027-02-18"))
		e.offboarded("2027-02-15")
		grant := func() LeaverGrant {
			for _, g := range e.look("2027-02-15").Grants {
				if g.GrantID == id {
					return g
				}
			}
			t.Fatal("grant not listed")
			return LeaverGrant{}
		}
		p := grant()
		if p.Vested != q(4800) || p.Lapsing != 0 || p.VestedOpen != q(4800) || p.ExerciseBy != "2027-05-16" {
			t.Fatalf("preview = %+v", p)
		}
		m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, id, "2027-02-15", forCause, e.look("").Revision, p.GrantRevision))
		v := m(e.s.Vesting(e.ctx, e.hr2, id, ""))
		var after LeaverGrant
		for _, g := range e.look("").Grants {
			if g.GrantID == id {
				after = g
			}
		}
		if forCause {
			if v.Vested != 0 || after.Vested != 0 || after.Lapsing != q(4800) || after.VestedOpen != 0 || p.ForCauseForfeits != q(4800) {
				t.Fatalf("for cause: vesting %s, listed %+v", v.Vested, after)
			}
			continue
		}
		if v.Vested != p.Vested || after.Vested != p.Vested || after.Lapsing != p.Lapsing || after.ExerciseBy != p.ExerciseBy || v.WindowEnd != p.ExerciseBy {
			t.Fatalf("preview %+v, vesting %s, listed %+v", p, v.Vested, after)
		}
	}
}

// Whatever is recorded about the grant after somebody looked refuses their confirmation.
func TestLeaverConfirmationRefusedAfterTheGrantChanged(t *testing.T) {
	e := newLeaverEnv(t, "2026-03-20")
	in := e.standardInput(e.eveStk.ID, q(100))
	in.Schedule = Schedule{Kind: "tranches", Tranches: []Tranche{{Label: "time", BasisPoints: 5000, Date: "2027-01-01"}, {Label: "launch", BasisPoints: 5000, Milestone: true}},
		Acceleration: []Acceleration{{Name: "coc", Type: "single", Triggers: []string{"change_of_control"}, PercentBP: 5000}}}
	body, _ := json.Marshal(in)
	id, _, err := e.s.CreateGrant(e.ctx, e.hr, e.plan.ID, in, "", body)
	e.must(err)
	m(e.s.SubmitGrant(e.ctx, e.hr, id))
	m(e.s.ApproveGrant(e.ctx, e.board, id))
	m(e.s.ActivateGrant(e.ctx, e.hr, id, ""))
	e.advance("2027-02-20")
	e.offboarded("2027-02-15")
	rev := e.look("").Revision
	var ex string
	for i, change := range []func(){
		func() { ex, _, err = e.s.RequestExercise(e.ctx, e.eve, id, q(10), "", nil); e.must(err) },
		func() { m(e.s.ApproveExercise(e.ctx, e.fin, ex)) },
		func() { e.must(e.s.RecordMilestone(e.ctx, e.hr2, id, 1, "2027-02-10")) },
		func() { e.must(e.s.RecordAcceleration(e.ctx, e.hr2, id, "change_of_control", "2027-02-11")) },
	} {
		seen := e.rev(id)
		change()
		if _, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, id, "2027-02-15", false, rev, seen); !errors.Is(err, ErrConflict) {
			t.Fatalf("change %d: %v", i, err)
		}
	}
	if m(e.s.loadGrant(e.ctx, e.s.db, id)).TerminationDate != "" {
		t.Fatal("recorded")
	}
	m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, id, "2027-02-15", false, rev, e.rev(id)))
}
