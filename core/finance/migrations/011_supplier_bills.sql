-- Supplier bills (accounts payable, specs/074-supplier-bills). Number 010 belongs to the approval
-- queue of specs/070-approvals-inbox. Amounts are integer minor units of the bill's currency.
-- A bill records what a supplier asks for and that it was paid; nothing here moves money.
CREATE TABLE bills (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    vendor_id               INTEGER NOT NULL REFERENCES parties (id),
    supplier_number         TEXT    NOT NULL,           -- the supplier's own invoice number, as printed
    number_key              TEXT    NOT NULL,           -- the same, folded, for duplicate detection
    po_id                   INTEGER REFERENCES purchase_orders (id),
    status                  TEXT    NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'approved', 'paid', 'cancelled')),
    currency                TEXT    NOT NULL,
    project                 TEXT    NOT NULL DEFAULT '',
    bill_date               TEXT    NOT NULL,
    due_date                TEXT    NOT NULL,
    lines                   TEXT    NOT NULL,           -- JSON of priced lines
    subtotal_minor          INTEGER NOT NULL,           -- after discounts, before tax
    tax_minor               INTEGER NOT NULL,
    rounding_minor          INTEGER NOT NULL DEFAULT 0, -- the supplier rounded differently
    total_minor             INTEGER NOT NULL CHECK (total_minor > 0),
    notes                   TEXT    NOT NULL DEFAULT '',
    attachment_filename     TEXT    NOT NULL DEFAULT '', -- metadata only: the service stores no file bytes
    attachment_content_type TEXT    NOT NULL DEFAULT '',
    attachment_size         INTEGER NOT NULL DEFAULT 0,
    attachment_sha256       TEXT    NOT NULL DEFAULT '',
    vendor_snapshot         TEXT    NOT NULL DEFAULT '', -- name, address and tax id at approval
    editors                 TEXT    NOT NULL,            -- JSON of everyone who created or edited: none may approve
    created_by              TEXT    NOT NULL,
    approved_by             TEXT,
    approved_at             INTEGER,
    paid_on                 TEXT,
    paid_method             TEXT    NOT NULL DEFAULT '',
    paid_reference          TEXT    NOT NULL DEFAULT '',
    paid_by                 TEXT,
    cancelled_by            TEXT,
    cancelled_at            INTEGER,
    cancel_reason           TEXT    NOT NULL DEFAULT '',
    version                 INTEGER NOT NULL DEFAULT 1,
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL,
    CHECK (total_minor = subtotal_minor + tax_minor + rounding_minor),
    CHECK (status NOT IN ('approved', 'paid') OR (approved_by IS NOT NULL AND approved_at IS NOT NULL)),
    CHECK (status <> 'paid' OR (paid_on IS NOT NULL AND paid_by IS NOT NULL))
);
-- One live bill per supplier and supplier invoice number. Cancelling frees the number.
CREATE UNIQUE INDEX bills_number ON bills (vendor_id, number_key) WHERE status <> 'cancelled';
CREATE INDEX bills_due ON bills (status, due_date);
CREATE INDEX bills_po ON bills (po_id) WHERE po_id IS NOT NULL;
CREATE INDEX bills_vendor ON bills (vendor_id);

-- Defence in depth against approval bypass: the store enforces the same rules.
CREATE TRIGGER bills_start_draft BEFORE INSERT ON bills
    WHEN NEW.status <> 'draft' OR NEW.approved_by IS NOT NULL OR NEW.paid_on IS NOT NULL OR NEW.paid_by IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a bill starts as an unapproved draft');
END;
CREATE TRIGGER bills_transitions BEFORE UPDATE OF status ON bills
    WHEN NEW.status <> OLD.status AND NOT (
        (OLD.status = 'draft' AND NEW.status IN ('approved', 'cancelled')) OR
        (OLD.status = 'approved' AND NEW.status IN ('paid', 'cancelled')))
BEGIN
    SELECT RAISE(ABORT, 'a bill goes from draft to approved to paid; draft and approved bills may be cancelled');
END;
CREATE TRIGGER bills_immutable BEFORE UPDATE OF vendor_id, supplier_number, number_key, po_id, currency, project,
    bill_date, due_date, lines, subtotal_minor, tax_minor, rounding_minor, total_minor, attachment_filename,
    attachment_content_type, attachment_size, attachment_sha256, vendor_snapshot, editors, created_by,
    approved_by, approved_at ON bills
    WHEN OLD.status <> 'draft'
BEGIN
    SELECT RAISE(ABORT, 'an approved bill is immutable');
END;
-- Payment fields are written by the move from approved to paid and never again.
CREATE TRIGGER bills_payment BEFORE UPDATE OF paid_on, paid_method, paid_reference, paid_by ON bills
    WHEN NOT (OLD.status = 'approved' AND NEW.status = 'paid') AND (NEW.paid_on IS NOT OLD.paid_on OR
        NEW.paid_method IS NOT OLD.paid_method OR NEW.paid_reference IS NOT OLD.paid_reference OR NEW.paid_by IS NOT OLD.paid_by)
BEGIN
    SELECT RAISE(ABORT, 'a payment record is written once, when the bill is marked paid');
END;
CREATE TRIGGER bills_no_delete BEFORE DELETE ON bills
    WHEN OLD.approved_at IS NOT NULL AND (SELECT open FROM retention_gate) = 0
BEGIN
    SELECT RAISE(ABORT, 'an approved bill cannot be deleted before its retention period ends');
END;
