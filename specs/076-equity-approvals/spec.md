# 076: option grant and exercise approvals in the one inbox

**Depends on**: equity (`specs/018`), holder identity (`specs/051`, `specs/057`), the board role
(`specs/068`), the equity web UI (`specs/066`), approvals (`specs/015`), the inbox for records that wait
(`specs/070`, `core/modapproval`). Implements part of `SPEC.md` section 3.7 ("one approval engine").

## Problem

The equity manifest declared the `grant` and `exercise` approval types, but equity decided both by its own
routes: they were in no inbox, took no company policy, no delegation, and notified nobody.

## When it applies

Only when all of these hold: the service runs under can-core (`CAN_API_URL`), it has the people directory
(`modules.equity.settings.identity: directory`), and it has `CAN_WEBHOOK_SECRET` (can-core's installer gives
it). Without the directory nobody could check that a voter is not the holder, and can-core accounts cannot
draft or approve there anyway. Without the secret no decision could be heard. In every other case,
standalone included, equity behaves as before.

## Behaviour

| Step | In the inbox | In equity |
|---|---|---|
| Grant (the board's) | asked on submit (`board\|owner`) | an approval is recorded; **the grant is approved by a board member in equity**, as before |
| Exercise | asked on request (`finance\|owner`) | the decision approves it |
| Activation, payment, share issue, holder confirmation | not routed: they record facts, they are not approvals | unchanged |

**Why the grant keeps its step in equity.** The web UI approves a grant only after a recent sign-in (a
step-up: the token typed again, or an admin sign-in of the last 5 minutes). The inbox asks for no such
thing, so a vote there does not approve a grant. The step in equity needs the board role, a directory
person, separation of duties and, in the web UI, the step-up, exactly as before; the inbox is an added
condition, never a replacement. (The JSON API never had a step-up and still has none.)

**The voters are held to the rules of an approver.** When the decision arrives, and again when the step in
equity applies it:

- every account that voted holds `equity.board` (grant) or `equity.approve` (exercise), asked of can-core
  (`POST /v1/check`). A delegate without it does not count, also when voting for somebody who holds it.
  A company policy for `grant` can therefore only name people who hold `equity.board`: one other voter and
  the approval is not applied;
- every voter, and everyone a delegate voted for (`on_behalf_of`), is a person in the directory;
- none of them created, edited, submitted or requested the record or is its holder;
- the decision names at least one approver.

A vote that fails is recorded as "not approved" with the reason; nothing is approved. The first approver is
the approver of record (`approved_by`), and `approval_ref` holds the can-core request id. For a grant, the
member who takes the step in equity is also bound by separation of duties; it may be the same member who
voted.

**Rejection, cancellation, expiry** change no record: the signed event names who approved, not who
rejected, so a non-board delegate's rejection could not be told from the board's. The record keeps waiting,
nothing can approve it, and somebody equity allows to reject (board; finance, board or admin for an
exercise) rejects it there. A rejected grant returns to draft and can be submitted again. While a request is
open in the inbox, equity's reject step answers 409. Cancelling a grant and withdrawing an exercise work at
any time and withdraw the request.

**Fail closed.** The submission is written with a row in `approval_queue` and accepted when can-core is
unreachable; nothing approves it until the inbox has. If can-core or the directory cannot answer when a
decision arrives, the delivery fails and can-core repeats it. If they cannot answer at the step in equity it
answers 503. A request nobody could decide (422) is shown on the record and retried hourly. The service
account's break-glass window does not skip the inbox.

**Stale decisions.** A decision applies only to the request it answers. Rejecting, cancelling, or
resubmitting a record withdraws its request. Grant terms are frozen while pending, but the holder record is
not: changing its identity or person link voids the votes cast and asks again.

**An approved exercise that cannot be applied** (the holder is no longer confirmed) is kept; equity's
approve step applies it once that is fixed, checking the voters again.

**Upgrade.** Grants and exercises already waiting are asked at the first pass. Their requester is the
stored, case-folded subject.

## What can-core holds

The record id, the requester's account, the accounts excluded (who made the record), and `module_path`. No
holder, quantity, price, amount or name. So a policy step with an `amount_gte` condition never applies to
equity. The holder's account is not sent as excluded (equity's lookup credential is not told it): the inbox
may offer the holder the decision, and equity then refuses the vote.

## Known limits

- The requester is told "approved" by the inbox when a grant still needs the step in equity. The grant's
  page says so, and the business overview keeps counting it as waiting for approval.
- `board.resolution.passed.v1` (`board` module) is still not connected to grants.
- Rejection needs two steps (inbox, then equity). A later change could have the engine name who rejected.

## Manifest and versions

equity 0.4.0 (image 0.4.0): default chains `board|owner` and `finance|owner`, subscribes to
`approval.decided.v1` (`POST /v1/can/events`). The upgrade waits for the operator's approval. Migration
`core/equity/migrations/006_approval_queue.sql`. A company export (`specs/071-company-export`) leaves
`approval_queue` out (request bookkeeping, voters included); `approval_ref` on grants and exercises is exported
as before.

## Verification

Unit tests against a fake can-core and directory (`core/equity/queued_test.go`); one grant through the real
engine, permission check, delegation and signed delivery (`test/wiring/equity_approvals_test.go`). Not run
in the Compose end-to-end suite (its directory-mode equity cannot receive events) or on a cluster.
