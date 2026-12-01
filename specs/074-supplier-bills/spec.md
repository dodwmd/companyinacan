# Spec 074: supplier bills (accounts payable) in finance

Status: built. Unit tests with the fake can-core and contract tests. Bill approval is not run against a real
can-core's approval engine end to end, not in the compose or browser suites, not on a cluster.

**Depends on**: finance basics (`specs/014`), finance web UI (`specs/031`), approvals (`specs/015`,
`specs/070`), module wiring (`specs/016`), finance erasure (`specs/056`). Implements part of `SPEC.md` section 5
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
| record, edit, cancel a draft, request approval | `finance.write` |
| record payment | `finance.write`, and not someone who created or edited the bill |
| approve (without can-core), void | `finance.approve` |

Party- and project-limited tokens see and change only bills in their scope. `own_only` tokens get 403 on
every bill route. can-core's `finance:employee` role grants nothing.

**Duplicates.** The number is compared after Unicode compatibility folding, case folding and removal of
default-ignorable code points (zero-width and format characters, variation selectors, fillers), spaces and
punctuation (look-alike letters of other scripts are not folded); a separator between two digits is kept, so `INV-001`,
`inv 001` and `Inv001` are one number and `1-11` and `11-1` are two. Another live bill of the vendor with
the same date, currency and total is not refused but listed on the bill for the approver.

**Amounts.** Lines are priced like invoice and order lines (`docs/finance.md`). Suppliers round their own
way, so the total printed on the bill may be given; it may differ from the sum of the lines by at most one
minor unit per line that amounts to something, recorded as rounding. A total of zero or less is refused. Amounts of different
currencies are never added.

**Purchase orders.** The bill takes the order's currency and project. Billing more than ordered is allowed
and flagged (to the reader and, as `over_purchase_order`, to the approval request). When another bill takes
an order over while a request is open, that request is withdrawn and asked again with the flag. An order
cancelled after the bill was recorded blocks approval and payment: void the bill and record it again.

**Scope of the match.** The order, its totals and what is billed are shown only to a caller who can open the
order; billed totals count only bills in the caller's scope. A caller who cannot see a bill's order (a
project-limited token and an order without a project) sees the bill and the order's id only, and cannot
edit that bill.

**Who records the payment** (decision). Nobody who created or edited the bill, as a claimant cannot record
their own reimbursement. There is no override for small companies: approval already needs a second person
(standalone and in can-core's engine, which refuses a request nobody else could decide), so this rule cannot
strand a bill that a one-person company could otherwise have had approved. It does mean the second person
needs `finance.write` to record the payment. The payment fields are written once (database trigger).

**Due and overdue.** Unpaid, uncancelled bills, drafts included (marked): overdue when the due date is
before today (UTC), due soon through 14 days ahead (`days` 1 to 366). Each list holds at most 200; totals
cover everything.

## Approval

Bills go the way purchase orders do in `specs/070-approvals-inbox`.

* **With can-core**: `POST /v1/bills/{id}/request-approval` (`finance.write`) queues a request of type
  `bill` (`core/modapproval`), default chain `approver|owner` (`company.yaml` `approvals:` replaces it).
  Everyone who created, edited or asked about the bill is sent as `exclude`. Somebody else asking while a
  request is in the inbox is recorded, and a request that did not exclude them is replaced. can-core takes at most
  20 excluded accounts, so an edit or request that would pass that answers 409: nobody is left out. A request whose
  answer was lost and that would now say something else (another bill changed whether the order is over) is
  replaced under a new reference and the old one cancelled. The signed `approval.decided.v1` event
  approves it. finance refuses the decision if any approver, or anyone they decided for, asked for,
  created or edited the bill, or if none is named; the draft stays, marked rejected. `/approve` answers
  409 unless the engine approved and finance could not apply it then. Editing or cancelling the bill
  withdraws the request. While can-core cannot be reached the request answers 503, stays queued and
  nothing is approved.
* **Currency** left out, in the API and the web form alike: the purchase order's, else the vendor's, else the base
  currency.
* **Without can-core**: `POST /v1/bills/{id}/approve` by a `finance.approve` holder who neither created
  nor edited the bill. This compares token subjects: it cannot know that two subjects are one person.

can-core is told ids, the amount, currency, due date, order number and a link path. No vendor name,
supplier number or free text.

## Erasure and retention

Erasing a vendor deletes its bills that were never approved and clears notes and cancel reasons of the
others. Approved and paid bills are accounting records: they keep the supplier number, lines, attachment
metadata, payment reference and the name, address and tax id frozen at approval, and the erasure report
says so. Paid and cancelled bills are purged seven years (`retention_years`) after the latest of the bill
date, the approval date and the payment date; unpaid ones are kept. Data class `finance-bill`.

## Migrations

`core/finance/migrations/011_supplier_bills.sql` (010 is the approval queue of `specs/070-approvals-inbox`).

## Not built

* File upload or storage of the bill: metadata only. Nothing checks the hash against a file.
* Posting bills to the ledger (payables account, cash on payment), and matching bank statement lines to
  bill payments. **Bills and their payments are not in the journal**: enter them as manual journals
  (`docs/accounting.md`). The ledger pages say so.
* Partial payments, supplier credit notes, payment runs, payment files, any payment provider.
* Three-way matching (goods receipts) and line-by-line order matching.
* Events (`bill.received.v1` and others in SPEC.md), reminders for due bills, CSV export and import,
  dashboard and business overview figures.
* Reversing a mistaken "paid" record.

## Verification

`core/finance/bills_test.go` (arithmetic, duplicates, order match, separation of duties, transitions,
triggers, access, due and overdue, erasure, retention, the migration gap, can-core decisions and bypass
attempts), `ui_bills_test.go` and the golden pages, and `test/contract` for the API and UI route
contracts.
