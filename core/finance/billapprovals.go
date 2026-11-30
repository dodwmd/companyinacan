package finance

// Supplier bills and can-core's approval engine (approval type `bill`, specs/074-supplier-bills),
// in the shape specs/070-approvals-inbox gives purchase orders: a person asks, the engine's signed
// decision applies the approval, and the module's own approve route decides nothing.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
)

const apBill = "bill"

// ErrBillDecidedInCore refuses an approval that belongs to can-core's approval engine.
var ErrBillDecidedInCore = fmt.Errorf("%w: bills are decided by can-core's approval engine, not here", ErrConflict)

func billRef(id int64) string { return apBill + ":" + strconv.FormatInt(id, 10) }

// ApprovalsByCore says whether can-core's engine is wired (the module runs installed).
func (s *Store) ApprovalsByCore() bool { return s.core != nil }

// RequestBillApproval asks can-core to approve a draft bill. Asking again for the same version while the
// request is pending returns it; after a rejection, or after the bill was edited, a new request is opened.
// The caller is the requester. If can-core cannot be reached nothing is recorded and nothing is approved.
func (s *Store) RequestBillApproval(ctx context.Context, a *Principal, id int64) (*CoreApproval, error) {
	if s.core == nil {
		return nil, fmt.Errorf("%w: approvals through can-core are not configured on this installation", ErrConflict)
	}
	if !a.Can(PermWrite) {
		return nil, ErrForbidden
	}
	if !canSubjectRe.MatchString(a.Subject) {
		return nil, invalid("approval", "requesting an approval through can-core needs a signed-in person: use a personal access token, not the bootstrap or a service token")
	}
	b, err := s.GetBill(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if b.Status != BillDraft {
		return nil, fmt.Errorf("%w: only a draft needs approval (the bill is %s)", ErrConflict, b.Status)
	}
	if b.PurchaseOrder != nil && b.PurchaseOrder.Status != PoApproved && b.PurchaseOrder.Status != PoReceived {
		return nil, fmt.Errorf("%w: the bill's purchase order is %s: edit the bill", ErrConflict, b.PurchaseOrder.Status)
	}
	ref := billRef(id)
	prev, found, err := s.coreRow(ctx, ref)
	if err != nil {
		return nil, err
	}
	if found && prev.version == b.Version && prev.status == "pending" {
		return &CoreApproval{ApprovalID: prev.approvalID, Status: prev.status}, nil
	}
	attempt := prev.attempt + 1
	// Ids, dates and amounts only: no vendor name, supplier number or free text.
	payload := map[string]string{"currency": b.Currency, "due_date": b.DueDate, "module_path": fmt.Sprintf("/bills/%d", id)}
	if m := b.PurchaseOrder; m != nil {
		payload["purchase_order"] = m.Number
		if m.Over {
			payload["over_purchase_order"] = "yes"
		}
	}
	pj, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ap, err := s.core.CreateApproval(ctx, modclient.ApprovalInput{
		Type: apBill, Requester: a.Subject, Ref: ref, Title: fmt.Sprintf("Supplier bill %d", id), Amount: b.TotalMinor, Payload: pj,
		Key: fmt.Sprintf("%s:%d:v%d:n%d", ref, b.CreatedAt.Unix(), b.Version, attempt),
	})
	switch {
	case errors.Is(err, modclient.ErrApprovalRefused):
		return nil, invalid("approval", "can-core refused the approval request: %v", err)
	case err != nil:
		return nil, fmt.Errorf("%w: %v", ErrApprovalsUnavailable, err)
	}
	if ap.Status != "pending" && ap.Status != "approved" {
		return nil, invalid("approval", "can-core answered status %q", ap.Status)
	}
	// Recorded as pending whatever the answer says: only the signed decision, which names the
	// approvers, approves a bill.
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.loadBill(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if cur.Version != b.Version {
			return ErrVersionMismatch
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_approvals (ref, approval_id, version, attempt, status, requested_by, created_at) VALUES (?,?,?,?,'pending',?,?)
			ON CONFLICT (ref) DO UPDATE SET approval_id = excluded.approval_id, version = excluded.version, attempt = excluded.attempt, status = excluded.status,
			requested_by = excluded.requested_by, created_at = excluded.created_at, decided_at = NULL`,
			ref, ap.ID, b.Version, attempt, a.Subject, ts(s.now())); err != nil {
			return err
		}
		return s.audit(ctx, tx, a.Subject, "bill.approval_request", fmt.Sprint(id), map[string]any{"approval_id": ap.ID})
	})
	if err != nil {
		return nil, err
	}
	return &CoreApproval{ApprovalID: ap.ID, Status: "pending"}, nil
}

// withdrawBillApproval takes a request about content that no longer exists out of can-core's inbox. It
// is a courtesy to the approvers, done after the change is committed and without failing it: a decision
// about an edited or cancelled bill is refused anyway (recordBillDecision).
func (s *Store) withdrawBillApproval(ctx context.Context, id int64) {
	if s.core == nil {
		return
	}
	row, found, err := s.coreRow(ctx, billRef(id))
	if err != nil || !found || row.status != "pending" {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.core.CancelApproval(cctx, row.approvalID, "the bill was edited or cancelled"); err != nil {
		slog.Default().Warn("finance: could not withdraw a bill's approval request", "approval", row.approvalID, "error", err)
	}
}

// recordBillDecision applies the engine's decision. Unknown requests and requests no longer pending (a
// redelivery) are ignored. An approval is applied only to the draft version that was asked about, and
// only when it names approvers none of whom asked for, created or edited the bill. Anything else leaves
// the draft, marked rejected, from where approval can be asked again.
func (s *Store) recordBillDecision(ctx context.Context, approvalID, outcome string, approvers []string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var ref, requester string
		var version int64
		err := tx.QueryRowContext(ctx, `SELECT ref, requested_by, version FROM core_approvals WHERE approval_id = ? AND status = 'pending' AND ref LIKE 'bill:%'`, approvalID).
			Scan(&ref, &requester, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(ref, apBill+":"), 10, 64)
		if err != nil {
			return err
		}
		settle := func(status, why string) error {
			if _, err := tx.ExecContext(ctx, `UPDATE core_approvals SET status = ?, decided_at = ? WHERE approval_id = ? AND status = 'pending'`, status, ts(s.now()), approvalID); err != nil {
				return err
			}
			detail := map[string]any{"approval_id": approvalID, "approvers": approvers}
			if why != "" {
				detail["not_applied"] = why
			}
			return s.audit(ctx, tx, "can-core", "bill.approval_"+status, strconv.FormatInt(id, 10), detail)
		}
		if outcome != "approved" {
			return settle("rejected", "")
		}
		b, err := s.loadBill(ctx, tx, &Principal{}, id)
		if errors.Is(err, ErrNotFound) {
			return settle("rejected", "the bill is gone")
		}
		if err != nil {
			return err
		}
		if b.Status != BillDraft || b.Version != version {
			return settle("rejected", "the bill changed after approval was asked")
		}
		involved := append([]string{requester, b.CreatedBy}, b.editors...)
		if len(approvers) == 0 || slices.ContainsFunc(approvers, func(x string) bool {
			return x == "" || slices.ContainsFunc(involved, func(y string) bool { return sameSubject(x, y) })
		}) {
			return settle("rejected", "separation of duties: an approver also requested, created or edited this bill, or none was named")
		}
		if err := s.applyBillApproval(ctx, tx, b, approvers[0]); err != nil {
			// A rule the bill breaks now (its order was cancelled) is final; applyBillApproval changes
			// nothing before it fails with one. A database failure is returned so that can-core delivers again.
			var inv *InvalidError
			if errors.Is(err, ErrConflict) || errors.As(err, &inv) {
				return settle("rejected", err.Error())
			}
			return err
		}
		return settle("approved", "")
	})
}
