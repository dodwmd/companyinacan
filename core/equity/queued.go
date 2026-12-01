package equity

// Grants and exercises wait in can-core's approvals inbox (specs/076-equity-approvals). It is used
// only after UseCore: under can-core, with the people directory. Otherwise this service decides by
// itself, as before.
//
// Submitting a grant or requesting an exercise queues the record (core/modapproval) and nothing can
// approve it until the inbox has. Whoever voted there, and whoever a delegate voted for, is held to
// the rules of an approver here: the permission, a directory person, separation of duties.
//
//   - A grant is the board's. The inbox's approval is recorded, and a board member then approves the
//     grant here (ApproveGrant), so the recent sign-in the web UI asks for still holds.
//   - An exercise is approved by the inbox's decision itself.
//   - A rejection, cancellation or expiry changes no record: the event does not say who rejected, so
//     somebody this service allows to reject does that here. That reject step works at any time,
//     also while the request is open, and withdraws it.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/dodwmd/companyinacan/core/modapproval"
	"github.com/dodwmd/companyinacan/core/modclient"
)

// Approval types (modules/equity/module.yaml `approvals`).
const (
	apGrant    = "grant"
	apExercise = "exercise"
)

const approvalEvery = 15 * time.Second

// ErrApprovalsUnavailable means can-core could not say whether a voter may approve, so nothing was.
var ErrApprovalsUnavailable = errors.New("can-core cannot be reached, so the approval cannot be verified")

// errDecidedInCore refuses a decision that belongs to can-core's approvals inbox.
var errDecidedInCore = &ConflictError{Msg: "this is decided in the approvals inbox of the admin UI"}

// Core is what equity asks of can-core: approval requests, and whether a voter holds a permission.
type Core interface {
	modclient.Approvals
	Check(ctx context.Context, subject, permission string) (bool, error)
}

// UseCore has grants and exercises decided in can-core's approvals inbox. Call it before the service
// serves. It does nothing, and reports false, without a people directory: nobody could then check
// that a voter is not the holder.
func (s *Service) UseCore(c Core, log *slog.Logger) bool {
	if s.directory == nil {
		return false
	}
	s.core = c
	s.pump = &modapproval.Pump{Client: c, DB: s.db, Input: s.approvalInput, Reconcile: s.queueWaiting, Log: log, Now: func() time.Time { return s.now() }}
	return true
}

// SyncApprovals does one pass of the approval queue (the service does it on its own; tests call it).
func (s *Service) SyncApprovals(ctx context.Context) error {
	if s.pump == nil {
		return nil
	}
	return s.pump.Sync(ctx)
}

// awaitDecision runs in the transaction that makes a record wait. Whatever was asked before about the
// record is withdrawn, also without the inbox, so that an old vote can never approve what it did not
// see.
func (s *Service) awaitDecision(ctx context.Context, tx *sqlTx, kind, id string, version int64, requester string) error {
	if s.pump == nil {
		return modapproval.Withdraw(ctx, tx, kind, id)
	}
	_, err := modapproval.Enqueue(ctx, tx, kind, id, version, requester, "", s.now())
	return err
}

// askAgain voids what the inbox was asked, or answered, about a holder's waiting grants and
// exercises, because the holder record changed: the decision would be about somebody else. A request
// the inbox already turned down stays turned down.
func (s *Service) askAgain(ctx context.Context, tx *sqlTx, stakeholderID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT kind, item_id, version, requester FROM approval_queue q WHERE status NOT IN ('cancel', 'rejected') AND (
		(kind = 'grant' AND item_id IN (SELECT id FROM grants WHERE stakeholder_id = ?)) OR
		(kind = 'exercise' AND item_id IN (SELECT id FROM exercises WHERE stakeholder_id = ?)))`, stakeholderID, stakeholderID)
	if err != nil {
		return err
	}
	var open []modapproval.Row
	for rows.Next() {
		var r modapproval.Row
		if err := rows.Scan(&r.Kind, &r.ItemID, &r.Version, &r.Requester); err != nil {
			_ = rows.Close()
			return err
		}
		open = append(open, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, r := range open {
		if err := s.awaitDecision(ctx, tx, r.Kind, r.ItemID, r.Version, r.Requester); err != nil {
			return err
		}
	}
	return nil
}

// withdrawExercises withdraws the requests of the exercises matching where (a condition over
// exercises with one argument).
func withdrawExercises(ctx context.Context, q querier, where, arg string) error {
	rows, err := q.QueryContext(ctx, `SELECT item_id FROM approval_queue WHERE kind = 'exercise' AND status <> 'cancel' AND item_id IN (SELECT id FROM exercises WHERE `+where+`)`, arg)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		if err := modapproval.Withdraw(ctx, q, apExercise, id); err != nil {
			return err
		}
	}
	return nil
}

// InboxState says where a waiting record stands with the approvals inbox, for the web UI.
type InboxState struct {
	On           bool // the inbox decides
	Status, Note string
}

// MayApprove: this service's own approve step can work.
func (v InboxState) MayApprove() bool { return !v.On || v.Status == modapproval.Approved }

// InboxState reads the state of a record the caller has already been allowed to read.
func (s *Service) InboxState(ctx context.Context, kind, id string) (InboxState, error) {
	if s.pump == nil {
		return InboxState{}, nil
	}
	ctx, cancel := readCtx(ctx)
	defer cancel()
	row, found, err := modapproval.Get(ctx, s.db, kind, id)
	if !found {
		row.Status = modapproval.Queued
	}
	return InboxState{On: true, Status: row.Status, Note: row.Note}, err
}

// queueWaiting queues waiting records without a row (those from before the upgrade, or restored from
// a backup) and withdraws the rows of records that no longer wait.
func (s *Service) queueWaiting(ctx context.Context) error {
	const noRow = ` AND NOT EXISTS (SELECT 1 FROM approval_queue q WHERE q.status <> 'cancel' AND q.kind = ? AND q.item_id = t.id) ORDER BY t.created_at, t.id LIMIT 500`
	type item struct {
		kind, id, requester string
		version             int64
	}
	var items []item
	for _, w := range []struct{ kind, query string }{
		{apGrant, `SELECT t.id, t.version, COALESCE(NULLIF(t.submitted_by, ''), t.created_by) FROM grants t WHERE t.status = 'pending_approval'`},
		{apExercise, `SELECT t.id, 0, t.requested_by FROM exercises t WHERE t.status = 'requested'`},
	} {
		rows, err := s.db.QueryContext(ctx, w.query+noRow, w.kind)
		if err != nil {
			return err
		}
		for rows.Next() {
			it := item{kind: w.kind}
			if err := rows.Scan(&it.id, &it.version, &it.requester); err != nil {
				_ = rows.Close()
				return err
			}
			items = append(items, it)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, item_id FROM approval_queue q WHERE status <> 'cancel' AND (
		(kind = 'grant' AND NOT EXISTS (SELECT 1 FROM grants t WHERE t.id = q.item_id AND t.status = 'pending_approval')) OR
		(kind = 'exercise' AND NOT EXISTS (SELECT 1 FROM exercises t WHERE t.id = q.item_id AND t.status = 'requested'))) LIMIT 500`)
	if err != nil {
		return err
	}
	var gone []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.kind, &it.id); err != nil {
			_ = rows.Close()
			return err
		}
		gone = append(gone, it)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(items)+len(gone) == 0 {
		return nil
	}
	return s.tx(ctx, func(ctx context.Context, tx *sqlTx) error {
		for _, it := range gone {
			if err := modapproval.Withdraw(ctx, tx, it.kind, it.id); err != nil {
				return err
			}
		}
		for _, it := range items {
			// Looked at again inside the transaction: it may have been decided or asked meanwhile.
			still := `SELECT COUNT(*) FROM grants WHERE id = ? AND status = 'pending_approval'`
			if it.kind == apExercise {
				still = `SELECT COUNT(*) FROM exercises WHERE id = ? AND status = 'requested'`
			}
			var n int
			if err := tx.QueryRowContext(ctx, still, it.id).Scan(&n); err != nil {
				return err
			}
			_, found, err := modapproval.Get(ctx, tx, it.kind, it.id)
			if err != nil {
				return err
			}
			if n == 0 || found {
				continue
			}
			if err := s.awaitDecision(ctx, tx, it.kind, it.id, it.version, it.requester); err != nil {
				return err
			}
		}
		return nil
	})
}

// approvalInput is what can-core holds about a waiting record: its id and where to read it. No
// holder, quantity, price or name leaves equity (SPEC.md section 4.3, derived copies).
func (s *Service) approvalInput(ctx context.Context, row modapproval.Row) (modclient.ApprovalInput, bool, error) {
	var in modclient.ApprovalInput
	ctx, cancel := readCtx(ctx)
	defer cancel()
	var path, holder string
	var made []string
	switch row.Kind {
	case apGrant:
		g, err := s.loadGrant(ctx, s.db, row.ItemID)
		if errors.Is(err, ErrNotFound) || (err == nil && g.Status != GrantPending) {
			return in, false, nil
		}
		if err != nil {
			return in, false, err
		}
		in.Title, path, holder = "Option grant "+g.ID, "/company/grants/"+g.ID, g.StakeholderID
		made = append([]string{g.createdBy, g.submittedBy}, g.editedBy...)
	case apExercise:
		e, err := s.loadExercise(ctx, s.db, row.ItemID)
		if errors.Is(err, ErrNotFound) || (err == nil && e.Status != ExRequested) {
			return in, false, nil
		}
		if err != nil {
			return in, false, err
		}
		in.Title, path, holder = "Exercise request "+e.ID, "/company/exercises/"+e.ID, e.StakeholderID
		made = []string{e.requestedBy}
	default:
		return in, false, nil
	}
	// The inbox does not offer these the decision, and takes a policy's fallback when nobody else
	// could decide. The rules are applied to the voters again when the decision arrives, so a holder
	// whose account is not known here is refused then.
	accounts, err := s.holderAccounts(ctx, holder)
	if err != nil {
		return in, false, err
	}
	in.Exclude = modapproval.Accounts(append(accounts, made...)...)
	if len(in.Exclude) > modapproval.MaxExclude {
		in.Exclude = in.Exclude[:modapproval.MaxExclude]
	}
	in.Payload, err = json.Marshal(map[string]string{"module_path": path})
	return in, true, err
}

// maxHolderLookups bounds the directory calls made to find a holder's account (the directory limits
// requests per token).
const maxHolderLookups = 20

// holderAccounts is the holder's account where this service can know it. The directory does not say
// which account a person has, only which person an account is: so the accounts equity has recorded
// (those who approved, confirmed, wrote or requested something, approvers first) are asked about. A
// lookup that fails only means the account is not excluded in the inbox.
func (s *Service) holderAccounts(ctx context.Context, stakeholderID string) ([]string, error) {
	var person sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT person_id FROM stakeholders WHERE id = ?`, stakeholderID).Scan(&person); err != nil {
		return nil, err
	}
	if person.String == "" || s.directory == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT account FROM (
		SELECT value AS account, 1 AS pri FROM grants, json_each(grants.inbox_approvers)
		UNION ALL SELECT approved_by, 1 FROM grants
		UNION ALL SELECT requested_by, 2 FROM exercises WHERE stakeholder_id = ?
		UNION ALL SELECT person_verified_by, 3 FROM stakeholders
		UNION ALL SELECT approved_by, 4 FROM exercises
		UNION ALL SELECT person_linked_by, 5 FROM stakeholders
		UNION ALL SELECT created_by, 6 FROM stakeholders
		UNION ALL SELECT submitted_by, 7 FROM grants
		UNION ALL SELECT requested_by, 8 FROM exercises)
		WHERE account LIKE 'user:%' GROUP BY account ORDER BY MIN(pri), account LIMIT ?`, stakeholderID, maxHolderLookups)
	if err != nil {
		return nil, err
	}
	var known []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			_ = rows.Close()
			return nil, err
		}
		known = append(known, a)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var out []string
	for _, a := range known {
		if p, err := s.personFor(ctx, a); err == nil && p == person.String {
			out = append(out, a)
		}
	}
	return out, nil
}

// inboxVoters is who approved a request, as the signed event named them.
type inboxVoters struct {
	Approvers  []string `json:"approvers"`
	OnBehalfOf []string `json:"on_behalf_of,omitempty"`
}

// vet holds the voters of an approval to the rules of an approver: whoever voted holds perm now, and
// everyone, delegators too, is a directory person. refusal says why the vote does not count; err means
// that cannot be known now. It calls other services: never inside a transaction.
func (s *Service) vet(ctx context.Context, perm string, v inboxVoters) (actors []Actor, refusal string, err error) {
	if len(v.Approvers) == 0 {
		return nil, "the decision named no approver", nil
	}
	for _, x := range v.Approvers {
		if !modapproval.IsAccount(x) {
			return nil, "an approver has no account", nil
		}
		ok, err := s.core.Check(ctx, x, perm)
		if err != nil {
			return nil, "", errors.Join(ErrApprovalsUnavailable, err)
		}
		if !ok {
			return nil, "an approver does not hold " + perm, nil
		}
	}
	for _, x := range append(append([]string{}, v.Approvers...), v.OnBehalfOf...) {
		a, err := s.approver(ctx, x)
		if errors.Is(err, ErrIdentityRequired) {
			return nil, "an approver, or someone a delegate voted for, is not a person in the directory", nil
		}
		if err != nil {
			return nil, "", err
		}
		actors = append(actors, a)
	}
	return actors, "", nil
}

func allSodOK(actors []Actor, others ...string) bool {
	for _, a := range actors {
		if !sodOK(a, others...) {
			return false
		}
	}
	return true
}

const refusedSoD = "separation of duties: an approver, or someone a delegate voted for, made, requested or holds this record"

// engineVote is an inbox approval vetted just before the step here that applies it. err is why there
// is none to apply.
type engineVote struct {
	row    modapproval.Row
	actors []Actor
	err    error
}

// inboxVote loads and vets the recorded approval of a record.
func (s *Service) inboxVote(ctx context.Context, kind, id, perm string) engineVote {
	row, found, err := modapproval.Get(ctx, s.db, kind, id)
	switch {
	case err != nil:
		return engineVote{err: err}
	case !found:
		return engineVote{err: errDecidedInCore}
	case row.Status == modapproval.Rejected:
		return engineVote{err: conflict("the approvals inbox did not approve this (%s): reject it here and ask again", row.Note)}
	case row.Status != modapproval.Approved:
		return engineVote{err: errDecidedInCore}
	}
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT voters FROM approval_queue WHERE ref = ?`, row.Ref).Scan(&raw); err != nil {
		return engineVote{err: err}
	}
	var v inboxVoters
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return engineVote{err: err}
	}
	actors, refusal, err := s.vet(ctx, perm, v)
	if err != nil {
		return engineVote{err: err}
	}
	if refusal != "" {
		return engineVote{err: conflict("the inbox's approval no longer counts: %s", refusal)}
	}
	return engineVote{row: row, actors: actors}
}

// stillHolds checks, in the transaction that approves, that the vetted request is still the record's.
func (v engineVote) stillHolds(ctx context.Context, tx *sqlTx, kind, id string) error {
	if v.err != nil {
		return v.err
	}
	row, found, err := modapproval.Get(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if !found || row.Ref != v.row.Ref || row.Status != modapproval.Approved {
		return errDecidedInCore
	}
	return nil
}

// markExerciseApproved records the approval of a requested exercise and closes its request.
func (s *Service) markExerciseApproved(ctx context.Context, tx *sqlTx, id, approver, approvalRef string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE exercises SET status=?, approved_by=?, approval_ref=?, updated_at=? WHERE id=?`, ExApproved, approver, approvalRef, s.now().Unix(), id); err != nil {
		return err
	}
	return modapproval.Withdraw(ctx, tx, apExercise, id)
}

// CanEventHandler handles the events can-core delivers to this module (manifest `subscribes`).
// The people module's events only record who is leaving (leavers.go), with or without the inbox.
func (s *Service) CanEventHandler() func(context.Context, modclient.Event) error {
	return func(ctx context.Context, ev modclient.Event) error {
		switch ev.Type {
		case evStatusChanged, evOffboarded, evPersonErased:
			return s.applyPersonEvent(ctx, ev)
		}
		d, ok := modapproval.Decode(ev)
		if !ok || s.pump == nil || (d.Type != apGrant && d.Type != apExercise) {
			return nil // not ours: nothing to retry
		}
		return s.applyDecision(ctx, d)
	}
}

// openRequest is the row a decision answers: of the same type and request, and not yet decided.
func openRequest(ctx context.Context, q modapproval.DB, d modapproval.Decision) (modapproval.Row, bool, error) {
	row, found, err := modapproval.ByRef(ctx, q, d.Ref)
	if err != nil || !found || row.Kind != d.Type || (row.ApprovalID != "" && row.ApprovalID != d.ApprovalID) ||
		row.Status == modapproval.Approved || row.Status == modapproval.Rejected {
		return row, false, err
	}
	return row, true, nil
}

// applyDecision records the inbox's decision, and approves an exercise by it. A decision about a
// request that was withdrawn or replaced matches no row and changes nothing. An error makes can-core
// deliver again: used while the directory or the permission check cannot answer.
func (s *Service) applyDecision(ctx context.Context, d modapproval.Decision) error {
	switch d.Outcome {
	case "approved", "rejected", "cancelled", "expired":
	default:
		return nil
	}
	if _, open, err := openRequest(ctx, s.db, d); err != nil || !open {
		return err
	}
	voters := inboxVoters{Approvers: d.Approvers, OnBehalfOf: d.OnBehalfOf}
	var actors []Actor
	var refusal string
	switch d.Outcome {
	case "approved":
		perm := permApprove
		if d.Type == apGrant {
			perm = permBoard
		}
		var err error
		if actors, refusal, err = s.vet(ctx, perm, voters); err != nil {
			return err
		}
	case "rejected":
		refusal = "turned down in the approvals inbox"
	default:
		refusal = "the request was " + d.Outcome + " in the approvals inbox"
	}
	core := Actor{Subject: "can-core"}
	return s.tx(ctx, func(ctx context.Context, tx *sqlTx) error {
		row, open, err := openRequest(ctx, tx, d)
		if err != nil || !open {
			return err
		}
		resource := "grant:" + row.ItemID
		if row.Kind == apExercise {
			resource = "exercise:" + row.ItemID
		}
		settle := func(status, note string) error {
			if err := modapproval.Settle(ctx, tx, row.Ref, status, note); err != nil {
				return err
			}
			b, err := json.Marshal(voters)
			if err != nil {
				return err
			}
			if status != modapproval.Approved {
				b = nil
			}
			_, err = tx.ExecContext(ctx, `UPDATE approval_queue SET voters = ?, approval_id = ? WHERE ref = ?`, string(b), d.ApprovalID, row.Ref)
			return err
		}
		refuse := func(why, action string) error {
			if err := settle(modapproval.Rejected, why); err != nil {
				return err
			}
			return s.auditIn(ctx, tx, core, row.Kind+"."+action, resource, nil)
		}
		// chain is who may not have approved; holder is the stakeholder whose record must be confirmed.
		var chain []string
		var holder string
		switch row.Kind {
		case apGrant:
			g, err := s.loadGrant(ctx, tx, row.ItemID)
			if errors.Is(err, ErrNotFound) || (err == nil && g.Status != GrantPending) {
				return modapproval.Drop(ctx, tx, row.Ref)
			}
			if err != nil {
				return err
			}
			holder, chain = g.StakeholderID, append([]string{g.createdBy, g.submittedBy}, g.editedBy...)
		case apExercise:
			e, err := s.loadExercise(ctx, tx, row.ItemID)
			if errors.Is(err, ErrNotFound) || (err == nil && e.Status != ExRequested) {
				return modapproval.Drop(ctx, tx, row.Ref)
			}
			if err != nil {
				return err
			}
			holder, chain = e.StakeholderID, []string{e.requestedBy}
		}
		if refusal != "" {
			action := "inbox_" + d.Outcome
			if d.Outcome == "approved" {
				action = "inbox_approval_refused"
			}
			return refuse(refusal, action)
		}
		var person sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT person_id FROM stakeholders WHERE id = ?`, holder).Scan(&person); err != nil {
			return err
		}
		if !allSodOK(actors, append(chain, row.Requester, person.String)...) {
			return refuse(refusedSoD, "inbox_approval_refused")
		}
		// The event lists approvers in the order they voted: the last one's vote decided.
		final := actors[len(voters.Approvers)-1]
		if row.Kind == apGrant {
			if err := settle(modapproval.Approved, ""); err != nil {
				return err
			}
			return s.auditIn(ctx, tx, final, "grant.inbox_approved", resource, nil)
		}
		err = s.requireEstablished(ctx, tx, core, holder)
		if errors.Is(err, ErrConflict) {
			// Kept: the exercise's approve step applies it once the holder is confirmed.
			if err := settle(modapproval.Approved, "could not be applied: "+err.Error()); err != nil {
				return err
			}
			return s.auditIn(ctx, tx, core, "exercise.inbox_approval_not_applied", resource, nil)
		}
		if err != nil {
			return err
		}
		if err := s.markExerciseApproved(ctx, tx, row.ItemID, final.Subject, d.ApprovalID); err != nil {
			return err
		}
		return s.auditIn(ctx, tx, final, "exercise.approve", resource, nil)
	})
}
