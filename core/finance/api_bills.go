package finance

import (
	"net/http"
	"strconv"
)

// ---- supplier bills (specs/074-supplier-bills) ------------------------------------------------

func (a *api) respondBill(w http.ResponseWriter, b *Bill, err error) {
	if err != nil {
		a.fail(w, err)
		return
	}
	setETag(w, b.Version)
	writeJSON(w, http.StatusOK, b)
}

func (a *api) listBills(w http.ResponseWriter, r *http.Request, p *Principal) {
	before, ok := cursor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	var vendor int64
	if v := q.Get("vendor_id"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			a.fail(w, invalid("vendor_id", "not a party id"))
			return
		}
		vendor = n
	}
	items, next, err := a.store.ListBills(r.Context(), p, BillFilter{Status: q.Get("status"), VendorID: vendor, Overdue: q.Get("overdue") == "true"}, before, queryInt(r, "limit"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.page(w, items, next)
}

func (a *api) payables(w http.ResponseWriter, r *http.Request, p *Principal) {
	days := 0
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			a.fail(w, invalid("days", "between 1 and 366"))
			return
		}
		days = n
	}
	rep, err := a.store.BillsDue(r.Context(), p, days)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (a *api) createBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	idem, ok := validIdemHeader(w, r)
	if !ok {
		return
	}
	var in NewBill
	if !decodeJSON(w, r, &in) {
		return
	}
	b, replayed, err := a.store.CreateBill(r.Context(), p, in, idem)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.created(w, "/v1/bills/"+itoaID(b.ID), b.Version, replayed, b)
}

func (a *api) getBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	b, err := a.store.GetBill(r.Context(), p, id)
	a.respondBill(w, b, err)
}

// billTarget reads the id and If-Match of a change to one bill.
func billTarget(w http.ResponseWriter, r *http.Request) (int64, *int64, bool) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return 0, nil, false
	}
	im, ok := ifMatchHeader(w, r)
	return id, im, ok
}

func (a *api) updateBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, im, ok := billTarget(w, r)
	if !ok {
		return
	}
	var in NewBill
	if !decodeJSON(w, r, &in) {
		return
	}
	b, err := a.store.UpdateBill(r.Context(), p, id, im, in)
	a.respondBill(w, b, err)
}

func (a *api) requestBillApproval(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ap, err := a.store.RequestBillApproval(r.Context(), p, id)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ap)
}

func (a *api) approveBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, im, ok := billTarget(w, r)
	if !ok {
		return
	}
	b, err := a.store.ApproveBill(r.Context(), p, id, im)
	a.respondBill(w, b, err)
}

func (a *api) payBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, im, ok := billTarget(w, r)
	if !ok {
		return
	}
	var in BillPayment
	if !decodeJSON(w, r, &in) {
		return
	}
	b, err := a.store.PayBill(r.Context(), p, id, im, in)
	a.respondBill(w, b, err)
}

type billReason struct {
	Reason string `json:"reason"`
}

func (a *api) cancelBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, im, ok := billTarget(w, r)
	if !ok {
		return
	}
	var in billReason
	if !decodeJSON(w, r, &in) {
		return
	}
	b, err := a.store.CancelBill(r.Context(), p, id, im, in.Reason)
	a.respondBill(w, b, err)
}

func (a *api) voidBill(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, im, ok := billTarget(w, r)
	if !ok {
		return
	}
	var in billReason
	if !decodeJSON(w, r, &in) {
		return
	}
	b, err := a.store.VoidBill(r.Context(), p, id, im, in.Reason)
	a.respondBill(w, b, err)
}
