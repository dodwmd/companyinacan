# 082: an exercise that is paid and not issued

**Status**: Built, experimental. Unit tested; not run in the Compose stack, on k3d, in a browser or on a real
server.
**Input**: SPEC.md *Stock and options*; [018](../018-equity/spec.md) (user story 4),
[080](../080-equity-leavers/spec.md). Neither said what happens to a recorded payment when the grant ends.

**This is a tool, not legal, tax or securities advice.** 409A and other jurisdiction rules are not implemented.

## The defect

Termination for cause, grant cancellation, amendment and the expiry sweep tried to cancel a
`payment_recorded` exercise. The database forbids that transition, so they failed with a constraint error, and
the sweep stopped at the first such grant, leaving every later grant unprocessed.

## Requirements

- **FR-001** Nothing cancels a paid exercise by itself. It ends when a person issues the shares or records the
  refund.
- **FR-002** Termination for cause, cancelling the grant and approving an amendment of it are refused (409) while
  an exercise of the grant is paid and not issued. The message names the exercise and the two ways on. A refusal
  changes nothing.
- **FR-003** A termination not for cause is accepted and the paid exercise survives it.
- **FR-004** A payment made inside the exercise window can be issued after the window, subject to the other rules
  of issuing (vested quantity included).
- **FR-005** The sweep does not expire a grant with a paid exercise. It cancels the grant's unpaid requests,
  and expires the grant on the first run after the paid ones are issued or refunded. One grant's failure does
  not stop the others; the errors are returned together and logged.
- **FR-006** Paid units are spoken for: they stay outstanding in the plan pool and the cap table until issued or
  refunded, past dates included.
- **FR-007** `POST /v1/exercises/{id}/refund` (`refunded_on`) and the web UI record a refund of the whole
  payment: finance or admin, not the requester or the holder, not before the payment date, not in the future,
  audited, with a recent sign-in in the UI. The exercise becomes `cancelled` with `refunded_on`. The service
  moves no money.
- **FR-008** A payment that could not become shares is not recorded: the grant is not active, the payment date
  is after the window, or the quantity is not vested and unpaid today. Recorded after the window has ended, it
  also needs the plan to still have that quantity available. The money goes back.
- **FR-009** The leaver preview shows `paid_unissued`, leaves it out of `vested_unexercised` and
  `for_cause_forfeits`, and warns `paid_exercise`. The web confirmation does not offer for cause then.

## Database

Migration `008_exercise_refund.sql` adds `refunded_on` and `refunded_by`, and **one** lifecycle transition,
`payment_recorded` to `cancelled`, allowed only with both columns set. A second trigger refuses a refund by the
requester, a rewritten refund and a changed payment record. A third makes the amount, date and recorder of a
payment write-once; the sealed reference can still be re-sealed and cleared. The other triggers are as before.

## For the owner to decide

These are the cautious choices made here, not legal conclusions. Check them against your plan's terms.

1. Whether a termination for cause forfeits options already paid for. Today a person decides, grant by grant, by
   issuing or refunding first.
2. Whether a paid exercise may still be issued after the exercise window. Today it may.
3. Who may record a refund. Today one finance or admin person, the one who recorded the payment included (so a
   payment entered by mistake can be taken back). Requiring a second person is a possible tightening.
4. A refund keeps the date and the account, not a bank reference.

## Limits

- A held grant stays `active` until someone acts; nothing reminds anybody. Find such exercises under
  Exercises, status *Payment recorded*. Its holder cannot be erased meanwhile.
- A termination backdated to before what was paid for had vested is accepted; issuing then refuses and the
  refund is the way out.
- The leaver list does not keep a person listed only because a payment waits.
