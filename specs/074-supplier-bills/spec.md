# Spec 074: supplier bills (accounts payable) in finance

Status: built. Unit tests with the fake can-core and contract tests. Not run against a real can-core's
approval engine end to end, not in the compose or browser suites, not on a cluster.

**Depends on**: finance basics (`specs/014`), finance web UI (`specs/031`), approvals (`specs/015`),
module wiring (`specs/016`), finance erasure (`specs/056`). Implements part of `SPEC.md` section 5
("Receivable and payable (bills) in one module", accounts payable) and the supplier flow of section 4
(`bill received → approval → paid`).

## Problem

Finance issued invoices and drafted purchase orders but could not record what suppliers ask to be paid:
no bills, no approval of them, nothing that says what is due or overdue.

## Requirements

1. Record a supplier bill: vendor, the supplier's invoice number, bill and due date, currency, priced
   lines, notes, and attachment **metadata** (name, type, size, SHA-256; like expense receipts, finance
   stores no file bytes).
2. Match it to an approved or received purchase order of the same vendor and currency, when there is one,
   and show ordered, billed and not yet billed.
3. Refuse a duplicate: one live bill per vendor and supplier invoice number.
4. Approve it through can-core's approval engine (approval type `bill`). Nobody approves a bill they
   asked for, created or edited.
5. Record that it was paid. No payment provider is called and no money is moved.
6. Due and overdue views, with totals per currency.
7. Money in integer minor units; every change audited; no access for employee (`own_only`) tokens;
   vendor erasure and retention.

## Behaviour

States: `draft` -> `approved` -> `paid`. A draft can be cancelled (`finance.write`); an approved, unpaid
bill can be voided (`finance.approve`). Both need a reason and end in `cancelled`, which frees the
supplier number. Only drafts can be edited. Database triggers refuse any other transition, a bill born
approved, changes to an approved bill's content and its deletion before retention ends.

| Action | Permission |
|---|---|
| list, read, due and overdue | `finance.read` |
| record, edit, cancel a draft, request approval, record payment | `finance.write` |
| approve (without can-core), void | `finance.approve` |

Party- and project-limited tokens see and change only bills in their scope. `own_only` tokens get 403 on
every bill route. can-core's `finance:employee` role grants nothing.

**Duplicates.** The number is compared after Unicode compatibility folding, case folding and removal of
invisible characters, spaces and punctuation; a separator between two digits is kept, so `INV-001`,
`inv 001` and `Inv001` are one number and `1-11` and `11-1` are two. Another live bill of the vendor with
the same date, currency and total is not refused but listed on the bill for the approver.

**Amounts.** Lines are priced like invoice and order lines (`docs/finance.md`). Suppliers round their own
way, so the total printed on the bill may be given; it may differ from the sum of the lines by at most one
minor unit per line, recorded as rounding. A total of zero or less is refused. Amounts of different
currencies are never added.

**Purchase orders.** The bill takes the order's currency and project. Billing more than ordered is allowed
and flagged (to the reader and, as `over_purchase_order`, to the approval request). An order cancelled
after the bill was recorded blocks approval.

**Due and overdue.** Unpaid, uncancelled bills, drafts included (marked): overdue when the due date is
before today (UTC), due soon through 14 days ahead (`days` 1 to 366). Each list holds at most 200; totals
cover everything.

## Approval

Follows the shape `specs/070-approvals-inbox` gives purchase orders.

* **With can-core**: `POST /v1/bills/{id}/request-approval` (a signed-in person) opens a request of type
  `bill`, default chain `approver` (the `finance:approver` role; `company.yaml` `approvals:` replaces
  it). The signed `approval.decided.v1` event approves the bill. `/approve` always answers 409. A
  decision is applied only if the bill is still the draft version asked about and names approvers none of
  whom asked for, created or edited it; otherwise the draft stays, marked rejected, and can be asked
  again. Editing or cancelling a bill withdraws its pending request (best effort). While can-core cannot be reached the request answers 503 and nothing is approved.
* **Without can-core**: `POST /v1/bills/{id}/approve` by a `finance.approve` holder who neither created
  nor edited the bill. This compares token subjects: it cannot know that two subjects are one person.

can-core is told ids, the amount, currency, due date, order number and a link path. No vendor name,
supplier number or free text.

## Erasure and retention

Erasing a vendor deletes its bills that were never approved and clears notes and cancel reasons of the
others. Approved and paid bills are accounting records: they keep the supplier number, lines, attachment
metadata, payment reference and the name, address and tax id frozen at approval, and the erasure report
says so. Paid and cancelled bills are purged seven years (`retention_years`) after the bill date; unpaid
ones are kept. Data class `finance-bill`.

## Migrations

`core/finance/migrations/011_supplier_bills.sql`. Number 010 belongs to `specs/070-approvals-inbox`.
finance now applies every migration not yet recorded (it compared with the highest number before), so the
two can merge in either order.

## Not built

* File upload or storage of the bill: metadata only. Nothing checks the hash against a file.
* Posting bills to the ledger (payables account, cash on payment), and matching bank statement lines to
  bill payments. **With automatic posting on, bills and their payments are not in the journal**: enter
  them as manual journals.
* Partial payments, supplier credit notes, payment runs, payment files, any payment provider.
* Three-way matching (goods receipts) and line-by-line order matching.
* Events (`bill.received.v1` and others in SPEC.md), reminders for due bills, CSV export and import,
  dashboard and business overview figures.
* Reversing a mistaken "paid" record.

## Follow-ups when `specs/070` is merged

* Give `bill` the default chain `approver|owner`, as purchase orders have (today: with nobody else holding
  `finance:approver`, the request is refused with 422).
* Optionally send bill requests through `core/modapproval`'s queue, so that asking while can-core is down
  queues instead of answering 503, and a lost decision is recovered. Today a decision that is never
  delivered is requeued from the admin UI, or the bill is edited and asked again.

## Verification

`core/finance/bills_test.go` (arithmetic, duplicates, order match, separation of duties, transitions,
triggers, access, due and overdue, erasure, retention, the migration gap, can-core decisions and bypass
attempts), `ui_bills_test.go` and the golden pages, and `test/contract` for the API and UI route
contracts.
