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

A vote that fails is recorded as "not approved" with the reason; nothing is approved.

**Who is on record.** For a grant, `approved_by` is whoever took the step in equity, as without the inbox;
it may be the same member who voted. Everyone who approved in the inbox, and everyone a delegate approved
for, is kept in `grants.inbox_approvers`. All of them, like the creator, editors, submitter and approver,
are barred from recording what changes the grant's vesting: termination (including forfeiture for cause),
milestones and acceleration events. For an exercise, `approved_by` is the voter whose vote decided (the
event lists approvers in the order they voted), or whoever applied a kept approval in equity.
`approval_ref` holds the can-core request id.

**Who may approve an exercise changes.** The default `finance|owner` asks the `finance` role, and the
owners only when no finance holder could decide. `board` and `admin`, who approve exercises in standalone
equity, are not asked and cannot approve one in equity. To keep them, name them in a company policy for
`exercise` (each must hold `equity.approve`, which both roles do). They can still reject.

**The holder in the inbox.** A holder who also holds the deciding role (a founder on the board, the only
finance person) must not be the one who is asked. The directory does not tell equity which account a person
has, so equity asks about the accounts it has already recorded (approvers, confirmers, requesters,
writers; at most 20) and excludes the holder's. Then the engine takes the fallback when nobody else could
decide. A holder equity has never recorded is not excluded: their vote is refused afterwards, and if nobody
else holds the role, reject the request in equity and either assign the role to another person or name one in
the policy. Self-approval is refused either way.

**Rejection, cancellation, expiry** in the inbox change no record: the signed event names who approved,
not who rejected, so a non-board delegate's rejection could not be told from the board's. The record keeps
waiting, nothing can approve it, and somebody equity allows to reject (board; finance, board or admin for an
exercise; never the holder of a grant) rejects it there. A rejected grant returns to draft and can be
submitted again. **Equity's reject step works at any time**, as before, also while the request is open; it
withdraws the request. So do cancelling a grant and withdrawing an exercise.

**Fail closed.** The submission is written with a row in `approval_queue` and accepted when can-core is
unreachable; nothing approves it until the inbox has. If can-core or the directory cannot answer when a
decision arrives, the delivery fails and can-core repeats it. If they cannot answer at the step in equity it
answers 503. A request nobody could decide (422) is shown on the record and retried hourly. The service
account's break-glass window does not skip the inbox.

**Stale decisions.** A decision applies only to the request it answers. Rejecting, cancelling, or
resubmitting a record withdraws its request. Grant terms are frozen while pending, but the holder record is
not: changing its identity or person link voids the votes cast and asks again. A request the inbox already
turned down, cancelled or let expire is not asked again by such an edit.

**An approved exercise that cannot be applied** (the holder is no longer confirmed) is kept; equity's
approve step applies it once that is fixed, checking the voters again.

**Upgrade.** Grants and exercises already waiting are asked at the first pass. Their requester is the
stored, case-folded subject.

## What can-core holds

The record id, the requester's account, the accounts excluded (who made the record, and the holder where
known), and `module_path`. No quantity, price, amount or name. So a policy step with an `amount_gte`
condition never applies to equity. An excluded holder's account is therefore visible to can-core among the
accounts that may not decide, not marked as the holder.

## Known limits

- The requester is told "approved" by the inbox when a grant still needs the step in equity. The grant's
  page says so, and the business overview keeps counting it as waiting for approval.
- A company with nobody but the holder and the writers able to decide cannot approve the grant, with or
  without the inbox.
- `board.resolution.passed.v1` (`board` module) is still not connected to grants.
- A rejection in the inbox needs a second step in equity. A later change could have the engine name who
  rejected.

## Manifest and versions

equity 0.4.0 (image 0.4.0): default chains `board|owner` and `finance|owner`, subscribes to
`approval.decided.v1` (`POST /v1/can/events`). The upgrade waits for the operator's approval. Migration
`core/equity/migrations/006_approval_queue.sql` (the queue and
`grants.inbox_approvers`). can-core now lists `approvers` of a decided event in the order they voted. A company export (`specs/071-company-export`) leaves
`approval_queue` out (request bookkeeping); `approval_ref` and `grants.inbox_approvers` (part of the approval
record, accounts like `approved_by`) are exported.

## Verification

Unit tests against a fake can-core and directory (`core/equity/queued_test.go`); one grant through the real
engine, permission check, delegation and signed delivery (`test/wiring/equity_approvals_test.go`). Not run
in the Compose end-to-end suite (its directory-mode equity cannot receive events) or on a cluster.
