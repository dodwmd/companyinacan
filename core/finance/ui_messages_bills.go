package finance

// Messages of the supplier bill pages (specs/074-supplier-bills). They join the catalogue of
// ui_messages.go at start-up, like those of the accounting pages.
func init() {
	for k, v := range map[string]string{
		"nav.bills": "Bills",

		"bill.po_gone": "The purchase order of this bill is no longer approved or received, so it cannot be marked paid. Void it and record it again.",
		"bill.pay_own": "You recorded or edited this bill, so someone else must record its payment.",

		"bill.st_draft": "Awaiting approval", "bill.st_approved": "Approved, to pay", "bill.st_paid": "Paid", "bill.st_cancelled": "Cancelled",

		"bills.caption": "Supplier bills", "bills.none": "No bill yet.", "bills.due_title": "Bills due and overdue",
		"bills.due_link": "Due and overdue", "bills.all_link": "All bills",
		"bills.overdue": "Overdue", "bills.due_soon": "Due within %d days", "bills.nothing_overdue": "Nothing is overdue.",
		"bills.nothing_due": "Nothing falls due in this time.", "bills.totals": "Unpaid, by currency",
		"bills.total_overdue": "Overdue", "bills.total_due_soon": "Due soon", "bills.total_open": "All unpaid", "bills.total_unapproved": "Of which not approved",
		"bills.as_of": "As of %s (UTC). Currencies are never added together.", "bills.more": "Each list shows the first 200. The totals cover everything.",
		"bills.approvals": "Draft bills waiting for approval",

		"bill.new": "Record a bill", "bill.edit": "Edit bill", "bill.title": "Supplier bill", "bill.vendor": "Vendor",
		"bill.number": "Supplier's invoice number", "bill.id": "Bill %d", "bill.date": "Bill date", "bill.po": "Purchase order",
		"bill.po_none": "No purchase order", "bill.total_printed": "Total as printed on the bill (optional)",
		"bill.total_hint":    "Leave empty to use the sum of the lines. A difference of at most one smallest currency unit per line is recorded as rounding.",
		"bill.currency_hint": "Leave empty to use the purchase order's currency, else the vendor's.",
		"bill.rounding":      "Rounding",
		"bill.attachment":    "Attachment (optional)",
		"bill.attach_hint":   "Only the file's name, type, size and SHA-256 are recorded here. The file itself is kept elsewhere.",
		"bill.po_total":      "Ordered", "bill.po_billed": "Billed against this order", "bill.po_remaining": "Not yet billed",
		"bill.po_over":         "More has been billed than was ordered.",
		"bill.similar":         "Another bill of this vendor has the same date and total. Check that it is not the same bill:",
		"bill.approval_engine": "Bills are approved in the approvals inbox of the admin UI.",
		"bill.request":         "Request approval",
		"bill.paid_on":         "Paid on", "bill.method": "Paid by (for example bank transfer)", "bill.reference": "Payment reference",
		"bill.pay": "Record as paid", "bill.pay_hint": "This only records a payment made elsewhere. No money is moved.",
		"bill.cancel": "Cancel the bill", "bill.void": "Void the approved bill",
	} {
		uiMessagesEN[k] = v
	}
}
