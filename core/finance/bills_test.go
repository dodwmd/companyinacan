package finance

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modapproval"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
)

// Supplier bills (specs/074-supplier-bills). The test clock starts on 2026-11-25.

func billBody(vendor int64, number string, extra obj, lines ...obj) obj {
	if len(lines) == 0 {
		lines = []obj{line("Widgets", 1000, 10000)}
	}
	b := obj{"vendor_id": vendor, "supplier_number": number, "bill_date": "2026-11-01", "due_date": "2026-12-01", "lines": lines}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func (e *env) bill(tok string, vendor int64, number string, extra obj, lines ...obj) Bill {
	e.t.Helper()
	var b Bill
	e.must(201, tok, "POST", "/v1/bills", billBody(vendor, number, extra, lines...), &b)
	return b
}

func billPath(n int64, suffix string) string { return "/v1/bills/" + id(n) + suffix }

type billTeam struct {
	maker, other, approver, reader, payer string
	vendor                                int64
}

func newBillTeam(e *env) billTeam {
	return billTeam{
		maker:    e.token("maker", []string{"finance.write"}, nil, nil, false),
		other:    e.token("other", []string{"finance.write", "finance.approve"}, nil, nil, false),
		approver: e.token("boss", []string{"finance.approve"}, nil, nil, false),
		reader:   e.token("auditor", []string{"finance.read"}, nil, nil, false),
		payer:    e.token("payer", []string{"finance.write"}, nil, nil, false),
		vendor:   e.party(adminTok, "Parts Ltd", "vendor"),
	}
}

func TestBillArithmetic(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	e.must(201, adminTok, "POST", "/v1/tax-rates", obj{"code": "VAT20", "name": "VAT", "rate_ppm": 200000}, nil)
	// 3 x 0.99 less 10% = 2.97 - 0.30 = 2.67, tax 0.53; 1.5 x 0.33 = 0.50, tax 0.10.
	lines := []obj{
		{"description": "a", "quantity_milli": 3000, "unit_price_minor": 99, "discount_bp": 1000, "tax_code": "VAT20"},
		{"description": "b", "quantity_milli": 1500, "unit_price_minor": 33, "tax_code": "VAT20"},
	}
	b := e.bill(tm.maker, tm.vendor, "A-1", nil, lines...)
	if b.SubtotalMinor != 317 || b.TaxMinor != 63 || b.RoundingMinor != 0 || b.TotalMinor != 380 || b.Currency != "USD" || b.Status != BillDraft {
		t.Fatalf("%+v", b)
	}
	// The supplier's total may differ by one minor unit per line, either way, and no more.
	for i, c := range []struct {
		total, rounding int64
		code            int
	}{{382, 2, 201}, {378, -2, 201}, {383, 0, 422}, {377, 0, 422}, {0, 0, 422}, {-380, 0, 422}, {1<<63 - 1, 0, 422}, {-1 << 63, 0, 422}} {
		var got Bill
		code := e.do(tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "R-"+id(int64(i)), obj{"total_minor": c.total}, lines...), &got)
		if code != c.code || (code == 201 && (got.RoundingMinor != c.rounding || got.TotalMinor != c.total || got.SubtotalMinor+got.TaxMinor+got.RoundingMinor != got.TotalMinor)) {
			t.Errorf("total %d: %d %+v", c.total, code, got)
		}
	}
	// Currencies keep their own minor units.
	yen := e.bill(tm.maker, tm.vendor, "Y-1", obj{"currency": "JPY"}, line("x", 3000, 1500))
	kwd := e.bill(tm.maker, tm.vendor, "K-1", obj{"currency": "KWD"}, line("x", 500, 1001))
	if yen.TotalMinor != 4500 || FormatMinor(yen.TotalMinor, "JPY") != "4500" || kwd.TotalMinor != 501 || FormatMinor(kwd.TotalMinor, "KWD") != "0.501" {
		t.Fatalf("%d %d", yen.TotalMinor, kwd.TotalMinor)
	}
	for name, extra := range map[string]obj{
		"unknown currency":     {"currency": "XXX"},
		"due before bill date": {"due_date": "2026-10-31"},
		"bad date":             {"bill_date": "2026-13-01"},
		"zero total":           {"lines": []obj{line("x", 1000, 0)}},
		"negative price":       {"lines": []obj{line("x", 1000, -5)}},
		"too large":            {"lines": []obj{line("x", 1000, maxMinor), line("y", 1000, maxMinor)}},
		"no lines":             {"lines": []obj{}},
		"number without text":  {"supplier_number": "---"},
		"attachment":           {"attachment": obj{"filename": "../x.pdf", "content_type": "text/html", "size_bytes": 0, "sha256": "x"}},
	} {
		if code := e.do(tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "BAD-1", extra), nil); code != 422 {
			t.Errorf("%s = %d, want 422", name, code)
		}
	}
	cust := e.party(adminTok, "A Customer", "customer")
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(cust, "C-1", nil), nil)
	att := obj{"filename": "scan.pdf", "content_type": "application/pdf", "size_bytes": 10, "sha256": strings.Repeat("ab", 32)}
	if got := e.bill(tm.maker, tm.vendor, "ATT-1", obj{"attachment": att}); got.Attachment == nil || got.Attachment.Filename != "scan.pdf" {
		t.Fatalf("%+v", got.Attachment)
	}
}

func TestDuplicateBillsAreRefused(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	first := e.bill(tm.maker, tm.vendor, "INV-001", nil)
	// The same number however it is typed, whatever the amount or who types it.
	for _, n := range []string{"INV-001", "inv 001", "Inv001", " inv/001", "ＩＮＶ-001", "INV\u200b-001", "INV\ufe0f-001", "IN\u034fV-001", "INV\u3164001", "INV-0\uffa001", "INV\U000e0100-001", "I\u115fNV-001", "INV\u180b-001", "INV\u17b4001"} {
		if code := e.do(tm.other, "POST", "/v1/bills", billBody(tm.vendor, strings.TrimSpace(n), nil, line("z", 1000, 5)), nil); code != 409 {
			t.Errorf("%q = %d, want 409", n, code)
		}
	}
	// Digit groups stay apart.
	e.bill(tm.maker, tm.vendor, "1-11", obj{"bill_date": "2026-11-02"})
	e.bill(tm.maker, tm.vendor, "11-1", obj{"bill_date": "2026-11-03"})
	// Another vendor numbers its own invoices.
	e.bill(tm.maker, e.party(adminTok, "Other Ltd", "vendor"), "INV-001", nil)
	// Editing a bill onto a taken number is the same duplicate; keeping its own is not.
	second := e.bill(tm.maker, tm.vendor, "INV-002", nil)
	e.must(409, tm.maker, "PUT", billPath(second.ID, ""), billBody(tm.vendor, "inv001", nil), nil)
	e.must(200, tm.maker, "PUT", billPath(second.ID, ""), billBody(tm.vendor, "INV-002", nil), nil)
	// Same date and amount under another number is flagged, not refused.
	var got Bill
	e.must(200, tm.reader, "GET", billPath(second.ID, ""), nil, &got)
	if !slices.Equal(got.SimilarBills, []int64{first.ID}) {
		t.Fatalf("similar = %v, want %d", got.SimilarBills, first.ID)
	}
	// A cancelled bill frees its number; a paid one keeps it.
	e.must(422, tm.maker, "POST", billPath(first.ID, "/cancel"), obj{"reason": " "}, nil)
	e.must(200, tm.maker, "POST", billPath(first.ID, "/cancel"), obj{"reason": "entered twice"}, nil)
	again := e.bill(tm.maker, tm.vendor, "INV-001", nil)
	e.must(200, tm.approver, "POST", billPath(again.ID, "/approve"), nil, nil)
	e.must(200, tm.payer, "POST", billPath(again.ID, "/pay"), obj{"paid_on": "2026-11-25"}, nil)
	e.must(409, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "INV-001", nil), nil)
	// An idempotent retry is one bill, not a duplicate.
	var a, b Bill
	e.must(201, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "IDEM-1", nil), &a, "Idempotency-Key", "bill-key-0001")
	e.must(200, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "IDEM-1", nil), &b, "Idempotency-Key", "bill-key-0001")
	if a.ID != b.ID {
		t.Fatal(a.ID, b.ID)
	}
}

func TestBillPurchaseOrderMatch(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	otherVendor := e.party(adminTok, "Other Ltd", "vendor")
	var po PurchaseOrder
	e.must(201, tm.maker, "POST", "/v1/purchase-orders", obj{"vendor_id": tm.vendor, "lines": []obj{line("Widgets", 10000, 1000)}, "project": "OPS"}, &po)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "P-0", obj{"po_id": po.ID}), nil) // still a draft
	e.must(200, tm.approver, "POST", "/v1/purchase-orders/"+id(po.ID)+"/approve", nil, nil)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(otherVendor, "P-1", obj{"po_id": po.ID}), nil)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "P-1", obj{"po_id": po.ID, "currency": "EUR"}), nil)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "P-1", obj{"po_id": po.ID, "project": "ELSE"}), nil)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "P-1", obj{"po_id": 999}), nil)

	a := e.bill(tm.maker, tm.vendor, "P-1", obj{"po_id": po.ID}, line("half", 1000, 6000))
	m := a.PurchaseOrder
	if a.Project != "OPS" || m == nil || m.TotalMinor != 10000 || m.BilledMinor != 6000 || m.RemainingMinor != 4000 || m.Over {
		t.Fatalf("%+v %+v", a, m)
	}
	b := e.bill(tm.maker, tm.vendor, "P-2", obj{"po_id": po.ID}, line("rest and more", 1000, 5000))
	if m := b.PurchaseOrder; m.BilledMinor != 11000 || m.RemainingMinor != -1000 || !m.Over {
		t.Fatalf("%+v", m)
	}
	e.must(200, tm.maker, "POST", billPath(b.ID, "/cancel"), obj{"reason": "over"}, nil)
	var got Bill
	e.must(200, tm.reader, "GET", billPath(a.ID, ""), nil, &got)
	if got.PurchaseOrder.BilledMinor != 6000 {
		t.Fatalf("a cancelled bill still counts: %+v", got.PurchaseOrder)
	}
	// A cancelled order cannot be billed, and a bill recorded against it before cannot be approved.
	e.must(200, tm.maker, "POST", "/v1/purchase-orders/"+id(po.ID)+"/status", obj{"status": "cancelled"}, nil)
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "P-3", obj{"po_id": po.ID}), nil)
	e.must(422, tm.approver, "POST", billPath(a.ID, "/approve"), nil, nil)
	e.must(200, tm.reader, "GET", billPath(a.ID, ""), nil, &got)
	if got.Status != BillDraft {
		t.Fatal(got.Status)
	}
}

func TestBillSeparationOfDutiesAndTransitions(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	makerAll := e.token("maker", []string{"finance.admin"}, nil, nil, false)
	b := e.bill(tm.maker, tm.vendor, "S-1", nil)

	e.must(403, tm.maker, "POST", billPath(b.ID, "/approve"), nil, nil) // lacks finance.approve
	e.must(403, makerAll, "POST", billPath(b.ID, "/approve"), nil, nil) // own, even with finance.admin
	e.must(403, tm.reader, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(409, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-25"}, nil) // not approved
	e.must(409, tm.maker, "POST", billPath(b.ID, "/request-approval"), nil, nil)             // no can-core here

	// Anyone who edited cannot approve, even after someone else edits again.
	e.must(200, tm.other, "PUT", billPath(b.ID, ""), billBody(tm.vendor, "S-1", obj{"notes": "edited"}), nil)
	e.must(200, tm.maker, "PUT", billPath(b.ID, ""), billBody(tm.vendor, "S-1", nil), nil)
	e.must(403, tm.other, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(412, tm.approver, "POST", billPath(b.ID, "/approve"), nil, nil, "If-Match", `"1"`) // seen before the edits

	var got Bill
	e.must(200, tm.approver, "POST", billPath(b.ID, "/approve"), nil, &got)
	if got.Status != BillApproved || *got.ApprovedBy != "boss" || got.VendorSnapshot == nil || got.VendorSnapshot.Name != "Parts Ltd" {
		t.Fatalf("%+v", got)
	}
	e.must(409, tm.approver, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(409, tm.maker, "PUT", billPath(b.ID, ""), billBody(tm.vendor, "S-1", nil, line("more", 1000, 999999)), nil)
	e.must(409, tm.maker, "POST", billPath(b.ID, "/cancel"), obj{"reason": "x"}, nil) // approved: void, with finance.approve
	e.must(403, tm.maker, "POST", billPath(b.ID, "/void"), obj{"reason": "x"}, nil)
	e.must(422, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2027-01-01"}, nil)
	e.must(422, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "yesterday"}, nil)
	// Neither the recorder nor an editor records the payment, whatever else they hold.
	for _, tok := range []string{tm.maker, makerAll, tm.other} {
		e.must(403, tok, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-24"}, nil)
	}
	e.must(200, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-24", "method": "bank", "reference": "TX-9"}, &got)
	if got.Status != BillPaid || *got.PaidOn != "2026-11-24" || *got.PaidBy != "payer" {
		t.Fatalf("%+v", got)
	}
	e.must(409, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-24"}, nil)
	e.must(409, tm.approver, "POST", billPath(b.ID, "/void"), obj{"reason": "x"}, nil)

	v := e.bill(tm.maker, tm.vendor, "S-2", nil)
	e.must(409, tm.approver, "POST", billPath(v.ID, "/void"), obj{"reason": "x"}, nil) // a draft is cancelled, not voided
	e.must(200, tm.approver, "POST", billPath(v.ID, "/approve"), nil, nil)
	e.must(200, tm.approver, "POST", billPath(v.ID, "/void"), obj{"reason": "sent in error"}, nil)
	e.must(409, tm.payer, "POST", billPath(v.ID, "/pay"), obj{"paid_on": "2026-11-24"}, nil)

	// Every change is in the audit log, without the supplier's number or free text.
	var audit struct {
		Items []AuditEntry `json:"items"`
	}
	e.must(200, adminTok, "GET", "/v1/audit?limit=100", nil, &audit)
	raw, _ := json.Marshal(audit.Items)
	for _, a := range []string{"bill.create", "bill.update", "bill.approve", "bill.paid", "bill.void"} {
		if !strings.Contains(string(raw), `"`+a+`"`) {
			t.Errorf("audit lacks %s", a)
		}
	}
	if strings.Contains(string(raw), "sent in error") || strings.Contains(string(raw), "TX-9") || strings.Contains(string(raw), "S-2") {
		t.Errorf("audit holds free text: %s", raw)
	}
}

// The database refuses what the store refuses, so a bug cannot skip approval.
func TestBillTriggersRefuseBypass(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	b := e.bill(tm.maker, tm.vendor, "T-1", nil)
	ctx := context.Background()
	refused := func(what, q string, args ...any) {
		t.Helper()
		if _, err := e.app.store.db.ExecContext(ctx, q, args...); err == nil {
			t.Errorf("the database allowed: %s", what)
		}
	}
	refused("draft to paid", `UPDATE bills SET status='paid', paid_on='2026-11-25', paid_by='x', approved_by='x', approved_at=1 WHERE id=?`, b.ID)
	refused("approved without an approver", `UPDATE bills SET status='approved' WHERE id=?`, b.ID)
	refused("born approved", `INSERT INTO bills (vendor_id, supplier_number, number_key, status, currency, bill_date, due_date, lines, subtotal_minor, tax_minor, total_minor, editors, created_by, approved_by, approved_at, created_at, updated_at)
		VALUES (?, 'x', 'x', 'approved', 'USD', '2026-11-01', '2026-11-01', '[]', 1, 0, 1, '[]', 'x', 'x', 1, 1, 1)`, tm.vendor)
	refused("amounts that do not add up", `UPDATE bills SET total_minor = total_minor + 1 WHERE id=?`, b.ID)
	e.must(200, tm.approver, "POST", billPath(b.ID, "/approve"), nil, nil)
	refused("a changed total", `UPDATE bills SET total_minor = 1, subtotal_minor = 1 WHERE id=?`, b.ID)
	refused("a changed vendor", `UPDATE bills SET vendor_id = vendor_id + 0 WHERE id=?`, b.ID)
	refused("back to draft", `UPDATE bills SET status='draft' WHERE id=?`, b.ID)
	refused("payment fields on an unpaid bill", `UPDATE bills SET paid_reference='x' WHERE id=?`, b.ID)
	refused("deleted", `DELETE FROM bills WHERE id=?`, b.ID)
	payer := e.token("payer", []string{"finance.write"}, nil, nil, false)
	e.must(200, payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-25", "reference": "TX-1"}, nil)
	for _, set := range []string{`paid_on='2020-01-01'`, `paid_by='someone'`, `paid_reference='TX-2'`, `paid_method='cash'`} {
		refused("a rewritten payment: "+set, `UPDATE bills SET `+set+` WHERE id=?`, b.ID)
	}
}

func TestBillAccessLimits(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	b := e.bill(tm.maker, tm.vendor, "AC-1", obj{"project": "OPS"})
	employee := e.token("person_1", []string{"finance.read", "finance.write", "finance.approve", "finance.admin"}, nil, nil, true)
	for _, r := range []struct{ method, path string }{
		{"GET", "/v1/bills"}, {"POST", "/v1/bills"}, {"GET", billPath(b.ID, "")}, {"PUT", billPath(b.ID, "")},
		{"POST", billPath(b.ID, "/request-approval")}, {"POST", billPath(b.ID, "/approve")}, {"POST", billPath(b.ID, "/pay")},
		{"POST", billPath(b.ID, "/cancel")}, {"POST", billPath(b.ID, "/void")}, {"GET", "/v1/reports/payables"},
	} {
		if code := e.do(employee, r.method, r.path, obj{}, nil); code != 403 {
			t.Errorf("employee %s %s = %d, want 403", r.method, r.path, code)
		}
		if code := e.do("", r.method, r.path, obj{}, nil); code != 401 {
			t.Errorf("anonymous %s %s = %d, want 401", r.method, r.path, code)
		}
		if r.method != "GET" {
			if code := e.do(tm.reader, r.method, r.path, obj{}, nil); code != 403 {
				t.Errorf("reader %s %s = %d, want 403", r.method, r.path, code)
			}
		}
	}
	// The store refuses an own-only principal too.
	own := &Principal{Subject: "person_1", Permissions: []string{PermAdmin}, OwnOnly: true}
	if _, err := e.app.store.GetBill(context.Background(), own, b.ID); err != ErrNotFound {
		t.Errorf("own-only read: %v", err)
	}
	// Party and project scopes.
	elsewhere := e.party(adminTok, "Elsewhere", "vendor")
	for name, tok := range map[string]string{
		"party":   e.token("p", []string{"finance.write", "finance.approve"}, []int64{elsewhere}, nil, false),
		"project": e.token("q", []string{"finance.write", "finance.approve"}, nil, []string{"ELSE"}, false),
	} {
		e.must(404, tok, "GET", billPath(b.ID, ""), nil, nil)
		e.must(404, tok, "POST", billPath(b.ID, "/approve"), nil, nil)
		e.must(404, tok, "POST", billPath(b.ID, "/cancel"), obj{"reason": "x"}, nil)
		var list struct {
			Items []Bill `json:"items"`
		}
		e.must(200, tok, "GET", "/v1/bills", nil, &list)
		var rep Payables
		e.must(200, tok, "GET", "/v1/reports/payables?days=60", nil, &rep)
		if len(list.Items) != 0 || len(rep.DueSoon) != 0 || len(rep.Totals) != 0 {
			t.Errorf("%s scope sees bills: %+v %+v", name, list, rep)
		}
		if code := e.do(tok, "POST", "/v1/bills", billBody(tm.vendor, "AC-2", obj{"project": "OPS"}), nil); code != 422 {
			t.Errorf("%s scope recorded a bill outside it: %d", name, code)
		}
	}
}

func TestPayablesDueAndOverdue(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	due := func(number, date, cur string, unit int64) Bill {
		return e.bill(tm.maker, tm.vendor, number, obj{"due_date": date, "currency": cur}, line("x", 1000, unit))
	}
	late := due("D-1", "2026-11-24", "USD", 100) // overdue by a day
	due("D-2", "2026-11-25", "USD", 200)         // due today: not overdue
	due("D-3", "2026-12-09", "USD", 400)         // the last day of the 14
	due("D-4", "2026-12-10", "USD", 800)         // later
	due("D-5", "2026-11-01", "EUR", 7000)
	paid := due("D-6", "2026-11-01", "USD", 1600)
	gone := due("D-7", "2026-11-01", "USD", 3200)
	e.must(200, tm.approver, "POST", billPath(paid.ID, "/approve"), nil, nil)
	e.must(200, tm.payer, "POST", billPath(paid.ID, "/pay"), obj{"paid_on": "2026-11-20"}, nil)
	e.must(200, tm.maker, "POST", billPath(gone.ID, "/cancel"), obj{"reason": "x"}, nil)
	e.must(200, tm.approver, "POST", billPath(late.ID, "/approve"), nil, nil)

	var rep Payables
	e.must(200, tm.reader, "GET", "/v1/reports/payables", nil, &rep)
	numbers := func(bs []Bill) string {
		var s []string
		for _, b := range bs {
			s = append(s, b.SupplierNumber)
		}
		return strings.Join(s, ",")
	}
	want := []PayableTotal{
		{Currency: "EUR", OverdueMinor: 7000, OpenMinor: 7000, UnapprovedMinor: 7000},
		{Currency: "USD", OverdueMinor: 100, DueSoonMinor: 600, OpenMinor: 1500, UnapprovedMinor: 1400},
	}
	if rep.AsOf != "2026-11-25" || numbers(rep.Overdue) != "D-5,D-1" || numbers(rep.DueSoon) != "D-2,D-3" || !slices.Equal(rep.Totals, want) {
		t.Fatalf("%s %s %+v", numbers(rep.Overdue), numbers(rep.DueSoon), rep.Totals)
	}
	var list struct {
		Items []Bill `json:"items"`
	}
	e.must(200, tm.reader, "GET", "/v1/bills?overdue=true", nil, &list)
	if numbers(list.Items) != "D-5,D-1" {
		t.Fatal(numbers(list.Items))
	}
	e.must(422, tm.reader, "GET", "/v1/reports/payables?days=0", nil, nil)
	e.must(422, tm.reader, "GET", "/v1/bills?status=bogus", nil, nil)
}

func TestVendorErasureAndRetentionOfBills(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	var po PurchaseOrder
	e.must(201, tm.maker, "POST", "/v1/purchase-orders", obj{"vendor_id": tm.vendor, "lines": []obj{line("x", 1000, 100)}}, &po)
	e.must(200, tm.approver, "POST", "/v1/purchase-orders/"+id(po.ID)+"/approve", nil, nil)
	draft := e.bill(tm.maker, tm.vendor, "E-1", obj{"notes": "call Ann", "bill_date": "2026-11-02"})
	paid := e.bill(tm.maker, tm.vendor, "E-2", obj{"notes": "call Ann", "po_id": po.ID})
	owed := e.bill(tm.maker, tm.vendor, "E-3", obj{"bill_date": "2026-11-03"})
	e.must(200, tm.approver, "POST", billPath(paid.ID, "/approve"), nil, nil)
	e.must(200, tm.approver, "POST", billPath(owed.ID, "/approve"), nil, nil)
	e.must(200, tm.payer, "POST", billPath(paid.ID, "/pay"), obj{"paid_on": "2026-11-25"}, nil)
	// A party with bills stays a vendor.
	e.must(409, adminTok, "PATCH", "/v1/parties/"+id(tm.vendor), obj{"kind": "customer"}, nil)

	var rep ErasureReport
	e.must(200, adminTok, "POST", "/v1/parties/"+id(tm.vendor)+"/erase", nil, &rep)
	kept := map[string]int{}
	for _, r := range rep.Retained {
		kept[r.Class] = r.Count
	}
	if kept["finance-bill"] != 1 || kept["finance-bill-unpaid"] != 1 || rep.DeletedDrafts != 1 {
		t.Fatalf("%+v", rep)
	}
	e.must(404, adminTok, "GET", billPath(draft.ID, ""), nil, nil)
	var got Bill
	e.must(200, adminTok, "GET", billPath(paid.ID, ""), nil, &got)
	if got.Notes != "" || got.VendorSnapshot == nil || got.VendorSnapshot.Name != "Parts Ltd" {
		t.Fatalf("%+v", got)
	}
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "E-4", nil), nil)

	// Seven years on: the paid bill and its order go; the unpaid one and so the vendor stay.
	e.advance(8 * 366 * 24 * time.Hour)
	pr, err := e.app.Purge(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pr.Bills != 1 || pr.ErasedParties != 0 {
		t.Fatalf("%+v", pr)
	}
	e.must(404, adminTok, "GET", billPath(paid.ID, ""), nil, nil)
	e.must(200, adminTok, "GET", billPath(owed.ID, ""), nil, nil)
}

// ---- with can-core -----------------------------------------------------------------------------

type coreBills struct {
	e      *env
	core   *fakecore.Core
	vendor int64
	n      int
}

func newCoreBills(t *testing.T) *coreBills {
	e, core := queueEnv(t)
	return &coreBills{e: e, core: core, vendor: e.party(adminTok, "Parts Ltd", "vendor")}
}

func (c *coreBills) bill() Bill {
	c.n++
	return c.e.bill(writerPAT, c.vendor, "CB-"+id(int64(c.n)), obj{"bill_date": time.Date(2026, 1, c.n, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)})
}

func (c *coreBills) request(b Bill) CoreApproval {
	c.e.t.Helper()
	var out CoreApproval
	c.e.must(200, writerPAT, "POST", billPath(b.ID, "/request-approval"), nil, &out)
	return out
}

func (c *coreBills) get(b Bill) Bill {
	c.e.t.Helper()
	var got Bill
	c.e.must(200, adminTok, "GET", billPath(b.ID, ""), nil, &got)
	return got
}

func TestBillApprovalThroughCanCore(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	b := c.bill()
	// Nothing but the engine approves: not finance.approve, not the bootstrap admin.
	e.must(409, approverPAT, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(409, adminTok, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(403, adminPAT, "POST", billPath(b.ID, "/approve"), nil, nil) // her own, whatever else

	out := c.request(b)
	if again := c.request(b); again.ApprovalID != out.ApprovalID || len(c.core.Approvals) != 1 {
		t.Fatalf("a second request: %+v %d", again, len(c.core.Approvals))
	}
	a := c.core.Approvals[0]
	if a.Type != "bill" || a.Requester != "user:alice" || a.Amount != b.TotalMinor || !slices.Equal(a.Exclude, []string{"user:alice"}) {
		t.Fatalf("%+v", a)
	}
	if strings.Contains(a.Title+string(a.Payload), "CB-") || strings.Contains(a.Title+string(a.Payload), "Parts") {
		t.Fatalf("can-core was told more than ids and amounts: %q %s", a.Title, a.Payload)
	}
	if got := c.get(b); got.Status != BillDraft || got.Approval != "pending" {
		t.Fatalf("%+v", got)
	}
	e.must(409, approverPAT, "POST", billPath(b.ID, "/approve"), nil, nil) // still open
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	got := c.get(b)
	if got.Status != BillApproved || *got.ApprovedBy != "user:bob" {
		t.Fatalf("%+v", got)
	}
	e.decided(c.core, out.ApprovalID, "rejected", "user:bob") // a redelivery or late event changes nothing
	if c.get(b).Status != BillApproved {
		t.Fatal("a second decision undid the approval")
	}
}

func TestBillCoreDecisionsCannotBypass(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	draft := func(why string, b Bill) {
		t.Helper()
		if got := c.get(b); got.Status != BillDraft || got.ApprovedBy != nil {
			t.Errorf("%s: %+v", why, got)
		}
	}
	for why, approvers := range map[string][]string{
		"the requester":        {"user:alice"},
		"requester among more": {"user:bob", "USER:Alice"},
		"no approver named":    {},
		"an empty approver":    {""},
	} {
		b := c.bill()
		e.decided(c.core, c.request(b).ApprovalID, "approved", approvers...)
		draft(why, b)
		if c.get(b).Approval != "rejected" {
			t.Errorf("%s: not marked rejected", why)
		}
	}

	// A delegate approving for someone who made the bill.
	delegated := c.bill()
	out := c.request(delegated)
	ev, _ := c.core.DecideBy(out.ApprovalID, "approved", "user:bob")
	var data map[string]any
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		t.Fatal(err)
	}
	data["on_behalf_of"] = []string{"user:alice"}
	ev.Data, _ = json.Marshal(data)
	if code := e.deliver(t, ev); code != 204 {
		t.Fatal(code)
	}
	draft("delegation round the creator", delegated)

	// An editor who did not ask cannot approve either, and is excluded from the request.
	carol := writerPAT + "2"
	c.core.AddToken(carol, fakecore.Token{Subject: "user:carol", Permissions: []string{PermWrite}})
	edited := c.bill()
	e.must(200, carol, "PUT", billPath(edited.ID, ""), billBody(c.vendor, edited.SupplierNumber, nil), nil)
	out = c.request(edited)
	if got := c.core.Approvals[len(c.core.Approvals)-1].Exclude; !slices.Equal(got, []string{"user:alice", "user:carol"}) {
		t.Errorf("exclude = %v", got)
	}
	e.decided(c.core, out.ApprovalID, "approved", "user:carol")
	draft("an editor", edited)

	// Edited after the request: the decision was about other content.
	changed := c.bill()
	out = c.request(changed)
	e.must(200, writerPAT, "PUT", billPath(changed.ID, ""), billBody(c.vendor, changed.SupplierNumber, nil, line("far more", 1000, 99999999)), nil)
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	draft("a stale decision", changed)
	e.must(409, approverPAT, "POST", billPath(changed.ID, "/approve"), nil, nil)
	out2 := c.request(changed)
	if out2.ApprovalID == out.ApprovalID {
		t.Fatal("the old request was reused")
	}
	e.decided(c.core, out2.ApprovalID, "approved", "user:bob")
	if c.get(changed).Status != BillApproved {
		t.Fatal("not approved")
	}

	for _, outcome := range []string{"rejected", "cancelled", "expired"} {
		b := c.bill()
		first := c.request(b)
		e.decided(c.core, first.ApprovalID, outcome, "user:bob")
		draft(outcome, b)
		if c.request(b).ApprovalID == first.ApprovalID {
			t.Errorf("%s: cannot ask again", outcome)
		}
	}

	// A cancelled bill is not revived, and its request is withdrawn.
	gone := c.bill()
	out = c.request(gone)
	e.must(200, writerPAT, "POST", billPath(gone.ID, "/cancel"), obj{"reason": "x"}, nil)
	e.mustSync()
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	if c.get(gone).Status != BillCancelled {
		t.Fatal("a cancelled bill was approved")
	}
}

func TestBillApprovalFailsClosedWithoutCanCore(t *testing.T) {
	c := newCoreBills(t)
	b := c.bill()
	c.e.must(200, writerPAT, "GET", billPath(b.ID, ""), nil, nil) // the token is introspected and cached
	c.core.SetDown(true)
	c.e.must(503, writerPAT, "POST", billPath(b.ID, "/request-approval"), nil, nil)
	if got := c.get(b); got.Status != BillDraft || got.Approval != "queued" {
		t.Fatalf("%+v", got)
	}
	c.e.must(409, adminTok, "POST", billPath(b.ID, "/approve"), nil, nil)
	c.core.SetDown(false)
	c.e.mustSync() // the queued request goes out
	if c.get(b).Approval != "pending" || len(c.core.Approvals) != 1 {
		t.Fatalf("not sent: %+v", c.get(b))
	}
}

// An approval that cannot be applied is kept, and still does not let a bill through that breaks a rule.
func TestBillApprovedButNotApplicable(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	var po PurchaseOrder
	e.must(201, writerPAT, "POST", "/v1/purchase-orders", obj{"vendor_id": c.vendor, "lines": []obj{line("x", 1000, 10000)}}, &po)
	// Purchase orders are decided by the engine here too.
	var ap CoreApproval
	e.must(200, writerPAT, "POST", "/v1/purchase-orders/"+id(po.ID)+"/request-approval", nil, &ap)
	e.decided(c.core, ap.ApprovalID, "approved", "user:bob")
	b := e.bill(writerPAT, c.vendor, "NA-1", obj{"po_id": po.ID})
	out := c.request(b)
	e.must(200, writerPAT, "POST", "/v1/purchase-orders/"+id(po.ID)+"/status", obj{"status": "cancelled"}, nil)
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	if got := c.get(b); got.Status != BillDraft || got.Approval != "approved" {
		t.Fatalf("%+v", got)
	}
	e.must(422, approverPAT, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(403, adminPAT, "POST", billPath(b.ID, "/approve"), nil, nil)
	if got := c.get(b); got.Status != BillDraft {
		t.Fatalf("%+v", got)
	}
}

// A bill in scope does not open its purchase order: the match is for those who can load the order.
func TestBillPurchaseOrderMatchStaysInScope(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	var po PurchaseOrder // no project: invisible to a project-limited token
	e.must(201, tm.maker, "POST", "/v1/purchase-orders", obj{"vendor_id": tm.vendor, "lines": []obj{line("x", 1000, 987600)}}, &po)
	e.must(200, tm.approver, "POST", "/v1/purchase-orders/"+id(po.ID)+"/approve", nil, &po)
	a := e.bill(tm.maker, tm.vendor, "A-1", obj{"po_id": po.ID, "project": "AAA"}, line("a", 1000, 11100))
	e.bill(tm.maker, tm.vendor, "B-1", obj{"po_id": po.ID, "project": "BBB", "bill_date": "2026-11-02"}, line("b", 1000, 2222200))
	scoped := e.token("aaa", []string{"finance.write", "finance.approve"}, nil, []string{"AAA"}, false)
	e.must(404, scoped, "GET", "/v1/purchase-orders/"+id(po.ID), nil, nil)

	hidden := func(what string, body []byte) {
		t.Helper()
		for _, secret := range []string{*po.Number, "987600", "2222200", "2233300", "2233400", "billed_minor", `"purchase_order"`} {
			if strings.Contains(string(body), secret) {
				t.Errorf("%s shows %q: %s", what, secret, body)
			}
		}
	}
	code, _, body := e.req(scoped, "GET", billPath(a.ID, ""), nil)
	if code != 200 {
		t.Fatal(code)
	}
	hidden("GET", body)
	// Nor does replaying a create that a wider token of the same subject made.
	wide := e.token("same", []string{"finance.write"}, nil, nil, false)
	narrow := e.token("same", []string{"finance.write"}, nil, []string{"AAA"}, false)
	again := billBody(tm.vendor, "A-2", obj{"po_id": po.ID, "project": "AAA", "bill_date": "2026-11-03"}, line("c", 1000, 100))
	e.must(201, wide, "POST", "/v1/bills", again, nil, "Idempotency-Key", "scope-replay-01")
	code, _, body = e.req(narrow, "POST", "/v1/bills", again, "Idempotency-Key", "scope-replay-01")
	if code != 200 {
		t.Fatalf("replay = %d %s", code, body)
	}
	hidden("replay", body)
	// Changing the bill would need the order: refused, and the answer says nothing about it.
	code, _, body = e.req(scoped, "PUT", billPath(a.ID, ""), billBody(tm.vendor, "A-1", obj{"project": "AAA"}))
	if code != 409 {
		t.Fatalf("PUT = %d %s", code, body)
	}
	hidden("PUT", body)
	// Nor do approval or payment errors once the order is cancelled.
	e.must(200, tm.maker, "POST", "/v1/purchase-orders/"+id(po.ID)+"/status", obj{"status": "cancelled"}, nil)
	code, _, body = e.req(scoped, "POST", billPath(a.ID, "/approve"), nil)
	if code != 422 || strings.Contains(string(body), "cancelled") {
		t.Errorf("approve = %d %s", code, body)
	}
	// Someone who can load the order still sees the whole match.
	var got Bill
	e.must(200, tm.reader, "GET", billPath(a.ID, ""), nil, &got)
	if m := got.PurchaseOrder; m == nil || m.BilledMinor != 2233400 || !m.Over {
		t.Fatalf("%+v", got.PurchaseOrder)
	}
}

func TestBillOfACancelledOrderIsNotPaid(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	var po PurchaseOrder
	e.must(201, tm.maker, "POST", "/v1/purchase-orders", obj{"vendor_id": tm.vendor, "lines": []obj{line("x", 1000, 10000)}}, &po)
	e.must(200, tm.approver, "POST", "/v1/purchase-orders/"+id(po.ID)+"/approve", nil, nil)
	b := e.bill(tm.maker, tm.vendor, "C-1", obj{"po_id": po.ID})
	e.must(200, tm.approver, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(200, tm.maker, "POST", "/v1/purchase-orders/"+id(po.ID)+"/status", obj{"status": "cancelled"}, nil)
	e.must(409, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-25"}, nil)
	e.must(200, tm.approver, "POST", billPath(b.ID, "/void"), obj{"reason": "order cancelled"}, nil)
}

func TestBillRoundingCountsOnlyLinesWithAnAmount(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	lines := []obj{line("goods", 1000, 100)}
	for range 20 {
		lines = append(lines, line("free", 1000, 0))
	}
	e.must(422, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "Z-1", obj{"total_minor": 102}, lines...), nil)
	e.must(201, tm.maker, "POST", "/v1/bills", billBody(tm.vendor, "Z-1", obj{"total_minor": 101}, lines...), nil)
}

// Retention runs from the latest of the bill date, approval and payment, not from an old bill date.
func TestBillRetentionRunsFromPayment(t *testing.T) {
	e := newEnv(t)
	tm := newBillTeam(e)
	b := e.bill(tm.maker, tm.vendor, "OLD-1", obj{"bill_date": "2015-01-01", "due_date": "2015-02-01"})
	e.must(200, tm.approver, "POST", billPath(b.ID, "/approve"), nil, nil)
	e.must(200, tm.payer, "POST", billPath(b.ID, "/pay"), obj{"paid_on": "2026-11-25"}, nil)
	for _, c := range []struct {
		after time.Duration
		bills int64
	}{{0, 0}, {6 * 365 * 24 * time.Hour, 0}, {2 * 366 * 24 * time.Hour, 1}} {
		e.advance(c.after)
		rep, err := e.app.Purge(context.Background())
		if err != nil || rep.Bills != c.bills {
			t.Fatalf("after %s: %+v %v", c.after, rep, err)
		}
	}
}

// A request that did not say the order was over is asked again when another bill takes it over.
func TestBillIsAskedAgainWhenTheOrderGoesOver(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	var po PurchaseOrder
	e.must(201, writerPAT, "POST", "/v1/purchase-orders", obj{"vendor_id": c.vendor, "lines": []obj{line("x", 1000, 15000)}}, &po)
	var ap CoreApproval
	e.must(200, writerPAT, "POST", "/v1/purchase-orders/"+id(po.ID)+"/request-approval", nil, &ap)
	e.decided(c.core, ap.ApprovalID, "approved", "user:bob")

	first := e.bill(writerPAT, c.vendor, "O-1", obj{"po_id": po.ID})
	out := c.request(first)
	if p := string(c.core.Approvals[len(c.core.Approvals)-1].Payload); strings.Contains(p, "over_purchase_order") {
		t.Fatal(p)
	}
	e.bill(writerPAT, c.vendor, "O-2", obj{"po_id": po.ID, "bill_date": "2026-11-02"})
	// The old request's decision no longer counts, even before it is withdrawn in can-core.
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	if got := c.get(first); got.Status != BillDraft {
		t.Fatalf("approved on stale information: %+v", got)
	}
	e.mustSync()
	last := c.core.Approvals[len(c.core.Approvals)-1]
	if last.ID == out.ApprovalID || last.Requester != "user:alice" || !strings.Contains(string(last.Payload), `"over_purchase_order":"yes"`) {
		t.Fatalf("%+v %s", last, last.Payload)
	}
	e.decided(c.core, last.ID, "approved", "user:bob")
	if got := c.get(first); got.Status != BillApproved {
		t.Fatalf("%+v", got)
	}
}

// can-core takes at most 20 excluded subjects. Rather than leave one out, who may change or ask
// about a bill stops there, and the bill can still be approved by somebody else.
func TestBillWithManyEditorsCanStillBeApproved(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	b := c.bill()
	body := billBody(c.vendor, b.SupplierNumber, obj{"bill_date": b.BillDate})
	tok := func(i int) string {
		s := finPAT + "E" + id(int64(i))
		c.core.AddToken(s, fakecore.Token{Subject: "user:ed" + id(int64(i)), Permissions: []string{PermWrite}})
		return s
	}
	for i := 1; i < modapproval.MaxExclude; i++ { // with its maker: as many as fit
		e.must(200, tok(i), "PUT", billPath(b.ID, ""), body, nil)
	}
	last := tok(modapproval.MaxExclude)
	e.must(409, last, "PUT", billPath(b.ID, ""), body, nil)
	e.must(409, last, "POST", billPath(b.ID, "/request-approval"), nil, nil)
	e.must(200, tok(1), "PUT", billPath(b.ID, ""), body, nil) // who is already counted carries on
	out := c.request(b)
	if a := c.core.Approvals[len(c.core.Approvals)-1]; len(a.Exclude) != modapproval.MaxExclude {
		t.Fatalf("%d excluded", len(a.Exclude))
	}
	e.decided(c.core, out.ApprovalID, "approved", "user:bob")
	if got := c.get(b); got.Status != BillApproved {
		t.Fatalf("%+v", got)
	}
}

// Somebody else asking for approval while a request is open cannot approve either.
func TestASecondRequesterCannotApproveTheBill(t *testing.T) {
	c := newCoreBills(t)
	e := c.e
	b := c.bill()
	first := c.request(b)
	e.must(200, bobWriter, "POST", billPath(b.ID, "/request-approval"), nil, nil)
	e.mustSync()
	now := c.core.Approvals[len(c.core.Approvals)-1]
	if now.ID == first.ApprovalID || now.Requester != "user:alice" || !slices.Contains(now.Exclude, "user:bob") {
		t.Fatalf("%+v", now)
	}
	if c.core.Approvals[0].Status != "cancelled" {
		t.Fatalf("%+v", c.core.Approvals[0])
	}
	// Asking again replaces nothing.
	n := len(c.core.Approvals)
	e.must(200, bobWriter, "POST", billPath(b.ID, "/request-approval"), nil, nil)
	if len(c.core.Approvals) != n {
		t.Fatalf("%d requests", len(c.core.Approvals))
	}
	e.decided(c.core, now.ID, "approved", "user:bob")
	if got := c.get(b); got.Status != BillDraft {
		t.Fatalf("approved by somebody who asked: %+v", got)
	}
	// Nor after asking afresh: they stay recorded.
	again := c.request(b)
	e.decided(c.core, again.ApprovalID, "approved", "user:bob")
	if got := c.get(b); got.Status != BillDraft {
		t.Fatalf("%+v", got)
	}
	third := c.request(b)
	e.decided(c.core, third.ApprovalID, "approved", "user:carol")
	if got := c.get(b); got.Status != BillApproved {
		t.Fatalf("%+v", got)
	}
}

// The request says whether the order is over, which other bills change. A request whose answer was
// lost is replaced when it would now say something else, instead of being refused forever.
func TestBillRequestWithALostAnswerSurvivesAChange(t *testing.T) {
	for _, askedAgain := range []bool{false, true} {
		lostAnswerThenChange(t, askedAgain)
	}
}

func lostAnswerThenChange(t *testing.T, askedAgain bool) {
	t.Helper()
	c := newCoreBills(t)
	e := c.e
	var po PurchaseOrder
	e.must(201, writerPAT, "POST", "/v1/purchase-orders", obj{"vendor_id": c.vendor, "lines": []obj{line("x", 1000, 15000)}}, &po)
	var ap CoreApproval
	e.must(200, writerPAT, "POST", "/v1/purchase-orders/"+id(po.ID)+"/request-approval", nil, &ap)
	e.decided(c.core, ap.ApprovalID, "approved", "user:bob")
	first := e.bill(writerPAT, c.vendor, "L-1", obj{"po_id": po.ID})
	second := e.bill(writerPAT, c.vendor, "L-2", obj{"po_id": po.ID, "bill_date": "2026-11-02"})
	c.core.LoseApprovalReplies = 1
	e.must(503, writerPAT, "POST", billPath(first.ID, "/request-approval"), nil, nil)
	orphan := c.core.Approvals[len(c.core.Approvals)-1]
	e.must(200, writerPAT, "POST", billPath(second.ID, "/cancel"), obj{"reason": "wrong"}, nil)

	if askedAgain { // the person's own retry sends it under the new ref at once
		if out := c.request(first); out.ApprovalID == "" || out.ApprovalID == orphan.ID {
			t.Fatalf("%+v", out)
		}
	} else {
		e.mustSync() // refused as a different request: a new ref
		e.mustSync() // sent under it
	}
	e.mustSync() // the old one withdrawn
	last := c.core.Approvals[len(c.core.Approvals)-1]
	if last.ID == orphan.ID || strings.Contains(string(last.Payload), "over_purchase_order") || orphan.Status != "cancelled" {
		t.Fatalf("orphan %+v, last %+v %s", orphan, last, last.Payload)
	}
	e.decided(c.core, last.ID, "approved", "user:bob")
	if got := c.get(first); got.Status != BillApproved {
		t.Fatalf("%+v", got)
	}
}
