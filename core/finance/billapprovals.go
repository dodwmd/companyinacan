package finance

// Supplier bills and can-core's approval engine (approval type `bill`, specs/074-supplier-bills). Bills go
// the way purchase orders do (queued.go, specs/070-approvals-inbox): a person asks, the request waits in
// approval_queue until can-core takes it, and the engine's signed decision applies the approval.

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/dodwmd/companyinacan/core/modapproval"
)

const apBill = "bill"

// RequestBillApproval asks the engine to approve a draft bill. Asking again for the same version while the
// request waits returns it. The caller is the requester and cannot be the one who approves; nor can anyone
// who created or edited the bill. If can-core cannot be reached the request stays queued, nothing is
// approved and the caller is told.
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
		if b.POID != nil {
			if _, err := s.matchPO(ctx, tx, &Principal{}, *b.POID, b.VendorID); err != nil {
				return err
			}
		}
		row, found, err := modapproval.Get(ctx, tx, apBill, strconv.FormatInt(id, 10))
		if err != nil {
			return err
		}
		if found && row.Version == b.Version && row.Status != modapproval.Rejected {
			ref = row.Ref
			return nil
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

// involved lists everyone who created or edited the bill.
func (b *Bill) involved() []string { return append([]string{b.CreatedBy}, b.editors...) }
