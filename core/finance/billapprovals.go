package finance

// Supplier bills and can-core's approval engine (approval type `bill`, specs/074-supplier-bills). Bills go
// the way purchase orders do (queued.go, specs/070-approvals-inbox): a person asks, the request waits in
// approval_queue until can-core takes it, and the engine's signed decision applies the approval.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/dodwmd/companyinacan/core/modapproval"
)

const apBill = "bill"

// RequestBillApproval asks the engine to approve a draft bill. Asking again for the same version while the
// request waits returns it. The caller is the requester and cannot be the one who approves; nor can anyone
// who created or edited the bill, or asked before: somebody else asking while a request is open is recorded
// too, and if can-core would still let them decide, the request is replaced by one that does not. If
// can-core cannot be reached the request stays queued, nothing is approved and the caller is told.
func (s *Store) RequestBillApproval(ctx context.Context, a *Principal, id int64) (*CoreApproval, error) {
	if s.pump == nil {
		return nil, fmt.Errorf("%w: approvals through can-core are not configured on this installation", ErrConflict)
	}
	if !a.Can(PermWrite) {
		return nil, ErrForbidden
	}
	var ref string
	_, err := s.withBill(ctx, a, id, nil, func(tx *sql.Tx, b *Bill) error {
		if b.Status != BillDraft {
			return fmt.Errorf("%w: only a draft needs approval (the bill is %s)", ErrConflict, b.Status)
		}
		if ok, err := poStands(ctx, tx, b); err != nil {
			return err
		} else if !ok {
			return errBillPOGone
		}
		row, found, err := modapproval.Get(ctx, tx, apBill, strconv.FormatInt(id, 10))
		if err != nil {
			return err
		}
		open := found && row.Version == b.Version && row.Status != modapproval.Rejected
		same := func(x string) bool { return sameSubject(x, a.Subject) }
		excluded := slices.ContainsFunc(b.mayNotApprove(), same) || (open && same(row.Requester))
		asked := slices.ContainsFunc(b.askers, same)
		if !asked {
			if !excluded && b.tooManyToExclude(a.Subject) {
				return errBillTooManyHands
			}
			list, err := json.Marshal(append(b.askers, a.Subject))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE bills SET askers = ? WHERE id = ?`, string(list), id); err != nil {
				return err
			}
		}
		if open {
			ref = row.Ref
			// A request already in can-core's inbox does not exclude somebody new.
			if !excluded && row.Status == modapproval.Pending && modapproval.IsAccount(a.Subject) {
				if ref, err = modapproval.Enqueue(ctx, tx, apBill, row.ItemID, row.Version, row.Requester, "", s.now()); err != nil {
					return err
				}
			}
			if asked {
				return nil
			}
			return s.audit(ctx, tx, a.Subject, "bill.approval_request", fmt.Sprint(id), map[string]any{})
		}
		ref, err = modapproval.Enqueue(ctx, tx, apBill, strconv.FormatInt(id, 10), b.Version, a.Subject, "", s.now())
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, a.Subject, "bill.approval_request", fmt.Sprint(id), map[string]any{})
	})
	if err != nil {
		return nil, err
	}
	row, err := s.pump.SendRef(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("%w: %v (the request is queued and will be sent)", ErrApprovalsUnavailable, err)
	}
	if row.Status == modapproval.Refused {
		return nil, invalid("approval", "can-core refused the approval request: %s", row.Note)
	}
	return &CoreApproval{ApprovalID: row.ApprovalID, Status: row.Status}, nil
}

// reaskIfNowOver runs after a bill was recorded or changed. If that took its order over what was ordered,
// the requests other bills of the order have open did not say so: they are withdrawn and asked again, so
// that no approver decides on stale information. A decision on a withdrawn request is ignored.
func (s *Store) reaskIfNowOver(ctx context.Context, tx *sql.Tx, poID *int64, wasOver bool, changed int64) error {
	if s.pump == nil || poID == nil || wasOver {
		return nil
	}
	over, err := orderOver(ctx, tx, poID)
	if err != nil || !over {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.item_id, q.version, q.requester FROM approval_queue q JOIN bills b ON q.item_id = CAST(b.id AS TEXT)
		WHERE q.kind = ? AND q.status IN (?, ?, ?) AND b.po_id = ? AND b.status = 'draft' AND b.id <> ?`,
		apBill, modapproval.Queued, modapproval.Pending, modapproval.Refused, *poID, changed)
	if err != nil {
		return err
	}
	var open []modapproval.Row
	for rows.Next() {
		var r modapproval.Row
		if err := rows.Scan(&r.ItemID, &r.Version, &r.Requester); err != nil {
			_ = rows.Close()
			return err
		}
		open = append(open, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, r := range open {
		if _, err := modapproval.Enqueue(ctx, tx, apBill, r.ItemID, r.Version, r.Requester, "", s.now()); err != nil {
			return err
		}
		if err := s.audit(ctx, tx, "system", "bill.approval_reasked", r.ItemID, map[string]any{"reason": "over_purchase_order"}); err != nil {
			return err
		}
	}
	return nil
}

// involved lists everyone who created or edited the bill.
func (b *Bill) involved() []string { return append([]string{b.CreatedBy}, b.editors...) }

// mayNotApprove lists everyone who created, edited or asked about the bill.
func (b *Bill) mayNotApprove() []string { return append(b.involved(), b.askers...) }

// tooManyToExclude says whether adding subject would leave more people who may not approve than
// can-core can be told about. Leaving some out would let them approve, so the change is refused.
func (b *Bill) tooManyToExclude(subject string) bool {
	before := len(modapproval.Accounts(b.mayNotApprove()...))
	after := len(modapproval.Accounts(append(b.mayNotApprove(), subject)...))
	return after > before && after > modapproval.MaxExclude
}

var errBillTooManyHands = fmt.Errorf("%w: %d people have already changed or asked about this bill, as many as an approval can exclude: one of them can carry on, or cancel it and record it again",
	ErrConflict, modapproval.MaxExclude)
