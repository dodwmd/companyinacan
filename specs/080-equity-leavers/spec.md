# Feature Specification: the equity of people who leave

**Feature Branch**: `epic/E-equity-leavers`
**Created**: 2026-12-01
**Status**: Built, experimental. Unit tested, and the real people service, can-core's event bus, equity's
manifest and equity are tested together in-process (`test/wiring`). Not run on k3d, in the Compose stack, in a
browser or on a real server.
**Input**: SPEC.md section 3.7 (workflow "Leave"; "Equity: ... `person.offboarded.v1` stops vesting at its
`effective_date` and starts the exercise-window clock"); [018](../018-equity/spec.md),
[066](../066-equity-ui/spec.md), [076](../076-equity-approvals/spec.md). The part left out of
[079](../079-hire-leave/spec.md).

**This is a tool, not legal, tax or securities advice.** 409A and other jurisdiction rules are not implemented.

## What was already there

| | State before this slice |
|---|---|
| Recording a termination: vesting stops, exercise window, forfeiture for cause | Built (`POST /v1/grants/{id}/terminate`), API only |
| Separation of duties on it (`secondActor`: creator, editors, submitter, approver, inbox approvers; never the holder) | Built |
| Expiry of a grant when its window ends | Built (periodic sweep) |
| Knowing that someone left | Not built: equity heard no people event |

## Where this differs from SPEC.md

SPEC.md reads as if `person.offboarded.v1` itself stops vesting. It does not here. A termination is a legal
fact that equity cannot undo, and an event can be wrong, mistaken, replayed or late. So the event only lists
work; a person records the termination.

## Requirements

- **FR-001** equity subscribes to `person.status_changed.v1`, `person.offboarded.v1` and `person.erased.v1`,
  signed by can-core, and acts only on events whose source is `people`. It works with and without the
  approvals inbox.
- **FR-002** **No event, and no read of the list, terminates, forfeits, cancels, expires or changes the vesting
  of a grant**, an exercise or the ledger. An event writes only the leaver tables and the audit log.
- **FR-003** Kept per person: the directory's opaque id, a state (`leaving`, `left`, `stayed`, `erased`), the
  leaving date, the event order and a revision. No name.
  - `leaving`: offboarding started. The directory has no last day yet, so none is proposed.
  - `left`: from `person.offboarded.v1` or a change to `former`; its effective date is the proposed date.
  - `stayed`: offboarding called off, or a change from `former` back (a rehire).
  - `erased`: the date is dropped and no later event brings one back.
- **FR-004** A redelivered event changes nothing. An event older than the record (by effective date, then
  publish time) changes nothing, and only a rehire or an erasure changes `left` to something else. A newer
  state or date moves the revision and undoes a dismissal.
- **FR-005** `hr` and `admin` (the roles that terminate) list leavers who hold a grant to act on, and every
  grant shown is audited before it is returned. Per grant, at the directory's date or one the caller gives:
  vested, lapsing, exercised, reserved by open exercise requests, vested and unexercised, what termination
  for cause would forfeit, and the proposed last day to exercise (leaving date plus the grant's window,
  never after expiry). Figures are computed as of today (or the leaving date when later) with vesting
  terminated on the leaving date, so they equal what recording that date gives, recorded acceleration that
  applies after leaving included; they stay so after recording.
- **FR-006** The action shown follows what equity allows: terminate (active; date on or after vesting start
  and at most 90 days back); cancel and re-grant (further back); cancel (draft, pending, or leaving before
  vesting starts); activate or cancel (approved, not active); enter a date.
- **FR-007** Confirming records one grant's termination through the same code as `terminate`, with its
  authorisation and separation of duties, on the date given, which may differ from the directory's. It is
  refused (409) if the leaver record's revision moved, if an exercise, milestone or acceleration event of
  the grant was recorded or changed since the caller read it (`grant_revision`), if the person stayed or was
  dismissed, and (404) for a grant of someone else.
- **FR-008** A termination recorded for someone who then stayed is listed with a warning until the grant is
  cancelled or the person is dismissed. A recorded date that differs from the directory's is shown.
- **FR-009** Dismissing takes a person off the list and changes no grant; it can be undone; nobody dismisses
  their own record. Both are audited.
- **FR-010** Erasing the holder in equity (or the retention sweep) removes the record about their person id.
  Records about people who hold nothing go after the stakeholder retention period; event ids after 90 days.
- **FR-011** Web UI: **Leavers**, with a confirmation page per grant that asks for a recent sign-in.
  Routes: [066 contract](../066-equity-ui/contracts/ui-routes.md); API:
  [`equity-api.yaml`](../018-equity/contracts/equity-api.yaml).
- **FR-012** The two tables are left out of the company export.

Paid exercises: [082](../082-equity-paid-exercise/spec.md) refines FR-005 (`paid_unissued`) and refuses a
confirmation for cause while a payment is held.

## Upgrade

equity 0.5.0, migration `007_leavers.sql`. The new subscriptions make the upgrade wait for the operator's
approval. Events are not replayed to a new subscriber.

## Limits

- **A recorded termination cannot be corrected in place.** As before: cancel the grant and make a new one
  (approved again). A forfeited or expired grant cannot even be cancelled. Undoing or re-dating a termination
  is a change to the grant lifecycle and its triggers that this slice does not make.
- The API's terminate and the web confirmation accept a future date, as `terminate` always did. The page warns.
- The last day is known only when the person becomes `former`; while offboarding, the caller enters one.
- Two changes with the same effective date that reach can-core out of order (offboarding published after its
  call-off) can leave the record saying the older thing. Nothing happens by itself; check the directory before
  confirming.
- Equity does not ask the directory for a person's current status: its credential cannot read it.
- A rehire in `people` is a new person record (a `former` record cannot be reopened), so the old entry stays
  until the holder record is relinked or the entry is dismissed.
- Holder records without the person's directory id are not found.
- A restore of an older equity backup can bring back the record of a person erased in the directory since.
- Nothing notifies anybody, and the business overview does not count leavers. The list shows at most 200.

## Not built

Correcting a recorded termination; good and bad leaver rules, acceleration on leaving (recorded as before),
extending exercise windows; telling the leaver their deadline; a reminder before it passes.
