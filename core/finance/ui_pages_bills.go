package finance

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/modapproval"
	"github.com/dodwmd/companyinacan/core/uikit/session"
)

// ---- supplier bills (specs/074-supplier-bills) ------------------------------------------------

type billsData struct {
	Items    []Bill
	Names    map[int64]string
	Status   string
	Statuses []string
	Overdue  bool
	Pager    pager
	Write    bool
}

func (u *UI) billNames(c *uiCtx, lists ...[]Bill) (map[int64]string, error) {
	var ids []int64
	for _, l := range lists {
		for _, b := range l {
			ids = append(ids, b.VendorID)
		}
	}
	return u.Store.PartyNames(c.ctx(), c.p, ids)
}

func (u *UI) bills(c *uiCtx) error {
	before, err := c.cursor()
	if err != nil {
		return err
	}
	f := BillFilter{Status: c.q("status"), Overdue: c.q("overdue") == "1"}
	items, next, err := u.Store.ListBills(c.ctx(), c.p, f, before, uiPageSize)
	if err != nil {
		return err
	}
	names, err := u.billNames(c, items)
	if err != nil {
		return err
	}
	u.render(c.w, c.r, c, http.StatusOK, "bills.html", "nav.bills", billsData{Items: items, Names: names, Status: f.Status, Statuses: billStatuses,
		Overdue: f.Overdue, Pager: pager{nextLink("/bills", c.r.URL.Query(), next)}, Write: capsOf(c.p).Write})
	return nil
}

type billsDueData struct {
	R     Payables
	Names map[int64]string
}

func (u *UI) billsDue(c *uiCtx) error {
	rep, err := u.Store.BillsDue(c.ctx(), c.p, 0)
	if err != nil {
		return err
	}
	names, err := u.billNames(c, rep.Overdue, rep.DueSoon)
	if err != nil {
		return err
	}
	u.render(c.w, c.r, c, http.StatusOK, "bills_due.html", "bills.due_title", billsDueData{R: *rep, Names: names})
	return nil
}

type billForm struct {
	Edit    bool
	ID      int64
	Version int64
	Idem    string
	Vendors []Party
	More    bool
	PQ      string
	Orders  []PurchaseOrder
	Names   map[int64]string
	Types   []string
	Rows    []lineRow
	Tax     []TaxRate

	VendorID, POID                                                      int64
	Number, Currency, Project, BillDate, DueDate, Total, Notes          string
	AttachmentName, AttachmentType, AttachmentSize, AttachmentSHA256Hex string
}

// billFormData fills the choices of the bill form.
func (u *UI) billFormData(c *uiCtx, f *billForm) error {
	var err error
	if f.Vendors, f.More, f.PQ, err = c.pickParties("vendor"); err != nil {
		return err
	}
	for _, status := range []string{PoApproved, PoReceived} {
		orders, _, err := u.Store.ListPurchaseOrders(c.ctx(), c.p, status, 0, maxPageSize)
		if err != nil {
			return err
		}
		f.Orders = append(f.Orders, orders...)
	}
	// The current choices stay selectable even when the lists above are cut short.
	if f.VendorID > 0 && !slices.ContainsFunc(f.Vendors, func(p Party) bool { return p.ID == f.VendorID }) {
		names, err := u.Store.PartyNames(c.ctx(), c.p, []int64{f.VendorID})
		if err != nil {
			return err
		}
		f.Vendors = append(f.Vendors, Party{ID: f.VendorID, Name: names[f.VendorID]})
	}
	if f.POID > 0 && !slices.ContainsFunc(f.Orders, func(o PurchaseOrder) bool { return o.ID == f.POID }) {
		o, err := u.Store.GetPurchaseOrder(c.ctx(), c.p, f.POID)
		if err != nil {
			return err
		}
		f.Orders = append(f.Orders, *o)
	}
	ids := make([]int64, 0, len(f.Orders))
	for _, o := range f.Orders {
		ids = append(ids, o.VendorID)
	}
	if f.Names, err = u.Store.PartyNames(c.ctx(), c.p, ids); err != nil {
		return err
	}
	rates, err := u.Store.ListTaxRates(c.ctx())
	if err != nil {
		return err
	}
	f.Tax, f.Types = activeRates(rates), receiptTypes
	return nil
}

func (u *UI) billNew(c *uiCtx) error {
	today := c.today()
	f := billForm{Idem: session.NewToken()[:32], Rows: blankRows(4), BillDate: today,
		DueDate: parseDate(today).AddDate(0, 0, 30).Format(time.DateOnly)}
	if err := u.billFormData(c, &f); err != nil {
		return err
	}
	u.render(c.w, c.r, c, http.StatusOK, "bill_form.html", "bill.new", f)
	return nil
}

func (u *UI) billEdit(c *uiCtx) error {
	id, err := c.id("id")
	if err != nil {
		return err
	}
	b, err := u.Store.GetBill(c.ctx(), c.p, id)
	if err != nil {
		return err
	}
	if b.Status != BillDraft {
		return ErrConflict
	}
	if b.POID != nil && b.PurchaseOrder == nil {
		return errBillPOHidden
	}
	f := billForm{Edit: true, ID: b.ID, Version: b.Version, VendorID: b.VendorID, Number: b.SupplierNumber, Currency: b.Currency, Project: b.Project,
		BillDate: b.BillDate, DueDate: b.DueDate, Notes: b.Notes, Rows: rowsFromLines(b.Lines, b.Currency)}
	if b.POID != nil {
		f.POID = *b.POID
	}
	if b.RoundingMinor != 0 {
		f.Total = FormatMinor(b.TotalMinor, b.Currency)
	}
	if r := b.Attachment; r != nil {
		f.AttachmentName, f.AttachmentType, f.AttachmentSize, f.AttachmentSHA256Hex = r.Filename, r.ContentType, strconv.FormatInt(r.SizeBytes, 10), r.SHA256
	}
	if err := u.billFormData(c, &f); err != nil {
		return err
	}
	u.render(c.w, c.r, c, http.StatusOK, "bill_form.html", "bill.edit", f)
	return nil
}

// billCurrency is what a bill without a currency is in: its order's, else its vendor's, else the
// base currency (the API's rule, priceBill). What cannot be read is left to the write to refuse.
func (u *UI) billCurrency(c *uiCtx, vendorID int64) (string, error) {
	if id, err := parseID(c.form("po_id")); err == nil {
		po, err := u.Store.GetPurchaseOrder(c.ctx(), c.p, id)
		if err == nil {
			return po.Currency, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	v, err := u.Store.GetParty(c.ctx(), c.p, vendorID)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return "", err
	case v.Currency != "":
		return v.Currency, nil
	}
	return u.Cfg.BaseCurrency, nil
}

func (u *UI) billInput(c *uiCtx) (NewBill, error) {
	var in NewBill
	vendor, _ := strconv.ParseInt(c.form("vendor_id"), 10, 64)
	cur := stringsUpper(c.form("currency"))
	if cur == "" {
		// The amounts typed are read in this currency, so it is settled here.
		var err error
		if cur, err = u.billCurrency(c, vendor); err != nil {
			return in, err
		}
	}
	if _, ok := CurrencyExponent(cur); !ok {
		return in, invalid("currency", "unknown currency code")
	}
	lines, err := lineRows(c.r, cur)
	if err != nil {
		return in, err
	}
	in = NewBill{VendorID: vendor, SupplierNumber: c.form("supplier_number"), Currency: cur, Project: strings.ToUpper(c.form("project")),
		BillDate: c.form("bill_date"), DueDate: c.form("due_date"), Notes: c.r.PostForm.Get("notes"), Lines: lines}
	if v := c.form("po_id"); v != "" {
		id, err := parseID(v)
		if err != nil {
			return in, invalid("po_id", "no such purchase order")
		}
		in.POID = &id
	}
	if v := c.form("total"); v != "" {
		total, err := ParseMinor(v, cur)
		if err != nil {
			return in, formProblem("total", err)
		}
		in.TotalMinor = &total
	}
	name, typ, size, sha := c.form("attachment_filename"), c.form("attachment_type"), c.form("attachment_size"), c.form("attachment_sha256")
	if name != "" || size != "" || sha != "" {
		n, err := strconv.ParseInt(size, 10, 64)
		if err != nil {
			return in, invalid("attachment_size", "a whole number of bytes")
		}
		in.Attachment = &Receipt{Filename: name, ContentType: typ, SizeBytes: n, SHA256: strings.ToLower(sha)}
	}
	return in, nil
}

func (u *UI) billCreate(c *uiCtx) error {
	idem, err := formIdem(c.r)
	if err != nil {
		return err
	}
	in, err := u.billInput(c)
	if err != nil {
		return err
	}
	b, _, err := u.Store.CreateBill(c.ctx(), c.p, in, idem)
	if err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(b.ID), "flash.saved")
}

// billAction reads the id and record version of a posted change.
func billAction(c *uiCtx) (int64, *int64, error) {
	id, err := c.id("id")
	if err != nil {
		return 0, nil, err
	}
	im, err := ifMatchForm(c.r)
	return id, im, err
}

func (u *UI) billUpdate(c *uiCtx) error {
	id, im, err := billAction(c)
	if err != nil {
		return err
	}
	in, err := u.billInput(c)
	if err != nil {
		return err
	}
	if _, err := u.Store.UpdateBill(c.ctx(), c.p, id, im, in); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.saved")
}

type billData struct {
	B                        Bill
	Vendor                   string
	Engine                   engineView
	CanEdit, CanRequest      bool
	CanApprove, ApproveBlock bool
	CanPay, CanCancel        bool
	CanVoid, PayBlock        bool
	POGone                   bool // the matched order can no longer be billed
	Today                    string
	Version                  int64
}

func (u *UI) bill(c *uiCtx) error {
	id, err := c.id("id")
	if err != nil {
		return err
	}
	b, err := u.Store.GetBill(c.ctx(), c.p, id)
	if err != nil {
		return err
	}
	names, err := u.Store.PartyNames(c.ctx(), c.p, []int64{b.VendorID})
	if err != nil {
		return err
	}
	cp := capsOf(c.p)
	d := billData{B: *b, Vendor: names[b.VendorID], Today: c.today(), Version: b.Version}
	if d.Engine, err = u.Store.engineView(c.ctx(), apBill, id, false); err != nil {
		return err
	}
	draft := b.Status == BillDraft
	d.CanEdit = cp.Write && draft && (b.POID == nil || b.PurchaseOrder != nil)
	d.CanCancel = cp.Write && draft
	d.CanRequest = d.Engine.On && cp.Write && draft && (d.Engine.State == "" || d.Engine.State == modapproval.Rejected)
	d.CanApprove = cp.Approve && draft && d.Engine.MayApprove()
	d.ApproveBlock = d.CanApprove && c.selfMade(b.mayNotApprove()...)
	if m := b.PurchaseOrder; m != nil {
		d.POGone = b.Status == BillApproved && m.Status != PoApproved && m.Status != PoReceived
	}
	d.CanPay = cp.Write && b.Status == BillApproved && !d.POGone
	d.PayBlock = d.CanPay && c.selfMade(b.involved()...)
	d.CanPay = d.CanPay && !d.PayBlock
	d.CanVoid = cp.Approve && b.Status == BillApproved
	u.render(c.w, c.r, c, http.StatusOK, "bill.html", "bill.title", d)
	return nil
}

func (u *UI) billRequestApproval(c *uiCtx) error {
	id, err := c.id("id")
	if err != nil {
		return err
	}
	if _, err := u.Store.RequestBillApproval(c.ctx(), c.p, id); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.requested")
}

func (u *UI) billApprove(c *uiCtx) error {
	id, im, err := billAction(c)
	if err != nil {
		return err
	}
	if _, err := u.Store.ApproveBill(c.ctx(), c.p, id, im); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.approved")
}

func (u *UI) billPay(c *uiCtx) error {
	id, im, err := billAction(c)
	if err != nil {
		return err
	}
	in := BillPayment{PaidOn: c.form("paid_on"), Method: c.form("method"), Reference: c.form("reference")}
	if _, err := u.Store.PayBill(c.ctx(), c.p, id, im, in); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.paid")
}

func (u *UI) billCancel(c *uiCtx) error {
	id, im, err := billAction(c)
	if err != nil {
		return err
	}
	if _, err := u.Store.CancelBill(c.ctx(), c.p, id, im, c.form("reason")); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.saved")
}

func (u *UI) billVoid(c *uiCtx) error {
	id, im, err := billAction(c)
	if err != nil {
		return err
	}
	if _, err := u.Store.VoidBill(c.ctx(), c.p, id, im, c.form("reason")); err != nil {
		return err
	}
	return c.redirect("/bills/"+itoa(id), "flash.saved")
}
