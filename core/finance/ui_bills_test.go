package finance

import (
	"net/url"
	"testing"
)

// Record, approve and pay a supplier bill through the pages (specs/074-supplier-bills).
func TestUISupplierBillFlow(t *testing.T) {
	w := newWorld(t)
	vr := w.writer.post("/parties", url.Values{"kind": {"vendor"}, "name": {"Parts Ltd"}, "currency": {"USD"}})
	vendor := locID(t, vr.Header().Get("Location"), "/parties/")
	form := url.Values{"vendor_id": {vendor}, "supplier_number": {"PL-9"}, "currency": {"USD"}, "bill_date": {"2026-11-01"}, "due_date": {"2026-11-10"},
		"idem": {"bill-ui-key-001"}, "desc": {"Widgets"}, "qty": {"10"}, "price": {"2.50"}, "disc": {""}, "tax": {""}, "sku": {""}, "total": {"25.01"}}
	r := w.writer.post("/bills", form)
	status(t, r, 303)
	bill := locID(t, r.Header().Get("Location"), "/bills/")
	form.Set("idem", "bill-ui-key-002")
	form.Set("supplier_number", "pl 9")
	status(t, w.writer.post("/bills", form), 409)

	// The recorder holds finance.approve and still cannot approve.
	page := w.writer.get("/bills/" + bill)
	mustHave(t, page, "PL-9", "25.01", "Rounding", "disabled")
	mustNot(t, page, `action="/bills/`+bill+`/approve"`)
	mustNot(t, page, `action="/bills/`+bill+`/pay"`)
	status(t, w.writer.post("/bills/"+bill+"/approve", url.Values{"version": {"1"}}), 403)
	status(t, w.approver.post("/bills/"+bill+"/approve", url.Values{"version": {""}}), 400)
	mustHave(t, w.approver.get("/approvals"), "PL-9")
	mustHave(t, w.readonly.get("/bills/due"), "PL-9", "Overdue")
	status(t, w.approver.post("/bills/"+bill+"/approve", url.Values{"version": {"1"}}), 303)
	status(t, w.writer.get("/bills/"+bill+"/edit"), 409)
	mustHave(t, w.writer.get("/bills/"+bill), `action="/bills/`+bill+`/pay"`)
	status(t, w.writer.post("/bills/"+bill+"/pay", url.Values{"version": {"2"}, "paid_on": {"2026-11-25"}, "method": {"bank"}}), 303)
	mustHave(t, w.readonly.get("/bills/"+bill), "Paid", "2026-11-25")
	mustNot(t, w.readonly.get("/bills/due"), "PL-9")
}
