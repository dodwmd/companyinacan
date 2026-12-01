package equity

// A paid exercise whose shares are not issued (specs/082-equity-paid-exercise): money has been
// received, so nothing cancels it by itself.

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// request asks for an exercise of qty as eve; approvedEx also approves it; paidEx also records
// the payment today.
func (e *env) request(grant string, qty Qty) string {
	e.t.Helper()
	id, _, err := e.s.RequestExercise(e.ctx, e.eve, grant, qty, "", nil)
	e.must(err)
	return id
}

func (e *env) approvedEx(grant string, qty Qty) string {
	e.t.Helper()
	id := e.request(grant, qty)
	m(e.s.ApproveExercise(e.ctx, e.fin, id))
	return id
}

func (e *env) pay(id string) (*Exercise, error) {
	x := m(e.s.loadExercise(e.ctx, e.s.db, id))
	return e.s.RecordPayment(e.ctx, e.fin, id, PaymentInput{AmountMinor: x.DueMinor, PaidOn: e.s.today(), Reference: "WIRE-1"})
}

func (e *env) paidEx(grant string, qty Qty) string {
	e.t.Helper()
	id := e.approvedEx(grant, qty)
	m(e.pay(id))
	return id
}

func (e *env) exercise(id string) string {
	e.t.Helper()
	return m(e.s.loadExercise(e.ctx, e.s.db, id)).Status
}

func (e *env) grantStatus(id string) string {
	e.t.Helper()
	return m(e.s.loadGrant(e.ctx, e.s.db, id)).Status
}

func (e *env) refund(id string) *Exercise {
	e.t.Helper()
	return m(e.s.RecordRefund(e.ctx, e.fin, id, RefundInput{RefundedOn: e.s.today()}))
}

// refused checks the clear refusal that names the paid exercise.
func refused(t *testing.T, err error, id string) {
	t.Helper()
	var c *ConflictError
	if !errors.As(err, &c) || !strings.Contains(c.Msg, id) || !strings.Contains(c.Msg, "issue the shares or record the refund") {
		t.Fatalf("err = %v, want a conflict naming %s", err, id)
	}
}

func TestPaidExerciseRefusesForCauseCancelAndSupersede(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-01-15")
	paid := e.paidEx(grant, q(100))
	open := e.request(grant, q(50))

	_, err := e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-15", true)
	refused(t, err, paid)
	_, err = e.s.CancelGrant(e.ctx, e.hr2, grant, "x")
	refused(t, err, paid)
	// nor can an amendment replace it (a grant with a paid and no issued exercise can still be amended)
	nv := m(e.s.AmendGrant(e.ctx, e.hr, grant))
	m(e.s.SubmitGrant(e.ctx, e.hr, nv.ID))
	_, err = e.s.ApproveGrant(e.ctx, e.board, nv.ID)
	refused(t, err, paid)
	// a refusal changes nothing
	if g, a, b := e.grantStatus(grant), e.exercise(paid), e.exercise(open); g != GrantActive || a != ExPaid || b != ExRequested {
		t.Fatalf("grant %s, paid %s, open %s", g, a, b)
	}

	// after the refund is recorded the termination goes through and takes the rest
	if x := e.refund(paid); x.Status != ExCancelled || x.RefundedOn != "2027-01-15" || x.Label() != "refunded" || x.PaidOn == "" {
		t.Fatalf("refunded = %+v", x)
	}
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-15", true))
	if g, b := e.grantStatus(grant), e.exercise(open); g != GrantForfeited || b != ExCancelled {
		t.Fatalf("grant %s, open %s", g, b)
	}
}

func TestPaidExerciseSurvivesTerminationAndExpiry(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	other := e.active(e.eveStk.ID, q(48))
	e.advance("2027-01-15")
	paid := e.paidEx(grant, q(100))
	approved := e.approvedEx(grant, q(50))
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-15", false))
	m(e.s.TerminateGrant(e.ctx, e.hr2, other, "2027-01-15", false))
	if a, b := e.exercise(paid), e.exercise(approved); a != ExPaid || b != ExApproved {
		t.Fatalf("after termination: %s %s", a, b)
	}

	e.advance("2027-04-16") // the day after the window
	n, err := e.s.ApplyDue(e.ctx)
	if err != nil || n != 2 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	// the paid one holds its grant; the unpaid one lapses; the later grant is still processed
	if g, o, a, b := e.grantStatus(grant), e.grantStatus(other), e.exercise(paid), e.exercise(approved); g != GrantActive || o != GrantExpired || a != ExPaid || b != ExCancelled {
		t.Fatalf("held %s, other %s, paid %s, approved %s", g, o, a, b)
	}
	if n, err := e.s.ApplyDue(e.ctx); err != nil || n != 0 {
		t.Fatalf("second sweep: %d %v", n, err)
	}
	pool := func(asof string) PoolStatus { return *m(e.s.Pool(e.ctx, e.hr, e.plan.ID, asof)) }
	if p := pool(""); p.GrantedOutstanding != q(100) {
		t.Fatalf("the paid units left the pool: %+v", p)
	}
	if v := m(e.s.Vesting(e.ctx, e.hr, grant, "")); v.Exercisable != 0 {
		t.Fatalf("exercisable after the window = %s", v.Exercisable)
	}

	// paid inside the window: it can still be issued, and then the grant expires
	m(e.s.IssueShares(e.ctx, e.fin2, paid))
	if n, err := e.s.ApplyDue(e.ctx); err != nil || n != 1 {
		t.Fatalf("sweep after issuing: %d %v", n, err)
	}
	if g := e.grantStatus(grant); g != GrantExpired {
		t.Fatalf("grant = %s", g)
	}
	if p := pool(""); p.GrantedOutstanding != 0 || p.Exercised != q(100) {
		t.Fatalf("pool = %+v", p)
	}
	// while it waited, past dates still show it as spoken for
	e.advance("2027-04-17")
	if p := pool("2027-04-15"); p.GrantedOutstanding < q(100) {
		t.Fatalf("pool on 04-15 = %+v", p)
	}
}

func TestRefundReleasesAHeldGrant(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-01-15")
	paid := e.paidEx(grant, q(100))
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-15", false))
	e.advance("2027-05-01")
	m(e.s.ApplyDue(e.ctx))
	e.refund(paid)
	m(e.s.ApplyDue(e.ctx))
	if g := e.grantStatus(grant); g != GrantExpired {
		t.Fatalf("grant = %s", g)
	}
	pool := func(asof string) Qty { return m(e.s.Pool(e.ctx, e.hr, e.plan.ID, asof)).GrantedOutstanding }
	if now, before := pool(""), pool("2027-04-30"); now != 0 || before != q(100) {
		t.Fatalf("outstanding now %s, before the refund %s", now, before)
	}
	// the refunded exercise is final
	if _, err := e.s.IssueShares(e.ctx, e.fin2, paid); !isErr(err, ErrConflict) {
		t.Fatalf("issuing a refunded exercise: %v", err)
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'exercise.refund' AND outcome = 'ok'`) != 1 {
		t.Fatal("the refund is not audited")
	}
}

func TestRefundRules(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-01-15")
	approved := e.approvedEx(grant, q(10))
	paid := e.paidEx(grant, q(10))
	today := RefundInput{RefundedOn: "2027-01-15"}
	for name, tc := range map[string]struct {
		a    Actor
		id   string
		in   RefundInput
		want error
	}{
		"hr":     {e.hr, paid, today, ErrForbidden},
		"board":  {e.board, paid, today, ErrForbidden},
		"holder": {Actor{Subject: "other", Roles: []string{RoleFinance}, PersonID: personEve}, paid, today, ErrSeparation},
		"requester": {Actor{Subject: e.eve.Subject, Roles: []string{RoleFinance}}, paid, today,
			ErrSeparation},
		"not paid": {e.fin, approved, today, ErrConflict},
	} {
		if _, err := e.s.RecordRefund(e.ctx, tc.a, tc.id, tc.in); !isErr(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	for _, on := range []string{"2027-01-14", "2027-01-16", "nonsense"} {
		var inv *InvalidError
		if _, err := e.s.RecordRefund(e.ctx, e.fin, paid, RefundInput{RefundedOn: on}); !errors.As(err, &inv) {
			t.Errorf("refunded_on %s: %v", on, err)
		}
	}
	// a paid exercise is not withdrawn
	if _, err := e.s.CancelExercise(e.ctx, e.fin, paid); !isErr(err, ErrConflict) {
		t.Errorf("withdrawing a paid exercise: %v", err)
	}

	// the database agrees
	for _, stmt := range []string{
		`UPDATE exercises SET status = 'cancelled' WHERE id = ?`,
		`UPDATE exercises SET status = 'cancelled', refunded_on = '2027-01-15' WHERE id = ?`,
		`UPDATE exercises SET status = 'cancelled', refunded_on = '2027-01-15', refunded_by = requested_by WHERE id = ?`,
		`UPDATE exercises SET status = 'cancelled', refunded_on = '2027-01-15', refunded_by = 'x', paid_minor = NULL WHERE id = ?`,
		`UPDATE exercises SET refunded_on = '2027-01-15', refunded_by = 'x' WHERE id = ?`,
	} {
		if _, err := e.s.db.Exec(stmt, paid); err == nil {
			t.Errorf("the database allowed: %s", stmt)
		}
	}
	if _, err := e.s.db.Exec(`UPDATE exercises SET status = 'cancelled', refunded_on = '2027-01-15', refunded_by = 'x' WHERE id = ?`, approved); err == nil {
		t.Error("the database recorded a refund of an unpaid exercise")
	}
	e.refund(paid)
	if _, err := e.s.db.Exec(`UPDATE exercises SET refunded_by = 'y' WHERE id = ?`, paid); err == nil {
		t.Error("the database rewrote a refund")
	}
}

func TestPaymentThatCannotBecomeSharesIsNotRecorded(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-03-20")
	approved := e.approvedEx(grant, q(1300))
	// terminated back to before the last instalments: 1200 had vested by then
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-20", false))
	if _, err := e.pay(approved); !isErr(err, ErrConflict) || !strings.Contains(err.Error(), "return the money") {
		t.Fatalf("paying for unvested options: %v", err)
	}
	e.advance("2027-04-21") // past the window, before any sweep
	late := PaymentInput{AmountMinor: 1300 * 125, PaidOn: "2027-04-21"}
	if _, err := e.s.RecordPayment(e.ctx, e.fin, approved, late); !isErr(err, ErrConflict) || !strings.Contains(err.Error(), "window ended") {
		t.Fatalf("paying after the window: %v", err)
	}
	if got := e.exercise(approved); got != ExApproved {
		t.Fatalf("exercise = %s", got)
	}
}

func TestPaidAboveVestedAfterBackdatedTermination(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-03-20")
	paid := e.paidEx(grant, q(1300))
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-20", false))
	if _, err := e.s.IssueShares(e.ctx, e.fin2, paid); !isErr(err, ErrConflict) || !strings.Contains(err.Error(), "record the refund") {
		t.Fatalf("issuing more than vested: %v", err)
	}
	if p := m(e.s.Pool(e.ctx, e.hr, e.plan.ID, "")); p.GrantedOutstanding != q(1300) {
		t.Fatalf("pool = %+v", p)
	}
}

func TestSweepGoesOnPastAGrantThatFails(t *testing.T) {
	e := newEnv(t).base()
	bad := e.active(e.eveStk.ID, q(100))
	good := e.active(e.eveStk.ID, q(100))
	e.advance("2027-01-15")
	m(e.s.TerminateGrant(e.ctx, e.hr2, bad, "2027-01-15", false))
	m(e.s.TerminateGrant(e.ctx, e.hr2, good, "2027-01-15", false))
	m(e.s.db.Exec(`CREATE TRIGGER test_bad_grant BEFORE UPDATE ON grants WHEN OLD.id = '` + bad + `' BEGIN SELECT RAISE(ABORT, 'broken'); END`))
	e.advance("2027-06-01")
	n, err := e.s.ApplyDue(e.ctx)
	if n != 1 || err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if b, g := e.grantStatus(bad), e.grantStatus(good); b != GrantActive || g != GrantExpired {
		t.Fatalf("bad %s, good %s", b, g)
	}
}

func TestLeaverWithAPaidExercise(t *testing.T) {
	e := newLeaverEnv(t, "2027-02-20")
	paid := e.paidEx(e.grant, q(100))
	e.offboarded("2027-02-15")
	l := e.look("")
	g := l.Grants[0]
	if g.Reserved != q(100) || g.PaidUnissued != q(100) || g.Vested != q(1300) || g.VestedOpen != q(1200) || g.ForCauseForfeits != q(4700) || !slices.Contains(g.Warnings, WarnPaidExercise) {
		t.Fatalf("preview = %+v", g)
	}
	_, err := e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", true, l.Revision, g.GrantRevision)
	refused(t, err, paid)
	m(e.s.ConfirmLeaverTermination(e.ctx, e.hr2, personEve, e.grant, "2027-02-15", false, l.Revision, g.GrantRevision))
	if got := e.exercise(paid); got != ExPaid {
		t.Fatalf("exercise = %s", got)
	}
}

// After the window and before the sweep the pool counts the units as free: a payment dated back
// into the window is recorded only if the plan still has them.
func TestLatePaymentRecordNeedsThePool(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-01-15")
	first := e.approvedEx(grant, q(100))
	second := e.approvedEx(grant, q(50))
	m(e.s.TerminateGrant(e.ctx, e.hr2, grant, "2027-01-15", false))
	e.advance("2027-04-20") // past the window, no sweep yet
	avail := func() Qty { return m(e.s.Pool(e.ctx, e.hr, e.plan.ID, "")).Available }
	record := func(id string) error {
		x := m(e.s.loadExercise(e.ctx, e.s.db, id))
		_, err := e.s.RecordPayment(e.ctx, e.fin, id, PaymentInput{AmountMinor: x.DueMinor, PaidOn: "2027-04-10"})
		return err
	}
	// leave 120 in the pool: room for the first, then not for the second
	e.active(e.founder.ID, avail()-q(120))
	e.must(record(first))
	if err := record(second); !isErr(err, ErrConflict) || !strings.Contains(err.Error(), "return the money") {
		t.Fatalf("recording more than the plan has: %v", err)
	}
	if got := e.exercise(second); got != ExApproved {
		t.Fatalf("exercise = %s", got)
	}
	// what was recorded can be issued, and the pool never goes below zero
	m(e.s.IssueShares(e.ctx, e.fin2, first))
	if got := avail(); got != q(20) {
		t.Fatalf("available = %s", got)
	}
}

func TestRecordedPaymentIsWriteOnce(t *testing.T) {
	e := newEnv(t).base()
	grant := e.active(e.eveStk.ID, q(4800))
	e.advance("2027-01-15")
	paid := e.paidEx(grant, q(10))
	refunded := e.paidEx(grant, q(10))
	issued := e.paidEx(grant, q(10))
	e.refund(refunded)
	m(e.s.IssueShares(e.ctx, e.fin2, issued))
	for _, id := range []string{paid, refunded, issued} {
		for _, set := range []string{"paid_minor = NULL", "paid_minor = 1", "paid_on = NULL", "paid_on = '2027-01-01'", "payment_by = NULL", "payment_by = 'x'"} {
			if _, err := e.s.db.Exec(`UPDATE exercises SET `+set+` WHERE id = ?`, id); err == nil {
				t.Errorf("%s: the database allowed %s", e.exercise(id), set)
			}
		}
		// erasure and retention clear the sealed reference
		if _, err := e.s.db.Exec(`UPDATE exercises SET sens_payment_ref = NULL WHERE id = ?`, id); err != nil {
			t.Errorf("clearing the reference: %v", err)
		}
	}
}

func TestUIRecordsARefund(t *testing.T) {
	u := newUIEnv(t)
	u.base()
	grant := u.active(u.eveStk.ID, q(4800))
	u.advance("2027-01-15")
	paid := u.paidEx(grant, q(100))
	fin, eve := u.login(t, u.fin), u.login(t, u.eve)
	path := "/company/exercises/" + paid
	has(t, fin.get(path, 200), path+"?refund=yes")
	has(t, fin.get(path+"?refund=yes", 200), `action="`+path+`/refund"`)
	fin.post(path+"/refund", 400, "refunded_on", "2027-01-15") // not confirmed
	eve.confirm(path+"/refund", 403, "refunded_on", "2027-01-15")
	has(t, fin.confirm(path+"/refund", 200, "refunded_on", "2027-01-15").Body.String(), "Refund recorded.", "Payment refunded")
	has(t, eve.get("/me", 200), "Payment refunded")
}

func TestAPIRecordsARefund(t *testing.T) {
	a := newAPIEnv(t)
	grant := a.active(a.eveStk.ID, q(4800))
	a.advance("2027-01-15")
	paid := a.paidEx(grant, q(100))
	if code, body, _ := a.do("tok-hr-0000000000000000", "POST", "/v1/grants/"+grant+"/cancel", map[string]string{"reason": "x"}); code != 409 || !strings.Contains(string(body), paid) {
		t.Fatalf("cancel = %d %s", code, body)
	}
	code, body, _ := a.do("tok-fin-00000000000000000", "POST", "/v1/exercises/"+paid+"/refund", map[string]string{"refunded_on": "2027-01-15"})
	if code != 200 || !strings.Contains(string(body), `"refunded_on":"2027-01-15"`) || !strings.Contains(string(body), `"status":"cancelled"`) {
		t.Fatalf("refund = %d %s", code, body)
	}
}
