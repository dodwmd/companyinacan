package equity

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/dodwmd/companyinacan/core/modapproval"
)

// Exercise statuses: requested -> approved -> payment_recorded -> issued, or rejected / cancelled.
// A paid exercise is cancelled only by recording its refund (RecordRefund): no termination,
// cancellation or sweep does it (specs/082-equity-paid-exercise).
const (
	ExRequested = "requested"
	ExApproved  = "approved"
	ExPaid      = "payment_recorded"
	ExIssued    = "issued"
	ExRejected  = "rejected"
	ExCancelled = "cancelled"
)

// Exercise is a request to exercise vested options. Nothing is issued until the payment is
// recorded and a second person issues the shares into the ledger.
type Exercise struct {
	ID            string `json:"id"`
	EntityID      string `json:"entity_id"`
	GrantID       string `json:"grant_id"`
	StakeholderID string `json:"stakeholder_id"`
	Quantity      Qty    `json:"quantity"`
	Currency      string `json:"currency"`
	DueMinor      int64  `json:"due_minor"`
	Status        string `json:"status"`
	PaidMinor     *int64 `json:"paid_minor,omitempty"`
	PaidOn        string `json:"paid_on,omitempty"`
	IssuedOn      string `json:"issued_on,omitempty"`
	LedgerID      string `json:"ledger_id,omitempty"`
	RefundedOn    string `json:"refunded_on,omitempty"` // set: cancelled because the payment was refunded
	ApprovalRef   string `json:"approval_ref,omitempty"`
	// PaymentReference is the sealed bank reference; present only for callers with field access.
	PaymentReference string `json:"payment_reference,omitempty"`
}

// Label is the status to show: a refunded exercise is cancelled in the record.
func (e Exercise) Label() string {
	if e.RefundedOn != "" {
		return "refunded"
	}
	return e.Status
}

type exerciseRow struct {
	Exercise
	requestedBy, approvedBy, paymentBy string
	sealedRef                          sql.NullString
}

const exCols = `id, entity_id, grant_id, stakeholder_id, quantity, currency, due_minor, status, requested_by, approved_by, paid_minor, paid_on, payment_by, sens_payment_ref, issued_on, ledger_id, approval_ref, refunded_on`

func scanExercise(sc interface{ Scan(...any) error }) (*exerciseRow, error) {
	var e exerciseRow
	var q int64
	var appr, paidOn, payBy, issued, led, refunded sql.NullString
	var paid sql.NullInt64
	if err := sc.Scan(&e.ID, &e.EntityID, &e.GrantID, &e.StakeholderID, &q, &e.Currency, &e.DueMinor, &e.Status, &e.requestedBy, &appr, &paid, &paidOn, &payBy, &e.sealedRef, &issued, &led, &e.ApprovalRef, &refunded); err != nil {
		return nil, err
	}
	e.Quantity, e.RefundedOn = Qty(q), refunded.String
	e.approvedBy, e.paymentBy, e.PaidOn, e.IssuedOn, e.LedgerID = appr.String, payBy.String, paidOn.String, issued.String, led.String
	if paid.Valid {
		v := paid.Int64
		e.PaidMinor = &v
	}
	return &e, nil
}

func (s *Service) loadExercise(ctx context.Context, q querier, id string) (*exerciseRow, error) {
	if err := validID("exr", id); err != nil {
		return nil, err
	}
	e, err := scanExercise(q.QueryRowContext(ctx, `SELECT `+exCols+` FROM exercises WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return e, err
}

func (s *Service) pendingExerciseQty(ctx context.Context, q querier, grantID string) (Qty, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT SUM(quantity) FROM exercises WHERE grant_id = ? AND status IN ('requested', 'approved', 'payment_recorded')`, grantID).Scan(&n)
	return Qty(n.Int64), err
}

// paidQty is what is paid for and not yet issued: spoken for until a person issues the shares or
// records the refund.
func paidQty(ctx context.Context, q querier, grantID string) (Qty, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT SUM(quantity) FROM exercises WHERE grant_id = ? AND status = 'payment_recorded'`, grantID).Scan(&n)
	return Qty(n.Int64), err
}

// refusePaid refuses what would take the grant out of force while money is held for it.
func refusePaid(ctx context.Context, q querier, grantID, what string) error {
	var id string
	err := q.QueryRowContext(ctx, `SELECT id FROM exercises WHERE grant_id = ? AND status = 'payment_recorded' ORDER BY seq LIMIT 1`, grantID).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return conflict("%s is refused: exercise %s has a payment recorded and no shares issued. First issue the shares or record the refund", what, id)
}

// cancelUnpaidExercises cancels the exercises of a grant for which no payment is recorded, and
// returns how many.
func (s *Service) cancelUnpaidExercises(ctx context.Context, q querier, grantID string) (int64, error) {
	if err := withdrawExercises(ctx, q, `grant_id = ?`, grantID); err != nil {
		return 0, err
	}
	res, err := q.ExecContext(ctx, `UPDATE exercises SET status = 'cancelled', updated_at = ? WHERE grant_id = ? AND status IN ('requested', 'approved')`, s.now().Unix(), grantID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// authorizeRequest is authorize for requesting or withdrawing an exercise: a caller who may not
// gets not found, except staff refused only for want of a person, who are told so.
func (s *Service) authorizeRequest(ctx context.Context, a Actor, f Fact, resource string) error {
	err := s.authorize(ctx, a, ActExerciseRequest, f, resource)
	switch {
	case errors.Is(err, ErrForbidden), !a.any() && (errors.Is(err, ErrIdentityRequired) || errors.Is(err, ErrIdentityUnavailable)):
		return ErrNotFound
	}
	return err
}

// RequestExercise asks to exercise quantity of a grant. The holder may request for themself;
// hr and finance may request on behalf. The quantity must fit what has vested, is not yet
// exercised or reserved by another request, within the exercise window. The amount due is
// computed once here: quantity x strike, rounded half away from zero to the minor unit.
func (s *Service) RequestExercise(ctx context.Context, a Actor, grantID string, qty Qty, idemKey string, body []byte) (string, bool, error) {
	g, err := s.loadGrant(ctx, s.db, grantID)
	if err != nil {
		return "", false, err
	}
	f, err := s.selfFact(ctx, s.db, a, g.StakeholderID)
	if err != nil {
		return "", false, err
	}
	if !a.any() && !offered(g) {
		s.auditDeny(ctx, a, string(ActExerciseRequest), "grant:"+grantID, nil)
		return "", false, ErrNotFound
	}
	if err := s.authorizeRequest(ctx, a, f, "grant:"+grantID); err != nil {
		return "", false, err
	}
	return s.idempotent(ctx, a, "exercise.create:"+grantID, idemKey, body, func(ctx context.Context) (string, error) {
		if qty <= 0 || qty > MaxQty {
			return "", invalid("quantity must be a positive quantity")
		}
		id := newID("exr")
		err := s.txAudit(ctx, a, "exercise.request", "exercise:"+id, nil, func(ctx context.Context, tx *sqlTx) error {
			g, err := s.loadGrant(ctx, tx, grantID)
			if err != nil {
				return err
			}
			if g.Status != GrantActive {
				return conflict("only an active grant can be exercised (status is %s)", g.Status)
			}
			if g.Type == "SAR" {
				return conflict("SAR settlement is not modelled: record the cash settlement outside this service")
			}
			st, err := s.stakeholder(ctx, tx, g.StakeholderID)
			if err != nil {
				return err
			}
			if st.Erased {
				return conflict("the stakeholder is erased")
			}
			v, err := s.vestingView(ctx, tx, &g.Grant, s.today())
			if err != nil {
				return err
			}
			if qty > v.Exercisable {
				return conflict("only %s can be exercised now (vested, not yet exercised or requested, inside the exercise window ending %s)", v.Exercisable, v.WindowEnd)
			}
			due, err := exerciseCost(qty, g.StrikeMinor)
			if err != nil {
				return err
			}
			setIdem(ctx, id)
			now := s.now().Unix()
			if _, err := tx.ExecContext(ctx, `INSERT INTO exercises (id, entity_id, grant_id, stakeholder_id, quantity, currency, due_minor, status, requested_by, created_at, updated_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`, id, g.EntityID, g.ID, g.StakeholderID, int64(qty), g.Currency, due, ExRequested, canonSubject(a.Subject), now, now); err != nil {
				return err
			}
			return s.awaitDecision(ctx, tx, apExercise, id, 0, a.Subject)
		})
		if err != nil {
			return "", err
		}
		s.pump.Kick()
		return id, nil
	})
}

// GetExercise returns one exercise request; the holder sees their own, hr, finance, board and
// admin see all. The payment reference is a sealed field for finance and admin only.
func (s *Service) GetExercise(ctx context.Context, a Actor, id string) (*Exercise, error) {
	ctx, cancel := readCtx(ctx)
	defer cancel()
	e, err := s.loadExercise(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	f, err := s.selfFact(ctx, s.db, a, e.StakeholderID)
	if err != nil {
		return nil, err
	}
	if !Decide(a, ActExerciseRead, f) {
		s.auditDeny(ctx, a, "exercise.read", "exercise:"+id, nil)
		return nil, ErrNotFound
	}
	fields := []string{FieldGrantTerms}
	if e.sealedRef.Valid && FieldAccess(a, false, FieldPaymentRef, f) {
		fields = append(fields, FieldPaymentRef)
	}
	if err := s.auditRead(ctx, a, "exercise:"+id, fields); err != nil {
		return nil, err
	}
	if len(fields) > 1 {
		ref, err := s.keys.Open(e.sealedRef.String, id+":payment_ref")
		if err != nil {
			return nil, err
		}
		e.PaymentReference = ref
	}
	return &e.Exercise, nil
}

// ExerciseFilter narrows a list of exercises. After is the cursor of the previous page.
type ExerciseFilter struct {
	Status string
	After  int64
}

// ExercisePage is a page of exercises, oldest first, with the cursor of the next one when there is
// more: a list is never cut short silently.
type ExercisePage struct {
	Items []Exercise `json:"items"`
	Next  string     `json:"next_cursor,omitempty"`
}

// exercisePageSize is the most exercises one page holds.
var exercisePageSize = 500

// ListExercises lists an entity's exercises (hr, finance, board, admin), a page at a time.
func (s *Service) ListExercises(ctx context.Context, a Actor, entityID string, f ExerciseFilter) (*ExercisePage, error) {
	if err := s.authorize(ctx, a, ActExerciseRead, Fact{}, "entity:"+entityID); err != nil {
		return nil, err
	}
	if !a.any() {
		return nil, ErrForbidden
	}
	return s.listExercises(ctx, a, `entity_id = ?`, []any{entityID}, f)
}

// MyExercises lists the caller's own exercise requests, on confirmed records only.
func (s *Service) MyExercises(ctx context.Context, a Actor, after int64) (*ExercisePage, error) {
	if err := s.authorize(ctx, a, ActSelfList, Fact{}, "self"); err != nil {
		return nil, err
	}
	return s.listExercises(ctx, a, `stakeholder_id IN `+s.ownRecords(), []any{a.PersonID}, ExerciseFilter{After: after})
}

// exercisesOfGrant is every exercise of one grant the caller has already been shown to see.
func (s *Service) exercisesOfGrant(ctx context.Context, a Actor, grantID string) ([]Exercise, error) {
	var out []Exercise
	f := ExerciseFilter{}
	for {
		p, err := s.listExercises(ctx, a, `grant_id = ?`, []any{grantID}, f)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Items...)
		if p.Next == "" {
			return out, nil
		}
		if f.After, err = strconv.ParseInt(p.Next, 10, 64); err != nil {
			return nil, err
		}
	}
}

func (s *Service) listExercises(ctx context.Context, a Actor, where string, args []any, f ExerciseFilter) (*ExercisePage, error) {
	ctx, cancel := readCtx(ctx)
	defer cancel()
	// The cursor is the stored seq (migration 005), not the rowid, which VACUUM may renumber.
	q := `SELECT ` + exCols + `, seq FROM exercises WHERE ` + where + ` AND seq > ?`
	args = append(args, f.After)
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY seq LIMIT ?`, append(args, exercisePageSize+1)...)
	if err != nil {
		return nil, err
	}
	var es []*exerciseRow
	var seqs []int64
	for rows.Next() {
		var seq int64
		e, err := scanExercise(withExtra{rows, &seq})
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		es, seqs = append(es, e), append(seqs, seq)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	page := &ExercisePage{}
	if len(es) > exercisePageSize {
		es = es[:exercisePageSize]
		page.Next = itoa(seqs[exercisePageSize-1])
	}
	res := make([]string, len(es))
	for i, e := range es {
		res[i] = "exercise:" + e.ID
	}
	if err := s.auditReadMany(ctx, a, "read", res, []string{FieldGrantTerms}); err != nil {
		return nil, err
	}
	page.Items = make([]Exercise, len(es))
	for i, e := range es {
		page.Items[i] = e.Exercise
	}
	return page, nil
}

// withExtra scans a row that carries one more column after the ones its scanner knows.
type withExtra struct {
	sc    interface{ Scan(...any) error }
	extra any
}

func (w withExtra) Scan(dest ...any) error { return w.sc.Scan(append(dest, w.extra)...) }

// step runs one transition of the exercise chain in a transaction.
func (s *Service) exerciseStep(ctx context.Context, a Actor, id string, act Action, audit string, fields []string, fn func(ctx context.Context, tx *sqlTx, e *exerciseRow, g *grantRow) error) (*Exercise, error) {
	if err := s.authorize(ctx, a, act, Fact{}, "exercise:"+id); err != nil {
		return nil, err
	}
	err := s.txAudit(ctx, a, audit, "exercise:"+id, fields, func(ctx context.Context, tx *sqlTx) error {
		e, err := s.loadExercise(ctx, tx, id)
		if err != nil {
			return err
		}
		g, err := s.loadGrant(ctx, tx, e.GrantID)
		if err != nil {
			return err
		}
		return fn(ctx, tx, e, g)
	})
	if err != nil {
		if errors.Is(err, ErrSeparation) {
			s.auditDeny(ctx, a, string(act), "exercise:"+id, nil)
		}
		return nil, err
	}
	e, err := s.GetExercise(ctx, a, id)
	if err != nil && errors.Is(err, ErrNotFound) {
		// the actor may act on an exercise they may not read back (hr, board): return the bare record
		e2, lerr := s.loadExercise(ctx, s.db, id)
		if lerr != nil {
			return nil, lerr
		}
		return &e2.Exercise, nil
	}
	return e, err
}

// ApproveExercise approves a requested exercise: finance, board or admin, never the requester
// (nor the holder), through the same sodOK as everything else. With can-core's approvals the
// inbox's decision approves it (queued.go); this step then only applies an approval of the inbox
// that could not be applied when it arrived.
func (s *Service) ApproveExercise(ctx context.Context, a Actor, id string) (*Exercise, error) {
	var vote engineVote
	if s.pump != nil && Decide(a, ActExerciseApprove, Fact{}) { // exerciseStep refuses and audits the others
		vote = s.inboxVote(ctx, apExercise, id, permApprove)
	}
	ex, err := s.exerciseStep(ctx, a, id, ActExerciseApprove, "exercise.approve", nil, func(ctx context.Context, tx *sqlTx, e *exerciseRow, _ *grantRow) error {
		if e.Status != ExRequested {
			return conflict("only a requested exercise can be approved (status is %s)", e.Status)
		}
		deciders := []Actor{{Subject: canonSubject(a.Subject)}}
		requester, approvalRef := "", e.ApprovalRef
		if s.pump != nil {
			if err := vote.stillHolds(ctx, tx, apExercise, id); err != nil {
				return err
			}
			deciders, requester, approvalRef = vote.actors, vote.row.Requester, vote.row.ApprovalID
		}
		var person string
		if err := tx.QueryRowContext(ctx, `SELECT IFNULL(person_id, '') FROM stakeholders WHERE id = ?`, e.StakeholderID).Scan(&person); err != nil {
			return err
		}
		if !allSodOK(append([]Actor{a}, deciders...), e.requestedBy, requester, person) {
			return ErrSeparation
		}
		if err := s.requireEstablished(ctx, tx, a, e.StakeholderID); err != nil {
			return err
		}
		return s.markExerciseApproved(ctx, tx, id, canonSubject(a.Subject), approvalRef)
	})
	if err != nil {
		return nil, err
	}
	return ex, nil
}

// RejectExercise rejects a requested exercise.
func (s *Service) RejectExercise(ctx context.Context, a Actor, id string) (*Exercise, error) {
	ex, err := s.exerciseStep(ctx, a, id, ActExerciseApprove, "exercise.reject", nil, func(ctx context.Context, tx *sqlTx, e *exerciseRow, _ *grantRow) error {
		if e.Status != ExRequested {
			return conflict("only a requested exercise can be rejected (status is %s)", e.Status)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exercises SET status=?, updated_at=? WHERE id=?`, ExRejected, s.now().Unix(), id); err != nil {
			return err
		}
		return modapproval.Withdraw(ctx, tx, apExercise, id)
	})
	if err != nil {
		return nil, err
	}
	return ex, nil
}

// CancelExercise withdraws an exercise before payment. The requester, hr, finance and admin may.
func (s *Service) CancelExercise(ctx context.Context, a Actor, id string) (*Exercise, error) {
	e0, err := s.loadExercise(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	f, err := s.selfFact(ctx, s.db, a, e0.StakeholderID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeRequest(ctx, a, f, "exercise:"+id); err != nil {
		return nil, err
	}
	err = s.txAudit(ctx, a, "exercise.cancel", "exercise:"+id, nil, func(ctx context.Context, tx *sqlTx) error {
		e, err := s.loadExercise(ctx, tx, id)
		if err != nil {
			return err
		}
		if e.Status != ExRequested && e.Status != ExApproved {
			return conflict("an exercise can be cancelled before its payment is recorded; after that, issue the shares or record the refund (status is %s)", e.Status)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exercises SET status=?, updated_at=? WHERE id=?`, ExCancelled, s.now().Unix(), id); err != nil {
			return err
		}
		return modapproval.Withdraw(ctx, tx, apExercise, id)
	})
	if err != nil {
		return nil, err
	}
	return s.GetExercise(ctx, a, id)
}

// PaymentInput records the payment received for an exercise.
type PaymentInput struct {
	AmountMinor int64  `json:"amount_minor"`
	PaidOn      string `json:"paid_on"`
	Reference   string `json:"reference"`
}

// RecordPayment records the exercise price received. The amount must equal the amount due
// (partial and net/cashless exercises are not modelled). finance or admin, not the requester.
func (s *Service) RecordPayment(ctx context.Context, a Actor, id string, in PaymentInput) (*Exercise, error) {
	d, err := parseDate(in.PaidOn)
	if err != nil {
		return nil, err
	}
	if d.After(s.now().UTC()) {
		return nil, invalid("paid_on cannot be in the future")
	}
	if err := validLine("reference", in.Reference, 200, false); err != nil {
		return nil, err
	}
	ex, err := s.exerciseStep(ctx, a, id, ActExercisePay, "exercise.payment", []string{FieldPaymentRef}, func(ctx context.Context, tx *sqlTx, e *exerciseRow, g *grantRow) error {
		if e.Status != ExApproved {
			return conflict("payment is recorded on an approved exercise (status is %s)", e.Status)
		}
		if in.AmountMinor != e.DueMinor {
			return conflict("the amount due is %s %s; partial and net exercises are not modelled", FormatMinor(e.DueMinor, e.Currency), e.Currency)
		}
		var person string
		if err := tx.QueryRowContext(ctx, `SELECT IFNULL(person_id, '') FROM stakeholders WHERE id = ?`, e.StakeholderID).Scan(&person); err != nil {
			return err
		}
		if !sodOK(a, e.requestedBy, person) {
			return ErrSeparation
		}
		if err := s.requireEstablished(ctx, tx, a, e.StakeholderID); err != nil {
			return err
		}
		// money that could never become shares is not recorded as paid: it goes back
		if g.Status != GrantActive {
			return conflict("the grant is %s: it can no longer be exercised; return the money", g.Status)
		}
		if end := windowEnd(&g.Grant); in.PaidOn > end {
			return conflict("the exercise window ended on %s, before this payment: return the money", end)
		}
		open, err := s.unpaidVested(ctx, tx, &g.Grant)
		if err != nil {
			return err
		}
		if open < e.Quantity {
			return conflict("only %s is vested and not exercised or paid for: return the money", open)
		}
		// past the window the pool counts these units as free, and may have granted them again
		if end := windowEnd(&g.Grant); s.today() > end {
			avail, err := s.poolAvailable(ctx, tx, g.PlanID, s.today(), "")
			if err != nil {
				return err
			}
			if avail < e.Quantity {
				return conflict("the exercise window ended on %s and the plan no longer has %s available (it has %s): return the money", end, e.Quantity, avail)
			}
		}
		var ref any
		if in.Reference != "" {
			if ref, err = s.keys.Seal(in.Reference, id+":payment_ref"); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE exercises SET status=?, paid_minor=?, paid_on=?, payment_by=?, sens_payment_ref=?, updated_at=? WHERE id=?`,
			ExPaid, in.AmountMinor, in.PaidOn, canonSubject(a.Subject), ref, s.now().Unix(), id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ex, nil
}

// unpaidVested is what has vested today and is neither exercised nor paid for.
func (s *Service) unpaidVested(ctx context.Context, q querier, g *Grant) (Qty, error) {
	in, err := s.vestInputFor(ctx, q, g, s.today())
	if err != nil {
		return 0, err
	}
	vested, err := Vested(in)
	if err != nil {
		return 0, err
	}
	paid, err := paidQty(ctx, q, g.ID)
	return max(vested-g.Exercised-paid, 0), err
}

// RefundInput records that the money of a paid exercise was returned.
type RefundInput struct {
	RefundedOn string `json:"refunded_on"`
}

// RecordRefund records that the payment of an exercise was returned in full, and closes the
// exercise: nothing is issued. The service moves no money. It is the only way a paid exercise ends
// other than IssueShares. finance or admin, not the requester or the holder.
func (s *Service) RecordRefund(ctx context.Context, a Actor, id string, in RefundInput) (*Exercise, error) {
	d, err := parseDate(in.RefundedOn)
	if err != nil {
		return nil, err
	}
	if d.After(s.now().UTC()) {
		return nil, invalid("refunded_on cannot be in the future")
	}
	return s.exerciseStep(ctx, a, id, ActExercisePay, "exercise.refund", nil, func(ctx context.Context, tx *sqlTx, e *exerciseRow, _ *grantRow) error {
		if e.Status != ExPaid {
			return conflict("a refund is recorded on a paid exercise whose shares are not issued (status is %s)", e.Status)
		}
		if in.RefundedOn < e.PaidOn {
			return invalid("refunded_on cannot be before the payment (%s)", e.PaidOn)
		}
		var person string
		if err := tx.QueryRowContext(ctx, `SELECT IFNULL(person_id, '') FROM stakeholders WHERE id = ?`, e.StakeholderID).Scan(&person); err != nil {
			return err
		}
		if !sodOK(a, e.requestedBy, person) {
			return ErrSeparation
		}
		_, err := tx.ExecContext(ctx, `UPDATE exercises SET status=?, refunded_on=?, refunded_by=?, updated_at=? WHERE id=?`,
			ExCancelled, in.RefundedOn, canonSubject(a.Subject), s.now().Unix(), id)
		return err
	})
}

// IssueShares completes an exercise: the shares go into the ledger and the grant's exercised
// count rises, in one transaction. The exercisable quantity and the class's authorised shares
// are checked again here. A payment made inside the exercise window can be issued after it. finance,
// admin or hr, never the requester and never the person who recorded the payment.
func (s *Service) IssueShares(ctx context.Context, a Actor, id string) (*Exercise, error) {
	ex, err := s.exerciseStep(ctx, a, id, ActExerciseIssue, "exercise.issue", nil, func(ctx context.Context, tx *sqlTx, e *exerciseRow, g *grantRow) error {
		if e.Status != ExPaid {
			return conflict("shares are issued after the payment is recorded (status is %s)", e.Status)
		}
		var person string
		if err := tx.QueryRowContext(ctx, `SELECT IFNULL(person_id, '') FROM stakeholders WHERE id = ?`, e.StakeholderID).Scan(&person); err != nil {
			return err
		}
		if !sodOK(a, e.requestedBy, person, e.paymentBy) {
			return ErrSeparation
		}
		if err := s.requireEstablished(ctx, tx, a, e.StakeholderID); err != nil {
			return err
		}
		if g.Status != GrantActive {
			return conflict("the grant is %s: it can no longer be exercised", g.Status)
		}
		st, err := s.stakeholder(ctx, tx, g.StakeholderID)
		if err != nil {
			return err
		}
		if st.Erased {
			return conflict("the stakeholder is erased")
		}
		today := s.today()
		if end := windowEnd(&g.Grant); today > end && e.PaidOn > end {
			return conflict("the exercise window ended on %s, before the payment: record the refund", end)
		}
		in, err := s.vestInputFor(ctx, tx, &g.Grant, today)
		if err != nil {
			return err
		}
		vested, err := Vested(in)
		if err != nil {
			return err
		}
		if vested-g.Exercised < e.Quantity {
			return conflict("only %s is vested and unexercised: if the shares cannot be issued, record the refund", max(vested-g.Exercised, 0))
		}
		p, err := s.getPlan(ctx, tx, g.PlanID)
		if err != nil {
			return err
		}
		ledID, err := s.appendLedger(ctx, tx, ledgerRow{entityID: g.EntityID, classID: p.ClassID, stakeholderID: g.StakeholderID, kind: "exercise", date: today,
			qty: e.Quantity, priceMinor: &g.StrikeMinor, currency: g.Currency, grantID: g.ID, exerciseID: id, by: canonSubject(a.Subject)})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE grants SET exercised = exercised + ?, updated_at = ? WHERE id = ?`, int64(e.Quantity), s.now().Unix(), g.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exercises SET status=?, issued_by=?, issued_on=?, ledger_id=?, updated_at=? WHERE id=?`, ExIssued, canonSubject(a.Subject), today, ledID, s.now().Unix(), id); err != nil {
			return err
		}
		return s.enqueue(ctx, tx, EventExerciseRecorded, map[string]any{
			"exercise_id": id, "grant_id": g.ID, "stakeholder_id": g.StakeholderID, "entity_id": g.EntityID, "recorded_on": today})
	})
	if err != nil {
		return nil, err
	}
	return ex, nil
}
