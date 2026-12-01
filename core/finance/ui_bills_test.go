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
	// The recorder is told why they cannot record the payment, and cannot by posting either.
	page = w.writer.get("/bills/" + bill)
	mustHave(t, page, "someone else must record its payment")
	mustNot(t, page, `action="/bills/`+bill+`/pay"`)
	pay := url.Values{"version": {"2"}, "paid_on": {"2026-11-25"}, "method": {"bank"}}
	status(t, w.writer.post("/bills/"+bill+"/pay", pay), 403)
	mustHave(t, w.admin.get("/bills/"+bill), `action="/bills/`+bill+`/pay"`)
	status(t, w.admin.post("/bills/"+bill+"/pay", url.Values{"version": {"2"}, "paid_on": {"2026-11-25"}, "method": {"bank"}}), 303)
	mustHave(t, w.readonly.get("/bills/"+bill), "Paid", "2026-11-25")
	mustNot(t, w.readonly.get("/bills/due"), "PL-9")
}

// A project-limited session sees its bill but nothing of an order outside its scope.
func TestUIBillHidesAnOrderOutsideScope(t *testing.T) {
	w := newWorld(t)
	vr := w.writer.post("/parties", url.Values{"kind": {"vendor"}, "name": {"Parts Ltd"}, "currency": {"USD"}})
	vendor := locID(t, vr.Header().Get("Location"), "/parties/")
	po := w.writer.post("/purchase-orders", url.Values{"vendor_id": {vendor}, "currency": {"USD"}, "idem": {"po-scope-000001"}, "desc": {"Widgets"}, "qty": {"1"}, "price": {"9876.00"}, "disc": {""}, "tax": {""}, "sku": {""}})
	poID := locID(t, po.Header().Get("Location"), "/purchase-orders/")
	status(t, w.approver.post("/purchase-orders/"+poID+"/approve", nil), 303)
	r := w.writer.post("/bills", url.Values{"vendor_id": {vendor}, "supplier_number": {"PL-1"}, "po_id": {poID}, "project": {"AAA"}, "currency": {"USD"}, "bill_date": {"2026-11-01"},
		"due_date": {"2026-12-01"}, "idem": {"bill-scope-00001"}, "desc": {"Widgets"}, "qty": {"1"}, "price": {"1.00"}, "disc": {""}, "tax": {""}, "sku": {""}})
	status(t, r, 303)
	bill := locID(t, r.Header().Get("Location"), "/bills/")
	scoped := w.u.login(t, w.u.token("user:aaa", []string{"finance.read", "finance.write"}, nil, []string{"AAA"}, false))
	page := scoped.get("/bills/" + bill)
	status(t, page, 200)
	mustHave(t, page, "PL-1")
	for _, secret := range []string{"PO-00001", "9876.00", "9875.00", "/purchase-orders/" + poID, "/bills/" + bill + "/edit"} {
		mustNot(t, page, secret)
	}
	status(t, scoped.get("/bills/"+bill+"/edit"), 409)
	mustHave(t, w.writer.get("/bills/"+bill), "PO-00001", "9876.00")
}

// The new bill form leaves the currency to the order or the vendor, as the API does.
func TestUINewBillTakesTheVendorsCurrency(t *testing.T) {
	w := newWorld(t)
	vr := w.writer.post("/parties", url.Values{"kind": {"vendor"}, "name": {"Tokyo Parts"}, "currency": {"JPY"}})
	vendor := locID(t, vr.Header().Get("Location"), "/parties/")
	mustHave(t, w.writer.get("/bills/new"), `name="currency" value=""`)
	r := w.writer.post("/bills", url.Values{"vendor_id": {vendor}, "supplier_number": {"TP-1"}, "currency": {""}, "bill_date": {"2026-11-01"}, "due_date": {"2026-12-01"},
		"idem": {"bill-ui-cur-0001"}, "desc": {"Widgets"}, "qty": {"1"}, "price": {"2500"}, "disc": {""}, "tax": {""}, "sku": {""}})
	status(t, r, 303)
	page := w.writer.get(r.Header().Get("Location")[:len("/bills/")] + locID(t, r.Header().Get("Location"), "/bills/"))
	mustHave(t, page, "JPY", "2500")
}
