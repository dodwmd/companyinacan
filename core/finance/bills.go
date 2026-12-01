package finance

// Supplier bills (accounts payable, specs/074-supplier-bills): what a supplier asks to be paid, matched
// to a purchase order where there is one, approved, and then recorded as paid. Nothing here moves money.
//
// Approval. Standalone, a finance.approve holder who neither created nor edited the bill approves it.
// With can-core, can-core's approval engine decides (billapprovals.go).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dodwmd/companyinacan/core/modapproval"
)

// Bill statuses.
const (
	BillDraft     = "draft"
	BillApproved  = "approved"
	BillPaid      = "paid"
	BillCancelled = "cancelled"
)

var billStatuses = []string{BillDraft, BillApproved, BillPaid, BillCancelled}

const (
	maxSupplierNumber = 100
	// billDueDays is how far ahead "due soon" looks by default.
	billDueDays = 14
	// maxPayables bounds each list of the due and overdue view.
	maxPayables = 200
)

// Bill is a supplier's invoice to the company.
type Bill struct {
	ID             int64          `json:"id"`
	VendorID       int64          `json:"vendor_id"`
	SupplierNumber string         `json:"supplier_number"`
	POID           *int64         `json:"po_id"`
	Status         string         `json:"status"`
	Currency       string         `json:"currency"`
	Project        string         `json:"project"`
	BillDate       string         `json:"bill_date"`
	DueDate        string         `json:"due_date"`
	Lines          []Line         `json:"lines"`
	SubtotalMinor  int64          `json:"subtotal_minor"`
	TaxMinor       int64          `json:"tax_minor"`
	RoundingMinor  int64          `json:"rounding_minor"`
	TotalMinor     int64          `json:"total_minor"`
	Notes          string         `json:"notes"`
	Attachment     *Receipt       `json:"attachment"`
	VendorSnapshot *PartySnapshot `json:"vendor_snapshot"`
	CreatedBy      string         `json:"created_by"`
	ApprovedBy     *string        `json:"approved_by"`
	ApprovedAt     *time.Time     `json:"approved_at"`
	PaidOn         *string        `json:"paid_on"`
	PaidMethod     string         `json:"paid_method"`
	PaidReference  string         `json:"paid_reference"`
	PaidBy         *string        `json:"paid_by"`
	CancelReason   string         `json:"cancel_reason"`
	Version        int64          `json:"version"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	// Filled by GetBill and the writes, not by lists.
	PurchaseOrder *POMatch `json:"purchase_order,omitempty"`
	// SimilarBills are other live bills of the vendor with the same date, currency and total under
	// another number: worth a look before approving.
	SimilarBills []int64 `json:"similar_bills,omitempty"`
	// Approval is where a draft stands with can-core: "" or a modapproval status (queued, pending, refused,
	// and approved or rejected for a decision not applied).
	Approval string `json:"approval,omitempty"`
	editors  []string
	askers   []string // everyone who asked for its approval
}

// POMatch compares a purchase order with everything billed against it.
type POMatch struct {
	ID         int64  `json:"id"`
	Number     string `json:"number"`
	Status     string `json:"status"`
	Currency   string `json:"currency"`
	TotalMinor int64  `json:"total_minor"`
	// BilledMinor sums the bills against the order that are not cancelled, drafts included.
	BilledMinor    int64 `json:"billed_minor"`
	RemainingMinor int64 `json:"remaining_minor"` // negative: billed more than ordered
	Over           bool  `json:"over"`
}

// NewBill is the body of a bill create or edit.
type NewBill struct {
	VendorID       int64       `json:"vendor_id"`
	SupplierNumber string      `json:"supplier_number"`
	POID           *int64      `json:"po_id"`
	Currency       string      `json:"currency"`
	Project        string      `json:"project"`
	BillDate       string      `json:"bill_date"`
	DueDate        string      `json:"due_date"`
	Notes          string      `json:"notes"`
	Lines          []LineInput `json:"lines"`
	// TotalMinor, when given, is the total printed on the bill. It may differ from the sum of the lines
	// by at most one minor unit per line (the supplier's rounding).
	TotalMinor *int64   `json:"total_minor"`
	Attachment *Receipt `json:"attachment"`
}

// BillPayment records that a bill was paid, by some means outside this service.
type BillPayment struct {
	PaidOn    string `json:"paid_on"`
	Method    string `json:"method"`
	Reference string `json:"reference"`
}

// dropIgnorable removes Unicode's default-ignorable code points: format characters, variation selectors
// and the others that display as nothing (combining grapheme joiner, Hangul fillers).
func dropIgnorable(r rune) rune {
	if unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
		return -1
	}
	return r
}

// billNumberKey folds a supplier's invoice number so that "INV-001", "inv 001" and "Inv001" are one
// number. A separator between two digits is kept as "-": "1-11" and "11-1" stay different.
func billNumberKey(s string) string {
	var b strings.Builder
	sep := false
	var last rune
	// Stripped before folding (they block composition) and after (folding can produce one).
	for _, r := range canonSubject(strings.Map(dropIgnorable, s)) { // NFKC, case folded
		if dropIgnorable(r) < 0 {
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) {
			sep = true
			continue
		}
		if sep && unicode.IsDigit(last) && unicode.IsDigit(r) {
			b.WriteByte('-')
		}
		sep, last = false, r
		b.WriteRune(r)
	}
	return b.String()
}

func (in *NewBill) check() error {
	var p problems
	if in.VendorID < 1 {
		p.add("vendor_id", "required")
	}
	if !oneLineText(in.SupplierNumber, maxSupplierNumber) || billNumberKey(in.SupplierNumber) == "" {
		p.add("supplier_number", "required, one line with letters or digits, at most %d characters", maxSupplierNumber)
	}
	if !validDate(in.BillDate) {
		p.add("bill_date", "use YYYY-MM-DD")
	}
	if !validDate(in.DueDate) {
		p.add("due_date", "use YYYY-MM-DD")
	} else if validDate(in.BillDate) && in.DueDate < in.BillDate {
		p.add("due_date", "cannot be before the bill date")
	}
	if in.Project != "" && !projectRE.MatchString(in.Project) {
		p.add("project", "not a project key")
	}
	if !validText(in.Notes, maxText) {
		p.add("notes", "at most %d characters", maxText)
	}
	if r := in.Attachment; r != nil {
		if !filenameRE.MatchString(r.Filename) {
			p.add("attachment.filename", "1 to 255 characters, no slashes or control characters")
		}
		if !slices.Contains(receiptTypes, r.ContentType) {
			p.add("attachment.content_type", "one of %s", strings.Join(receiptTypes, ", "))
		}
		if r.SizeBytes < 1 || r.SizeBytes > maxReceiptBytes {
			p.add("attachment.size_bytes", "between 1 and %d", maxReceiptBytes)
		}
		if !sha256RE.MatchString(r.SHA256) {
			p.add("attachment.sha256", "lower-case hex SHA-256")
		}
	}
	return p.err()
}

const billCols = `id, vendor_id, supplier_number, po_id, status, currency, project, bill_date, due_date, lines, subtotal_minor, tax_minor,
	rounding_minor, total_minor, notes, attachment_filename, attachment_content_type, attachment_size, attachment_sha256, vendor_snapshot,
	editors, created_by, approved_by, approved_at, paid_on, paid_method, paid_reference, paid_by, cancel_reason, version, created_at, updated_at, askers`

func scanBill(sc scanner) (*Bill, error) {
	var b Bill
	var po, appAt sql.NullInt64
	var appBy, paidOn, paidBy sql.NullString
	var lines, snap, editors, askers string
	var att Receipt
	var c, u int64
	if err := sc.Scan(&b.ID, &b.VendorID, &b.SupplierNumber, &po, &b.Status, &b.Currency, &b.Project, &b.BillDate, &b.DueDate, &lines,
		&b.SubtotalMinor, &b.TaxMinor, &b.RoundingMinor, &b.TotalMinor, &b.Notes, &att.Filename, &att.ContentType, &att.SizeBytes, &att.SHA256, &snap,
		&editors, &b.CreatedBy, &appBy, &appAt, &paidOn, &b.PaidMethod, &b.PaidReference, &paidBy, &b.CancelReason, &b.Version, &c, &u, &askers); err != nil {
		return nil, err
	}
	if po.Valid {
		b.POID = &po.Int64
	}
	if att.Filename != "" {
		b.Attachment = &att
	}
	if snap != "" {
		var ps PartySnapshot
		if err := json.Unmarshal([]byte(snap), &ps); err != nil {
			return nil, err
		}
		b.VendorSnapshot = &ps
	}
	b.ApprovedBy, b.ApprovedAt, b.PaidOn, b.PaidBy = nullStr(appBy), nullTime(appAt), nullStr(paidOn), nullStr(paidBy)
	b.CreatedAt, b.UpdatedAt = fromUnix(c), fromUnix(u)
	if err := json.Unmarshal([]byte(askers), &b.askers); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(editors), &b.editors); err != nil {
		return nil, err
	}
	return &b, json.Unmarshal([]byte(lines), &b.Lines)
}

// billScope limits a query to the caller's parties and projects. Own-only tokens (employees) never see
// bills: the routes refuse them, and so does this.
func billScope(a *Principal, w *where) {
	c, args := partyClause(a, "vendor_id")
	w.scope(c, args)
	c, args = projectClause(a, "project")
	w.scope(c, args)
	if a.OwnOnly {
		w.and("(1 = 0)")
	}
}

func (s *Store) loadBill(ctx context.Context, q dbq, a *Principal, id int64) (*Bill, error) {
	var w where
	w.and("(id = ?)", id)
	billScope(a, &w)
	b, err := scanBill(q.QueryRowContext(ctx, `SELECT `+billCols+` FROM bills WHERE `+w.sql(), w.args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

// billDetail fills what a single bill shows beyond its own row, within the caller's scope.
func (s *Store) billDetail(ctx context.Context, q dbq, a *Principal, b *Bill) error {
	if b.POID != nil {
		// A bill can be in scope while its order is not (a project's bill against an order without a
		// project): then nothing about the order is shown.
		po, err := s.loadPO(ctx, q, a, *b.POID)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return err
		default:
			m := POMatch{ID: po.ID, Status: po.Status, Currency: po.Currency, TotalMinor: po.TotalMinor}
			if po.Number != nil {
				m.Number = *po.Number
			}
			var w where
			w.and("(po_id = ? AND status <> 'cancelled')", po.ID)
			billScope(a, &w)
			if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(total_minor), 0) FROM bills WHERE `+w.sql(), w.args...).Scan(&m.BilledMinor); err != nil {
				return err
			}
			m.RemainingMinor = m.TotalMinor - m.BilledMinor
			m.Over = m.RemainingMinor < 0
			b.PurchaseOrder = &m
		}
	}
	if b.Status != BillCancelled {
		var w where
		w.and("(vendor_id = ? AND id <> ? AND status <> 'cancelled')", b.VendorID, b.ID)
		w.and("(bill_date = ? AND currency = ? AND total_minor = ?)", b.BillDate, b.Currency, b.TotalMinor)
		billScope(a, &w)
		rows, err := q.QueryContext(ctx, `SELECT id FROM bills WHERE `+w.sql()+` ORDER BY id LIMIT 10`, w.args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			b.SimilarBills = append(b.SimilarBills, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	if b.Status == BillDraft {
		row, found, err := modapproval.Get(ctx, q, apBill, strconv.FormatInt(b.ID, 10))
		if err != nil {
			return err
		}
		if found && row.Version == b.Version {
			b.Approval = row.Status
		}
	}
	return nil
}

// GetBill returns a bill in scope with its purchase order match.
func (s *Store) GetBill(ctx context.Context, a *Principal, id int64) (*Bill, error) {
	cancel, rctx := readCtx(ctx)
	defer cancel()
	b, err := s.loadBill(rctx, s.rdb, a, id)
	if err != nil {
		return nil, err
	}
	return b, s.billDetail(rctx, s.rdb, a, b)
}

// BillFilter selects bills.
type BillFilter struct {
	Status   string
	VendorID int64
	Overdue  bool // not paid or cancelled, and past its due date
}

// ListBills lists bills in scope, newest first.
func (s *Store) ListBills(ctx context.Context, a *Principal, f BillFilter, before int64, limit int) ([]Bill, int64, error) {
	limit = clampLimit(limit)
	var w where
	billScope(a, &w)
	if before > 0 {
		w.and("(id < ?)", before)
	}
	if f.Status != "" {
		if !slices.Contains(billStatuses, f.Status) {
			return nil, 0, invalid("status", "not a status")
		}
		w.and("(status = ?)", f.Status)
	}
	if f.VendorID > 0 {
		w.and("(vendor_id = ?)", f.VendorID)
	}
	if f.Overdue {
		w.and("(status IN ('draft', 'approved') AND due_date < ?)", dateOf(s.now()))
	}
	cancel, rctx := readCtx(ctx)
	defer cancel()
	out, err := s.queryBills(rctx, w, `ORDER BY id DESC LIMIT ?`, limit+1)
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

func (s *Store) queryBills(ctx context.Context, w where, tail string, limit int) ([]Bill, error) {
	rows, err := s.rdb.QueryContext(ctx, `SELECT `+billCols+` FROM bills WHERE `+w.sql()+` `+tail, append(w.args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Bill{}
	for rows.Next() {
		b, err := scanBill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// PayableTotal sums what is not yet paid, in one currency. Currencies are never added together.
type PayableTotal struct {
	Currency     string `json:"currency"`
	OverdueMinor int64  `json:"overdue_minor"`
	DueSoonMinor int64  `json:"due_soon_minor"`
	// OpenMinor is everything not paid or cancelled, whenever it is due.
	OpenMinor int64 `json:"open_minor"`
	// UnapprovedMinor is the part of OpenMinor still waiting for approval.
	UnapprovedMinor int64 `json:"unapproved_minor"`
}

// Payables is the due and overdue view.
type Payables struct {
	AsOf    string         `json:"as_of"`
	Days    int            `json:"days"`
	Overdue []Bill         `json:"overdue"`
	DueSoon []Bill         `json:"due_soon"`
	Totals  []PayableTotal `json:"totals"`
	// More says a list was cut at its limit; the totals still cover everything.
	More bool `json:"more"`
}

// BillsDue reports what is overdue and what falls due within days (0: 14), in the caller's scope. Drafts
// are included, marked by their status: a bill nobody has approved yet is still owed on its due date.
func (s *Store) BillsDue(ctx context.Context, a *Principal, days int) (*Payables, error) {
	if days == 0 {
		days = billDueDays
	}
	if days < 1 || days > 366 {
		return nil, invalid("days", "between 1 and 366")
	}
	today := dateOf(s.now())
	rep := &Payables{AsOf: today, Days: days, Totals: []PayableTotal{}}
	until := parseDate(today).AddDate(0, 0, days).Format(time.DateOnly)
	cancel, rctx := readCtx(ctx)
	defer cancel()
	for _, part := range []struct {
		dst    *[]Bill
		clause string
		args   []any
	}{
		{&rep.Overdue, "(due_date < ?)", []any{today}},
		{&rep.DueSoon, "(due_date >= ? AND due_date <= ?)", []any{today, until}},
	} {
		var w where
		billScope(a, &w)
		w.and("(status IN ('draft', 'approved'))")
		w.and(part.clause, part.args...)
		out, err := s.queryBills(rctx, w, `ORDER BY due_date, id LIMIT ?`, maxPayables+1)
		if err != nil {
			return nil, err
		}
		if len(out) > maxPayables {
			out, rep.More = out[:maxPayables], true
		}
		*part.dst = out
	}
	var w where
	billScope(a, &w)
	w.and("(status IN ('draft', 'approved'))")
	args := append([]any{today, today, until}, w.args...)
	// SQLite's SUM fails on integer overflow rather than wrapping.
	rows, err := s.rdb.QueryContext(rctx, `SELECT currency,
		SUM(CASE WHEN due_date < ? THEN total_minor ELSE 0 END),
		SUM(CASE WHEN due_date >= ? AND due_date <= ? THEN total_minor ELSE 0 END),
		SUM(total_minor), SUM(CASE WHEN status = 'draft' THEN total_minor ELSE 0 END)
		FROM bills WHERE `+w.sql()+` GROUP BY currency ORDER BY currency`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t PayableTotal
		if err := rows.Scan(&t.Currency, &t.OverdueMinor, &t.DueSoonMinor, &t.OpenMinor, &t.UnapprovedMinor); err != nil {
			return nil, err
		}
		rep.Totals = append(rep.Totals, t)
	}
	return rep, rows.Err()
}

// poStands says whether the order a bill was matched to can still be billed. It tells nothing else about
// the order: the caller may not be allowed to see it.
func poStands(ctx context.Context, q dbq, b *Bill) (bool, error) {
	if b.POID == nil {
		return true, nil
	}
	var status string
	if err := q.QueryRowContext(ctx, `SELECT status FROM purchase_orders WHERE id = ?`, *b.POID).Scan(&status); err != nil {
		return false, err
	}
	return status == PoApproved || status == PoReceived, nil
}

var errBillPOGone = invalid("po_id", "the bill's purchase order is no longer approved or received")

// orderOver says whether more is billed against an order than was ordered, over all bills.
func orderOver(ctx context.Context, q dbq, poID *int64) (bool, error) {
	if poID == nil {
		return false, nil
	}
	var over bool
	err := q.QueryRowContext(ctx, `SELECT (SELECT COALESCE(SUM(total_minor), 0) FROM bills WHERE po_id = p.id AND status <> 'cancelled') > p.total_minor
		FROM purchase_orders p WHERE p.id = ?`, *poID).Scan(&over)
	return over, err
}

// matchPO returns the order a bill may be matched to: in the caller's scope, of the same vendor,
// approved or received.
func (s *Store) matchPO(ctx context.Context, q dbq, a *Principal, id, vendorID int64) (*PurchaseOrder, error) {
	po, err := s.loadPO(ctx, q, a, id)
	if errors.Is(err, ErrNotFound) {
		return nil, invalid("po_id", "no such purchase order")
	}
	if err != nil {
		return nil, err
	}
	if po.VendorID != vendorID {
		return nil, invalid("po_id", "the purchase order is for another vendor")
	}
	if po.Status != PoApproved && po.Status != PoReceived {
		return nil, invalid("po_id", "only an approved or received purchase order can be billed (it is %s)", po.Status)
	}
	return po, nil
}

type pricedBill struct {
	currency, project, lines       string
	subtotal, tax, rounding, total int64
}

// priceBill validates a bill against the vendor and order it names and computes its amounts.
func (s *Store) priceBill(ctx context.Context, tx dbq, a *Principal, in NewBill, self int64) (pricedBill, error) {
	var out pricedBill
	if err := in.check(); err != nil {
		return out, err
	}
	v, err := s.loadPartyRow(ctx, tx, a, in.VendorID)
	if err != nil {
		return out, invalid("vendor_id", "no such vendor")
	}
	if v.Kind == "customer" || v.Erased {
		return out, invalid("vendor_id", "the party is not an active vendor")
	}
	out.project, out.currency = in.Project, in.Currency
	if in.POID != nil {
		po, err := s.matchPO(ctx, tx, a, *in.POID, in.VendorID)
		if err != nil {
			return out, err
		}
		if out.currency == "" {
			out.currency = po.Currency
		}
		if out.currency != po.Currency {
			return out, invalid("currency", "the purchase order is in %s", po.Currency)
		}
		if out.project == "" {
			out.project = po.Project
		}
		if po.Project != "" && out.project != po.Project {
			return out, invalid("project", "the purchase order belongs to project %s", po.Project)
		}
	}
	if len(a.Projects) > 0 && !a.CanProject(out.project) {
		return out, invalid("project", "a project-scoped token must use one of its projects")
	}
	if out.currency == "" {
		out.currency = v.Currency
	}
	if out.currency == "" {
		out.currency = s.base
	}
	if _, ok := CurrencyExponent(out.currency); !ok {
		return out, invalid("currency", "unknown currency code")
	}
	lines, t, err := s.priceLines(ctx, tx, out.currency, "lines", in.Lines)
	if err != nil {
		return out, err
	}
	out.subtotal, out.tax, out.total = t.subtotal-t.discount, t.tax, t.total
	if in.TotalMinor != nil {
		// Both are bounded by maxMinor in magnitude once checked, so the difference cannot overflow.
		if *in.TotalMinor <= 0 || *in.TotalMinor > maxMinor {
			return out, invalid("total_minor", "must be greater than zero")
		}
		diff := *in.TotalMinor - t.total
		var limit int64
		for _, l := range lines {
			if l.TotalMinor != 0 {
				limit++
			}
		}
		if diff > limit || diff < -limit {
			return out, invalid("total_minor", "the lines add up to %s %s, which is not the total given: correct the lines or the total",
				FormatMinor(t.total, out.currency), out.currency)
		}
		out.rounding, out.total = diff, *in.TotalMinor
	}
	if out.total <= 0 {
		return out, invalid("lines", "the bill total must be greater than zero (credit notes from suppliers are not supported)")
	}
	// The duplicate check. The unique index is the backstop.
	var other int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM bills WHERE vendor_id = ? AND number_key = ? AND status <> 'cancelled' AND id <> ?`,
		in.VendorID, billNumberKey(in.SupplierNumber), self).Scan(&other)
	switch {
	case err == nil:
		if _, serr := s.loadBill(ctx, tx, a, other); serr == nil {
			return out, fmt.Errorf("%w: duplicate: this vendor's invoice number is already recorded as bill %d", ErrConflict, other)
		}
		return out, fmt.Errorf("%w: duplicate: this vendor's invoice number is already recorded", ErrConflict)
	case !errors.Is(err, sql.ErrNoRows):
		return out, err
	}
	lj, err := json.Marshal(lines)
	out.lines = string(lj)
	return out, err
}

func attachmentCols(r *Receipt) (name, typ string, size int64, sha string) {
	if r == nil {
		return "", "", 0, ""
	}
	return r.Filename, r.ContentType, r.SizeBytes, r.SHA256
}

// CreateBill records a draft bill. Idempotent on the key.
func (s *Store) CreateBill(ctx context.Context, a *Principal, in NewBill, idemKey string) (*Bill, bool, error) {
	if !a.Can(PermWrite) || a.OwnOnly {
		return nil, false, ErrForbidden
	}
	var out *Bill
	var replayed bool
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, replayed, err = idemRun(ctx, s, tx, a.Subject, idemKey, "bill.create", in, func() (*Bill, error) {
			p, err := s.priceBill(ctx, tx, a, in, 0)
			if err != nil {
				return nil, err
			}
			wasOver, err := orderOver(ctx, tx, in.POID)
			if err != nil {
				return nil, err
			}
			editors, _ := json.Marshal([]string{a.Subject})
			name, typ, size, sha := attachmentCols(in.Attachment)
			now := ts(s.now())
			res, err := tx.ExecContext(ctx, `INSERT INTO bills (vendor_id, supplier_number, number_key, po_id, currency, project, bill_date, due_date,
				lines, subtotal_minor, tax_minor, rounding_minor, total_minor, notes, attachment_filename, attachment_content_type, attachment_size,
				attachment_sha256, editors, created_by, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.VendorID, in.SupplierNumber, billNumberKey(in.SupplierNumber), in.POID, p.currency, p.project, in.BillDate, in.DueDate,
				p.lines, p.subtotal, p.tax, p.rounding, p.total, in.Notes, name, typ, size, sha, string(editors), a.Subject, now, now)
			if err != nil {
				return nil, err
			}
			id, _ := res.LastInsertId()
			if err := s.reaskIfNowOver(ctx, tx, in.POID, wasOver, id); err != nil {
				return nil, err
			}
			if err := s.audit(ctx, tx, a.Subject, "bill.create", fmt.Sprint(id), map[string]any{"vendor_id": in.VendorID, "total_minor": p.total, "currency": p.currency}); err != nil {
				return nil, err
			}
			b, err := s.loadBill(ctx, tx, a, id)
			if err != nil {
				return nil, err
			}
			return b, s.billDetail(ctx, tx, a, b)
		})
		// A replay returns what was stored, which may have been made for a wider token of the same subject.
		if err == nil && replayed && out.POID != nil {
			if _, perr := s.loadPO(ctx, tx, a, *out.POID); errors.Is(perr, ErrNotFound) {
				out.PurchaseOrder = nil
			} else if perr != nil {
				return perr
			}
		}
		return err
	})
	return out, replayed, err
}

// withBill runs fn on a bill in scope at the expected version and returns the bill as it is afterwards.
func (s *Store) withBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, fn func(tx *sql.Tx, b *Bill) error) (*Bill, error) {
	var out *Bill
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		b, err := s.loadBill(ctx, tx, a, id)
		if err != nil {
			return err
		}
		if ifMatch != nil && *ifMatch != b.Version {
			return ErrVersionMismatch
		}
		if err := fn(tx, b); err != nil {
			return err
		}
		if out, err = s.loadBill(ctx, tx, a, id); err != nil {
			return err
		}
		return s.billDetail(ctx, tx, a, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

var errBillPOHidden = fmt.Errorf("%w: the bill is matched to a purchase order outside your access: someone who can see it must change the bill", ErrConflict)

// UpdateBill replaces a draft bill's content. An approval asked for the old content no longer counts, and
// the editor can no longer approve.
func (s *Store) UpdateBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, in NewBill) (*Bill, error) {
	if !a.Can(PermWrite) {
		return nil, ErrForbidden
	}
	return s.withBill(ctx, a, id, ifMatch, func(tx *sql.Tx, b *Bill) error {
		if b.Status != BillDraft {
			return fmt.Errorf("%w: only a draft bill can be edited (it is %s)", ErrConflict, b.Status)
		}
		if b.POID != nil {
			if _, err := s.loadPO(ctx, tx, a, *b.POID); errors.Is(err, ErrNotFound) {
				return errBillPOHidden
			} else if err != nil {
				return err
			}
		}
		p, err := s.priceBill(ctx, tx, a, in, id)
		if err != nil {
			return err
		}
		wasOver, err := orderOver(ctx, tx, in.POID)
		if err != nil {
			return err
		}
		if err := s.withdrawDecision(ctx, tx, apBill, id); err != nil { // asked about the old content
			return err
		}
		editors := b.editors
		if !slices.ContainsFunc(editors, func(x string) bool { return sameSubject(x, a.Subject) }) {
			if s.pump != nil && b.tooManyToExclude(a.Subject) {
				return errBillTooManyHands
			}
			editors = append(editors, a.Subject)
		}
		ej, _ := json.Marshal(editors)
		name, typ, size, sha := attachmentCols(in.Attachment)
		if _, err := tx.ExecContext(ctx, `UPDATE bills SET vendor_id=?, supplier_number=?, number_key=?, po_id=?, currency=?, project=?, bill_date=?, due_date=?,
			lines=?, subtotal_minor=?, tax_minor=?, rounding_minor=?, total_minor=?, notes=?, attachment_filename=?, attachment_content_type=?,
			attachment_size=?, attachment_sha256=?, editors=?, version=version+1, updated_at=? WHERE id=?`,
			in.VendorID, in.SupplierNumber, billNumberKey(in.SupplierNumber), in.POID, p.currency, p.project, in.BillDate, in.DueDate,
			p.lines, p.subtotal, p.tax, p.rounding, p.total, in.Notes, name, typ, size, sha, string(ej), ts(s.now()), id); err != nil {
			return err
		}
		if err := s.reaskIfNowOver(ctx, tx, in.POID, wasOver, id); err != nil {
			return err
		}
		return s.audit(ctx, tx, a.Subject, "bill.update", fmt.Sprint(id), map[string]any{"total_minor": p.total, "currency": p.currency})
	})
}

// applyBillApproval approves a draft. The caller has authorised it.
func (s *Store) applyBillApproval(ctx context.Context, tx dbq, b *Bill, by string) error {
	v, err := s.loadPartyRow(ctx, tx, nil, b.VendorID)
	if err != nil {
		return err
	}
	if v.Erased {
		return fmt.Errorf("%w: the vendor has been erased", ErrConflict)
	}
	// The order may have been cancelled since the bill was recorded.
	if ok, err := poStands(ctx, tx, b); err != nil {
		return err
	} else if !ok {
		return errBillPOGone
	}
	snap, err := json.Marshal(PartySnapshot{Name: v.Name, Address: v.Address, TaxID: v.TaxID})
	if err != nil {
		return err
	}
	now := ts(s.now())
	if _, err := tx.ExecContext(ctx, `UPDATE bills SET status='approved', approved_by=?, approved_at=?, vendor_snapshot=?, version=version+1, updated_at=? WHERE id=? AND status='draft'`,
		by, now, string(snap), now, b.ID); err != nil {
		return err
	}
	return s.audit(ctx, tx, by, "bill.approve", fmt.Sprint(b.ID), map[string]any{"total_minor": b.TotalMinor, "currency": b.Currency})
}

// ApproveBill approves a draft: finance.approve, and nobody who created or edited the bill. With can-core
// it works only for a bill the engine has approved and finance could not apply then.
func (s *Store) ApproveBill(ctx context.Context, a *Principal, id int64, ifMatch *int64) (*Bill, error) {
	return s.withBill(ctx, a, id, ifMatch, func(tx *sql.Tx, b *Bill) error {
		if err := s.authorizeApproval(withTx(ctx, tx), a, ApprovalRequest{Kind: apBill}, b.mayNotApprove()...); err != nil {
			return err
		}
		if b.Status != BillDraft {
			return fmt.Errorf("%w: the bill is %s", ErrConflict, b.Status)
		}
		if err := s.engineAllows(ctx, tx, apBill, id, b.Version, a, true); err != nil {
			return err
		}
		if err := s.applyBillApproval(ctx, tx, b, a.Subject); err != nil {
			return err
		}
		return s.withdrawDecision(ctx, tx, apBill, id)
	})
}

// PayBill records that an approved bill was paid in full. It calls no payment provider. Nobody who created
// or edited the bill records its payment (as a claimant cannot record their own reimbursement).
func (s *Store) PayBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, in BillPayment) (*Bill, error) {
	if !a.Can(PermWrite) {
		return nil, ErrForbidden
	}
	var p problems
	if !validDate(in.PaidOn) {
		p.add("paid_on", "use YYYY-MM-DD")
	} else if in.PaidOn > dateOf(s.now().Add(24*time.Hour)) { // a day of slack for time zones ahead of UTC
		p.add("paid_on", "cannot be in the future")
	}
	if !oneLineText(in.Method, 100) {
		p.add("method", "one line, at most 100 characters")
	}
	if !oneLineText(in.Reference, 200) {
		p.add("reference", "one line, at most 200 characters")
	}
	if err := p.err(); err != nil {
		return nil, err
	}
	return s.withBill(ctx, a, id, ifMatch, func(tx *sql.Tx, b *Bill) error {
		if slices.ContainsFunc(b.involved(), func(x string) bool { return sameSubject(x, a.Subject) }) {
			return ErrSeparation
		}
		if b.Status != BillApproved {
			return fmt.Errorf("%w: only an approved bill can be marked paid (it is %s)", ErrConflict, b.Status)
		}
		if ok, err := poStands(ctx, tx, b); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: the bill's purchase order is no longer approved or received: void the bill and record it again", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bills SET status='paid', paid_on=?, paid_method=?, paid_reference=?, paid_by=?, version=version+1, updated_at=? WHERE id=?`,
			in.PaidOn, in.Method, in.Reference, a.Subject, ts(s.now()), id); err != nil {
			return err
		}
		return s.audit(ctx, tx, a.Subject, "bill.paid", fmt.Sprint(id), map[string]any{"total_minor": b.TotalMinor, "currency": b.Currency, "paid_on": in.PaidOn})
	})
}

func (s *Store) cancelBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, reason, from, action string) (*Bill, error) {
	if !oneLineText(reason, 500) || strings.TrimSpace(reason) == "" {
		return nil, invalid("reason", "required, one line, at most 500 characters")
	}
	return s.withBill(ctx, a, id, ifMatch, func(tx *sql.Tx, b *Bill) error {
		if b.Status != from {
			return fmt.Errorf("%w: the bill is %s", ErrConflict, b.Status)
		}
		if err := s.withdrawDecision(ctx, tx, apBill, id); err != nil {
			return err
		}
		now := ts(s.now())
		if _, err := tx.ExecContext(ctx, `UPDATE bills SET status='cancelled', cancelled_by=?, cancelled_at=?, cancel_reason=?, version=version+1, updated_at=? WHERE id=?`,
			a.Subject, now, reason, now, id); err != nil {
			return err
		}
		// The reason is free text and stays out of the audit log.
		return s.audit(ctx, tx, a.Subject, action, fmt.Sprint(id), map[string]any{})
	})
}

// CancelBill withdraws a draft (finance.write). Its number can then be recorded again.
func (s *Store) CancelBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, reason string) (*Bill, error) {
	if !a.Can(PermWrite) {
		return nil, ErrForbidden
	}
	return s.cancelBill(ctx, a, id, ifMatch, reason, BillDraft, "bill.cancel")
}

// VoidBill withdraws an approved, unpaid bill (finance.approve).
func (s *Store) VoidBill(ctx context.Context, a *Principal, id int64, ifMatch *int64, reason string) (*Bill, error) {
	if !a.Can(PermApprove) {
		return nil, ErrForbidden
	}
	return s.cancelBill(ctx, a, id, ifMatch, reason, BillApproved, "bill.void")
}
