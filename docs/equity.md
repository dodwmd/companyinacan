# Equity (cap table and employee stock options)

The in-house `equity` module: `cmd/can-equity` over library `core/equity`, image `deploy/equity`,
manifest `modules/equity/module.yaml`. "Stock" here means employee stock options and equity, not inventory.

> **This is a tool, not legal, tax or securities advice.** It records what you tell it and computes
> vesting, ownership and round figures from that data by documented simple formulas. **Not implemented:**
> US 409A valuation rules, ISO and NSO limits (including the ISO USD 100,000 first-exercisable rule),
> tax treatment of grants, exercises and sales, 83(b) elections, ESOP scheme rules of any country,
> securities exemptions, share-register law, and the legal text of any plan or SAFE. Where a rule
> matters, the module offers a data field (for example a valuation record or free-form notes) and a
> documented limit, never an enforcement. Equity law differs by jurisdiction and mistakes are expensive:
> have counsel review plans, grants, conversions and the figures this tool produces.

> **Plaintext terms, volume encryption required.** Grant quantity, strike, schedule and ledger quantities are
> stored in the clear in the SQLite file (pool and dilution maths and the immutability triggers need them).
> Only identity, notes, payment references, valuation figures and convertible terms are sealed. Run the
> service on an encrypted volume, encrypt backups and snapshots, and treat the database file as sensitive.

Status: **experimental**. Unit-, contract- and race-tested offline; not yet exercised on a cluster. See
"Not implemented, limits and gaps" at the end.

## What it holds

Legal entities; share classes (common or preferred, par value, authorised shares); equity plans (pools);
stakeholders (founders, employees linked by an opaque directory person id, investors, advisors); option
grants (ISO, NSO, RSU, SAR as an enumeration, free-form notes); vesting schedules; exercises; an
append-only share ledger (issuances, transfers, cancellations, repurchases, exercise issuances);
convertible instruments (SAFEs and notes) as data; valuation records (409A and others) as data; cap-table
views as of any date; illustrative round modelling; audited CSV exports.

Quantities are exact decimals held as integers of 1/10000 of a share (at most 4 decimal places, at most
100 billion shares), transported as decimal strings. Prices are integer minor units of the entity's
currency. No floats anywhere.

## Roles and access

Roles come from the caller's token: `employee`, `manager`, `hr`, `finance`, `board`, `admin`. A caller
with no known role is blocked. Deny by default: the single policy layer (`core/equity/policy.go`,
`Decide` and `FieldAccess`) is the only place that looks at roles. An employee is linked to their own
stakeholder record by their directory person id ([Holder identity](#holder-identity)); "own" means that link,
**confirmed by a second actor**. An unconfirmed link, for instance just after a relink or a changed identity,
shows its person nothing: not the grant, not the identity on the record, no exercises.

A caller who may not see a record gets 404 (no existence oracle); a caller who may see it but not do the
action gets 403.

| Action | employee | manager | hr | finance | board | admin |
|---|---|---|---|---|---|---|
| Own grants, vesting, identity, exercises (self-service, confirmed records) | yes | yes (own only) | | | | |
| Someone else's grant, vesting, stakeholder | no | **never** (not even reports) | yes | yes | yes | yes |
| List grants of an entity | no | no | yes | yes | yes | yes |
| Create, edit, submit, amend, cancel, terminate, activate grants | no | no | yes | no | no | yes |
| Approve a grant (board step) | no | no | no | no | **yes** | no |
| Entities, share classes, plans | no | no | read | read | write | write |
| Create, link, confirm and attest stakeholders, change identity | no | no | yes | yes | yes | yes |
| Request an exercise | own | own | on behalf | on behalf | no | on behalf |
| Approve or reject an exercise ([inbox](#approvals-inbox) changes who approves) | no | no | no | yes | yes | yes |
| Record exercise payment, or its refund | no | no | no | yes | no | yes |
| Issue shares for an exercise | no | no | yes | yes | no | yes |
| Ledger entries (issue, transfer, cancel) | no | no | no | yes | no | yes |
| Read ledger, cap table, what-if, exports | no | no | no | yes | yes | yes |
| Convertibles, valuations | no | no | no | yes | yes | yes |
| Legal hold, erasure, retention run, tombstones | no | no | no | no | no | yes |

**Personal access tokens.** Installed under can-core (`CAN_API_URL`, `CAN_TOKEN_FILE`, `CAN_MODULE_ID`) the
service also accepts can-core's personal access tokens. A token gets a role only when it carries **every**
permission that role needs (`core/equity/canauth.go`): `hr`, `finance`, `board`, `admin`, or `employee`.
`board` needs `equity.board`, which only the `board` role declares ([Who is the board](#who-is-the-board)). In
directory mode a token whose account
the directory links to a person acts as that person, self-service and grant administration included. Without
that link (always so in attestation mode) it has no self-service and is **refused** grant drafting, approval,
rejection and administration and exercise approval, rejection, payment and share issue.

The can-core service-account token carries `hr`, `finance` and `admin`; never `board`. So the service
account cannot approve a grant.

### Who is the board

[`specs/068-equity-board-role`](../specs/068-equity-board-role/spec.md). Under can-core, assign the role
`equity:board` on the users pages. It needs a recent sign-in, and only an owner (or somebody who already holds
it) can do it. That account's tokens and Apps sign-ins then carry the board role. Owners hold every
permission, so an owner is a board member too. A personal access token carrying `equity.board` is only issued
within 10 minutes of a sign-in or confirmation. It works in **directory mode only**: set
`modules.equity.settings.identity: directory`, give each acting person a directory record with their
`sso_subject`, and let one person draft and another approve.

**A single founder cannot approve a grant.** Two people can grant to a third; a grant to one of only two
founders needs break-glass; three people need none. See the
[table](../specs/068-equity-board-role/spec.md#single-founder-and-small-companies). Upgrading to 0.3.0 is held
for your approval; whoever already has `equity:board` becomes a board member when you apply it, and the held
upgrade names them. The release's fix for relinked holder records does not apply until then. Upgrading to 0.4.0 is held
too: grants and exercises then wait in the [approvals inbox](#approvals-inbox).

Per-field access (sensitive fields are read and written per field, and reads are audited per field):

| Field | Read | Write |
|---|---|---|
| `stakeholder_identity` (name, email, tax id) | the holder (own), hr, finance, board, admin | hr, finance, board, admin (never the holder) |
| `grant_terms` (quantity, strike, schedule) | the holder (own, once approved), hr, finance, board, admin | hr, admin, drafts only |
| `grant_notes` (internal free text) | hr, board, admin (never the holder) | hr, admin, drafts only |
| `holdings` (what a holder owns) | the holder (own), finance, board, admin | finance, admin |
| `valuation`, `convertible_terms` | finance, board, admin | finance, board, admin |
| `payment_reference` | finance, admin | finance, admin |

A grant that is still a draft or pending approval is not yet an offer: the holder gets 404 for it, also when it
was cancelled before anybody approved it.

### Separation of duties

One function (`sodOK`) decides it for everything. Subjects are compared after Unicode NFKC normalisation,
removal of invisible format characters, trimming and case folding, so "Alice", "alice " and a zero-width
variant are one person.

- A grant cannot be approved by the person who created, edited or submitted it, nor by the grantee
  (compared by subject and by directory person id). The board role is required; `admin` is not enough.
- An exercise cannot be approved or paid by its requester or the holder; shares cannot be issued by the
  requester, the holder or the person who recorded the payment. A refund cannot be recorded by the requester
  or the holder.
- Nobody administers their own equity: every change to a grant (draft, edit, delete, submit, amend,
  activate, cancel, terminate, reject, record a milestone or an acceleration trigger) is refused with
  `separation_of_duties` when the caller's directory person id is the holder's, whatever roles the token
  carries (a token holding `hr` and `employee` for the same person cannot touch their own grant).
- A manual ledger entry (issue, transfer, cancel) is refused with `separation_of_duties` when the caller's
  directory person id is that of a holder in the entry (either side of a transfer). That is the **only** holder
  check on ledger writes, and it can apply only to a caller that carries a `person_id`: for every other caller
  (the service accounts, every can-core personal access token, an introspected token without the claim) there is
  **no** holder separation-of-duties check at all. A refused entry is audited.
- These checks compare person ids. What makes them mean something, and where they stop, is
  [Holder identity](#holder-identity). Manual ledger writes need an established holder, which takes a second
  actor once per holder record, not once per entry.
- Nobody erases their own stakeholder record (`separation_of_duties`, audited): erasure removes the
  `person_id` these checks compare. After another administrator has erased it, the record has no link and the
  former holder is not recognised on it. Like the rest, this needs a caller with a `person_id`.
- Facts that change what has vested (milestones, acceleration triggers, termination) need a second
  actor: not the person who created, edited, submitted or approved the grant. They are refused if dated
  before the grant's approval date, in the future, or more than 90 days back. In directory mode a company of
  two founders, where one drafted and the other approved, therefore needs break-glass for these, employee
  grants included.
- A grant cannot leave draft, an exercise cannot be approved, paid or issued, and no manual ledger entry is
  accepted, for a holder that is not **established**: confirmed as a directory person or attested as external
  by a second actor. A grant is approved by someone who is neither its holder nor a creator, editor or
  submitter of it; an approval by whoever created or confirmed the holder record is allowed and audited.
- The same rules are repeated as database triggers (`migrations/002_immutability.sql`) so a bug in the
  service layer cannot bypass them.

## Holder identity

Specification and threat model: [`specs/051-holder-identity`](../specs/051-holder-identity/spec.md).

| Mode | Configured by | Caller's person | A holder record is established by |
|---|---|---|---|
| directory | `directory.url` | the person whose `sso_subject` in the people directory is the caller's subject | with a `person_id`: only `POST /v1/stakeholders/{id}/verify-person`; without: `/attest-external`; by a second actor |
| attestation | no `directory.url` | the introspection claim, if any; none for tokens | `/attest-external` by a second actor; a `person_id` proves nothing |

- Directory mode: a `person_id` must exist in the directory; `PUT /v1/stakeholders/{id}/person` links or
  relinks (never to or away from oneself); actions about people need a linked caller (403
  `identity_required`); with the directory unreachable they answer 503 `directory_unavailable`.
- The second actor is not whoever created the record, linked it or last set its identity. A holder may
  confirm their own linked record when other people (not the service account) created and linked it.
- Changing the identity or the link, and erasure, clear the confirmation and attestation. Shares left on an
  erased record can be cancelled or transferred away by someone other than whoever erased it.
- `GET /v1/identity/review` (and `can-equity identity-report`) lists unestablished records;
  `GET /v1/me/identity` shows what the service concluded about the caller.
- **After upgrading, every existing record is unestablished**, earlier attestations included (the audit log
  keeps them). No record is lost and staff reads are unchanged, but holders see nothing of their own, and
  grants leaving draft, exercises and ledger entries wait, until each holder is confirmed or attested.
- **Break-glass** for a single-administrator company in directory mode, or recovery:
  `CAN_EQUITY_BREAK_GLASS_UNTIL` (a date or time ending within 7 days from now) on the process, restart, use
  the service account token, remove it. Each use is audited as `break_glass:<action>`.
- **Under can-core, directory mode is opt-in:** `modules.equity.settings.identity: directory` in `company.yaml`,
  with the `people` module enabled (can-core then makes the network access, `directory.url` and a read-only lookup
  token; [specs/057](../specs/057-module-capability-wiring/spec.md)). Until then the mode is attestation. Once set,
  disabling `people` is refused until the setting is changed back. Opting in can freeze actions until acting users
  have linked records and holders are verified. Break-glass: `modules.equity.settings.break_glass_until` (a date or
  time at most 7 days ahead).

In directory mode, a grant to a founder in a company of two, ending or changing the vesting of an employee's
grant there, and single-administrator tasks need break-glass: see the
[table in the spec](../specs/051-holder-identity/spec.md#who-can-do-what-in-a-company-of-one-or-two).

**In attestation mode (the default of a `can` installation) one person is enough.** An administrator with the
board role and the service account token can give themself a grant without break-glass: the service account
creates the record and drafts the grant, the administrator attests and approves. The audit log shows it;
nothing refuses it.

## Grant lifecycle and immutability

`draft` then `pending_approval` then `approved` then `active`, and `cancelled`, `forfeited` or `expired`
at the end. Terms (type, quantity, strike, currency, dates, schedule, expiry, exercise window, holder,
plan, version) are editable only in `draft` and frozen by a trigger afterwards. To change an approved
grant, amend it: that creates a new draft version (`supersedes_id`, `version + 1`); the old grant is
cancelled in the same transaction when the new version is approved. A grant that already has exercises
cannot be amended (cancel the rest and grant again).

- Submit checks the plan's pool; approval checks it again inside the transaction, so two pending grants
  can never together exceed the pool.
- Activate records that the agreement was accepted; exercises need an active grant.
- Terminate records the leaving date. Vesting stops on it (inclusive). Without `for_cause` the vested
  part stays exercisable until `termination date + post_termination_exercise_days` (or the expiry date if
  earlier), then the periodic sweep expires the grant. With `for_cause` the grant is forfeited at once
  (a simplification: real plans differ).
- Milestone achievements and acceleration trigger events are append-only facts recorded separately.

### Paid and not issued

[`specs/082-equity-paid-exercise`](../specs/082-equity-paid-exercise/spec.md). Once a payment is recorded the
money has been received, so no termination, cancellation or sweep cancels the exercise. Either **issue the
shares** or return the money and **record the refund** (`POST /v1/exercises/{id}/refund`, or on the exercise
page; `finance` or `admin`, not the requester or the holder). The service moves no money.

- While one waits, **termination for cause, cancelling the grant and approving an amendment of it are
  refused**, naming the exercise.
- A termination not for cause is accepted. A payment made inside the window can be issued after it.
- The grant does not expire until the exercise is issued or refunded, and the units stay out of the plan's
  available pool.
- A payment is not recorded when it could not become shares (grant not active, paid after the window, or not
  vested): return the money. The same applies to a payment recorded after the window has ended when the plan
  no longer has the quantity available.

### When someone leaves

[`specs/080-equity-leavers`](../specs/080-equity-leavers/spec.md). Under can-core with the `people` module,
equity hears who is leaving and lists their grants for `hr` and `admin`: web UI **Leavers**, or
`GET /v1/leavers`. For each grant it shows, at the directory's leaving date or at one you enter, what has
vested, what would lapse, what termination for cause would forfeit, what is paid for and not yet issued, and
the proposed last day to exercise.

- **No event changes a grant.** A termination is recorded only when a person confirms it, grant by grant,
  with the rules of *terminate*: `hr` or `admin`, and not the holder, creator, an editor, the submitter or
  any approver (inbox approvers and those they voted for included). The web UI also asks for a recent
  sign-in.
- **Check the date.** The one you confirm is recorded, whatever the directory says. If the directory says
  something new after you looked, or an exercise, milestone or acceleration event of the grant was
  recorded, the confirmation is refused.
- **A recorded termination cannot be undone.** If it was wrong, or the person stayed, cancel the grant and
  draft a new one (it needs approval again). A forfeited or expired grant cannot be cancelled: only a new
  grant puts it right. Someone who stayed with a termination on record is listed with a warning.
- A rehired person is a new record in the directory, so the old entry stays until it is dismissed or the
  holder record is relinked.
- **Dismiss** a person for whom nothing is to be recorded (rehired as a new directory person, keeps vesting
  as an advisor). It changes no grant and can be undone.
- A grant that is approved but not active cannot be terminated, and cancelling it releases all of it, the
  vested part too: decide with your plan's terms whether to activate it first. Drafts and pending grants are
  cancelled.
- Only holder records linked to the person's directory id are found.

### Approvals inbox

[`specs/076-equity-approvals`](../specs/076-equity-approvals/spec.md). Under can-core **in directory mode**,
submitting a grant (type `grant`) and requesting an exercise (type `exercise`) put a request in the admin
UI's approvals inbox, under the company's policy (default `board|owner` and `finance|owner`).

- **Grant:** the inbox's approval does not approve the grant. A board member then approves it in equity,
  with the same rules and, in the web UI, the same recent sign-in as before, and is the approver of record.
- **Exercise:** the inbox's decision approves it. Under the default `finance|owner` policy, `board` and
  `admin` can no longer approve exercises (they can still reject); name them in a company policy to keep that.
- Everyone who voted must hold `equity.board` (grant) or `equity.approve` (exercise); they, and whoever a
  delegate voted for, must be directory persons who neither made, requested nor hold the record. Otherwise
  nothing is approved.
- Everyone who approved a grant, in the inbox (also by delegating) or in equity, cannot record its
  termination, milestones or acceleration events.
- The holder's account is excluded in the inbox where equity knows it (it has recorded that account before).
- A rejection, cancellation or expiry in the inbox changes no record: reject it in equity (a grant returns
  to draft and can be submitted again). Equity's reject step works at any time and withdraws the request.
- If can-core cannot be reached, submissions are accepted and queued, and nothing can approve them.

Standalone, and under can-core in attestation mode, this service decides by itself: the `board` role
approves grants, and `finance`, `board` or `admin` approve exercises. The `board` module's `resolutions`
capability (`docs/board.md`) is still not connected to grants.

## Vesting calculator

A pure function (`core/equity/vesting.go`): the same input always gives the same answer; it reads no
clock. Inputs: total, vesting commencement date, schedule, as-of date, optional termination date,
achieved milestones, acceleration trigger events.

- Periodic schedules: `months` in total, `cliff_months` (nothing vests before it; at the cliff the
  cumulative amount for the months elapsed vests), `interval` monthly or quarterly (months and cliff must
  be multiples of 3 for quarterly). Maximum 600 months.
- Month counting adds whole months to the commencement date and clamps the day to the last day of the
  target month: a grant starting on the 31st vests on the last day of shorter months; a 29 February start
  vests on 28 February in common years and 29 February in leap years. A month counts on its anniversary
  date, not before.
- Tranche schedules: dated tranches and milestone tranches (vest when recorded as achieved, on or before
  the as-of date) with basis points summing to 10000.
- Termination cut-off: vesting is computed as of `min(as-of, termination date)`; a vesting date equal
  to the termination date counts.
- Rounding policy (`rounding`): the cumulative amount is rounded, never each instalment, so the total is
  exact and the result never decreases. `floor` (default): whole shares rounded down, the last
  instalment takes the remainder; `nearest`: whole shares, half up (clamped to the total); `fractional`:
  four decimal places rounded down.
- Acceleration clauses are data: `single` needs one trigger event, `double` needs two (any order). When
  the last trigger has happened, `percent_bp` of what was still unvested vests at that date. A clause
  whose date is after the termination date applies only if `applies_after_termination` is set. The
  service does not decide whether a transaction is a change of control; the person recording the event
  does, and it is audited.
- Properties tested (including a fuzz target): never negative, never above the total, never decreasing
  as the date moves forward, nothing before the start, everything after the term.

Exercisable quantity = vested minus exercised minus quantity reserved by open exercise requests, inside
the exercise window, on an active grant. Exercise cost = quantity x strike, rounded half away from zero to
the minor unit. SARs cannot be exercised through the service (see limits).

## Pool and cap table

Pool for a plan as of a date: authorised, granted outstanding (approved grants not yet cancelled,
forfeited or expired, minus exercised), exercised (issued shares), available, and the amount pending
approval. A lapsed grant releases its unexercised part. Plans of a class cannot reserve more than the
class authorises.

The cap table is computed as of any date from the ledger (effective dates) and the grants (approval,
termination and terminal dates). `basic` shows issued shares by holder and class; `fully-diluted` adds
outstanding options (vested and unvested) and the available pool. Ownership is in parts per million,
allocated by the largest remainder method so the parts always add up to exactly 1,000,000. Warnings are
returned when issued shares plus options and pool exceed a class's authorised shares. Names are included
only on request and with the identity permission.

The ledger is append-only (triggers refuse UPDATE and DELETE): correct a mistake with the opposite
entry. A holder's balance can never go negative on any date (a backdated removal is checked against the
whole history), a class can never have more shares in issue than authorised, and entries cannot be dated
in the future.

## Round modelling (illustrative)

**Everything here is illustrative.** A documented simple formula over the recorded data, not a legal
conversion calculation. Real SAFE and note terms (pro-rata rights, MFN, conversion mechanics, day counts,
which securities count in the capitalisation) differ per instrument and per lawyer. The result is
labelled `illustrative` with a notice, and nothing computed is ever written to the ledger.

```
S      = fully diluted shares before the round, plus any option-pool top-up, excluding
         the converting instruments below.
P      = pre_money / S                              (round price per share)
amount = principal (+ simple interest for a note: principal x rate x days / 365)
discount price  D = P x (1 - discount)              (D = P without a discount)
pre-money SAFE and convertible note:  price = min(D, cap / S);  shares = amount / price
post-money SAFE: the holder owns amount / cap of the capitalisation C that includes every
         post-money SAFE, so C = (S + shares of the other instruments) / (1 - sum of amount/cap)
         and shares = amount / cap x C; if the discount gives more shares (amount / D), that
         wins and the instrument leaves the cap group; repeated until stable.
new investor shares = investment / P
```

Shares are rounded down to 4 decimal places; prices are shown to 6 decimal places. Post-money SAFEs whose
amounts reach their caps are refused. Convertibles are recorded as data (terms sealed) and are never
converted by the service: conversion is a legal event you record as a ledger issuance after it happened.

## Encryption and key rotation

Sensitive columns are sealed with XChaCha20-Poly1305: stakeholder name, email and tax id; grant notes;
exercise payment references; convertible terms; valuation price and notes. The additional data binds
each ciphertext to its row and field (for example `stk_...:name`), so a value copied to another row or
field fails to open. The keyring is a mounted file of lines `<key-id> <64 hex chars>`, newest first,
mode 0400, 0440 or 0600, a regular file (not a symlink), owned by the service user or root; the service
refuses to start otherwise and the Secret must be mounted with `subPath`.

Rotation: add a new key at the top of the keyring, restart, run `can-equity rotate-keys`. Every value is
re-sealed with a compare-and-swap (the update applies only if the stored ciphertext is still the one
that was read), so a concurrent write is never overwritten; values that changed meanwhile are retried.
When it reports 0 re-sealed values, remove the old key.

## Audit

Every write, every denied attempt (throttled per actor so it cannot fill the log) and every read of a
sensitive field is recorded in an append-only table (triggers refuse UPDATE and DELETE) whose rows are
hash-chained: each hash covers the previous one. A read that returns many records (lists, cap table,
exports) is audited per record in one transaction. Reads are audited BEFORE the data is returned: if the
audit cannot be written, nothing is returned (fail closed). Mutations write their audit entry (and the idempotency record of a create) in the same database transaction as the change: if the entry cannot be written the change does not commit. The log holds actor ids, action, resource ids
and field names only, never names, amounts or notes. `can-equity verify-audit` recomputes the chain. It
detects accidental damage and edits by anyone who does not rewrite the whole chain; to defend against a
database administrator, keep the latest hash somewhere they cannot write.

## Retention, legal hold and erasure

| Class | Default | Holds |
|---|---|---|
| `equity-ledger` | legal | issuances, transfers, exercises, grant terms, convertibles, structure |
| `equity-stakeholder` | 7y | name, email, tax id, person link |
| `equity-grants` | 7y | grant notes, payment references, draft grants |
| `equity-valuation` | 7y | valuation price and notes |
| `equity-audit` | legal | the audit trail |

Defaults are starting points to review against local law, not advice. The ledger and audit classes can only
be configured as `legal`.

**Legal retention overrides erasure.** Issued share records, approved grants and exercises are part of the
legal record and are kept. Erasure therefore pseudonymises: the stakeholder's name, email, tax id and
person link are removed and the row stays as an opaque id (`[erased]`); free-form grant notes and payment
references are cleared; draft grants and cached idempotency keys are deleted; open exercise requests are
cancelled. The response lists what was retained and why. Erasure is refused to the holder themself (see
separation of duties), while a legal hold is set
(admin sets and lifts holds) and while the stakeholder has pending, approved or active grants (cancel or
end them first). It writes tombstones (`stk_` subject, classes `equity-stakeholder` and `equity-grants`)
that can-core collects into the backup erasure ledger (within minutes; [backup-restore.md](backup-restore.md#erasure-tombstone-ledger)) so a restore re-applies the erasure, then checkpoints and
truncates the WAL and runs VACUUM (secure delete is on). Earlier backups keep the data until they expire.
`can-equity purge -subject stk_... -class all` is the replay hook; it is idempotent and refuses the legal
classes.

The retention sweep (hourly, or `can-equity retention`) pseudonymises stakeholders with no live grants,
no recent activity and no hold after the period, clears old notes and payment references of terminal
grants, and clears sealed valuation prices after the period. It never touches the ledger.

## Events

All carry ids and dates only (never names, quantities, prices or valuations); schemas in
`schemas/events/`, fixtures in `testdata/events/`. Signed webhook delivery with retries, at least once.

- `equity.grant.approved.v1`: `grant_id`, `stakeholder_id`, `entity_id`, `plan_id`, `approved_on`.
- `equity.grant.vested.v1`: `grant_id`, `stakeholder_id`, `entity_id`, `vested_through`. Announced by the
  periodic sweep when more has vested than was last announced; one event per increase seen by a sweep, so
  several instalments between two sweeps give one event.
- `equity.exercise.recorded.v1`: `exercise_id`, `grant_id`, `stakeholder_id`, `entity_id`,
  `recorded_on`. Emitted when the shares are issued into the ledger.

Received from can-core: `approval.decided.v1` (the inbox, above) and, from `people`,
`person.status_changed.v1`, `person.offboarded.v1` and `person.erased.v1` ([when someone
leaves](#when-someone-leaves)).

## Configuration

`/etc/can-equity/equity.yaml` (strict: unknown keys are errors):

```yaml
listen: ":8081"
db_path: /data/equity.db
keyring_file: /etc/can-equity/keys/keyring   # required
webhook: { url: "" }                          # can-core event endpoint; needs CAN_EQUITY_WEBHOOK_SECRET
introspect: { url: "", allow_insecure_http: false }
retention: { equity-stakeholder: 7y, equity-grants: 7y, equity-valuation: 7y }
directory: { url: "", allow_insecure_http: false }   # the people module's API; empty = attestation mode
ui: { enabled: false }                        # the web UI, below
```

Environment: `CAN_EQUITY_API_TOKEN` (at least 24 characters, the service account), `CAN_EQUITY_WEBHOOK_SECRET`,
`CAN_EQUITY_INTROSPECT_TOKEN`, `CAN_EQUITY_DIRECTORY_TOKEN` (with `directory.url`; can-core supplies the lookup token of people; by hand, that or a people token with
`people.read` and `people.write`), optional `CAN_EQUITY_BREAK_GLASS_UNTIL`, `CAN_EQUITY_CONFIG`, `CAN_EQUITY_KEY_FILE`. The introspection
endpoint answers `{active, subject, roles, person_id}`; unknown roles are dropped and a malformed
`person_id` fails the request. Failed authentications are rate limited per address; a request with a
valid credential is never refused because of what else the same address sent. Request bodies are
limited to 64 KiB and strict JSON; database work has deadlines and list sizes are capped.

Commands: `can-equity serve | check-config | healthcheck | rotate-keys | retention | verify-audit |
identity-report | purge -subject <stk id> -class <class|all> | version`.

Create endpoints that make records (grants, exercises, ledger entries) honour an `Idempotency-Key`
header: the same key and body replays the first result (200), the same key with another body is a 409.
The table stores resource ids only, so a replay re-reads the record under the caller's current rights.

## Web UI

Off by default. [`specs/066-equity-ui`](../specs/066-equity-ui/spec.md) has the requirements and the
[route table](../specs/066-equity-ui/contracts/ui-routes.md). Server-rendered pages, no JavaScript, served on the
module's listener beside `/v1`.

```yaml
ui:
  enabled: true
  # insecure_cookies: true   # plain-HTTP development only (drops Secure and the __Host- prefix)
  # trust_proxy: true        # behind your ingress: take the client address from X-Forwarded-For
  # idle_minutes: 30
  # absolute_hours: 8
  # token_login: false       # only launch tickets from the admin UI's Apps page
```

Under can-core, `modules.equity.expose.ui: true` turns it on and routes `https://equity.<domain>`
([`module-routing.md`](module-routing.md)); **Open** on the Apps page signs a person in. The upgrade that brings
the UI is held for the operator's approval, because it adds web paths to the module.

- **Holders** see **My equity** and **Documents**: only records linked to their person and confirmed by a
  second person.
- **HR, finance, board and admin** see **Company** and **Holder checks**, with what their roles allow.
  Confirming a person link sends the person id the page showed and is refused if the record was relinked since.
  The directory's name is shown only to a directory credential that gets names (can-core's lookup token does
  not): otherwise look the id up in People first.
- The grants export is the current state, whatever "as of" date is entered; the date applies to the cap table
  and the ledger.
- With the [approvals inbox](#approvals-inbox), a grant or exercise page says where the request stands and
  offers only what can work.
- Grant approval, activation, draft deletion, payment, share issue and holder confirmation ask you to confirm
  who you are again (your token, or an admin sign-in at most 5 minutes old).
- The service account token cannot sign in.

**Read before relying on it.** For self-service, grant administration and approval the account must be a person:
set `modules.equity.settings.identity: directory` with the `people` module, and assign `equity:board` to the
directors ([Who is the board](#who-is-the-board)). In the default attestation mode no can-core sign-in can
draft or approve a grant.

In the Compose stack the UI is on at `http://equity.localhost:8080/` and, for Apps, `http://localhost:8186`.

## Notes on rate limiting, timing and permissions

- Authentication runs before the limiter, so a valid credential is never throttled by failed ones; only
  failures count. With an introspection endpoint configured, every request with an unknown token costs one
  call to it (answers, including refusals, are cached briefly), so a flood of bad tokens is amplified into
  introspection calls. Keep the endpoint behind network policy and rate limit it at can-core.
- The per-user limit (burst 120, 20 per second) is keyed on the authenticated subject. can-core calls with
  one service-account subject (`svc-can-core`), so all can-core traffic shares one bucket; bulk imports
  must be paced. Keying on the end user passed by can-core is a later change.
- A record that exists but is not yours and one that does not exist both answer 404, but the first writes a
  denial audit row (throttled per actor) and the second does not, so a response-time difference is possible.
  This is not equalised.
- The coarse role permissions in `module.yaml` (`equity.read`, `equity.write`, `equity.approve`, ...) only
  gate the capability verbs. They are broader than the service policy: for example `admin` and `finance`
  hold `equity.approve` because they approve exercises, yet the service refuses both on grant approval,
  which needs the `board` role (`equity.board`). The service policy (`core/equity/policy.go`) is the authority.
- Exports fail with 409 beyond 50,000 rows instead of truncating; narrow them with `as_of` or page the ledger.
- Exercise lists return 500 per page with a `next_cursor` (query `cursor`).

## Residual separation-of-duties limits

- **Two people are enough** in directory mode (one in attestation mode, with the service account token and the
  board role). Collusion, or a confirmer who does not read what they confirm, passes every check.
- **One confirmation covers all later ledger entries** to that record.
- **The directory is trusted.** Whoever can edit it (or holds the people service token, or equity's own
  directory token) can invent persons and link accounts; with the power to create accounts that is two actors.
- **Attestation mode** does not connect accounts to holders: a holder can write their own ledger entries once
  someone else attested the record, and can attest a record of their own that someone else entered. The service
  account runs grants and ledger writes on established holders there. Human `hr`, `board` and `admin` tokens
  should carry a `person_id` claim from the identity provider, or they are checked by subject only.
- **One human, two subjects.** In directory mode the directory links one account per person and an unlinked
  account cannot act; in attestation mode two accounts of one human are two people.
- **Deployment control** (environment, secrets, the database file) defeats all of it.
- **Triggers are not access control.** The database triggers repeat the rules for bugs in the service, not
  for someone with write access to the SQLite file, who can drop them. Keep the file out of reach and keep
  a copy of the audit chain head elsewhere.
- **Chain history.** The grantor chain is the creator, every editor, every submitter (a rejection and
  resubmission by someone else does not remove the first submitter) and the grantee. Whoever created or
  confirmed the holder record is not in it, so a shell record that a second actor confirmed can be approved
  by its creator. Terminations are accepted at most 90 days back, like
  milestones; an older correction is a cancel and a new grant.

## Not implemented, limits and gaps

- **Not implemented, by design:** 409A or any valuation methodology and the rule that a strike must be at
  or above fair market value; ISO and NSO limits and qualification; tax treatment and withholding; 83(b);
  ESOP and country scheme rules; securities exemptions; share-register and filing law. Valuation records
  are data only; nothing checks a strike against them or expires a grant because a valuation expired.
- SAR cash settlement is not modelled (exercise requests on a SAR are refused). RSU settlement is modelled
  as an exercise with a zero strike. Partial payment and net or cashless exercise are not modelled: the
  payment must equal quantity x strike exactly.
- **Grant terms and ledger quantities are plaintext in the database** (quantity, strike, schedule): pool and
  dilution queries and the immutability triggers need them. Only identity, notes, payment references,
  valuations and convertible terms are sealed. An encrypted volume and encrypted backups are required.
- Strikes are integer minor units: sub-minor-unit strikes (for example USD 0.0001) cannot be represented.
- No per-subject crypto-shredding: erasure pseudonymises and clears; backups keep older data until they expire.
- Partial can-core wiring: personal access tokens are introspected when the `CAN_API_URL` variables are set
  (so far only exercised in the compose development stack); can-core generates the keyring and installs the
  chart. In directory mode grants and exercises go to can-core's approvals inbox
  ([specs/076](../specs/076-equity-approvals/spec.md)) and the directory's events list leavers
  ([specs/080](../specs/080-equity-leavers/spec.md)); equity's own events do not go through can-core.
- The vesting event only announces increases seen by a sweep and carries no amounts.
- Fully diluted figures count approved grants from their approval date; convertibles are shown by the
  what-if model only, not in the cap table; the model is illustrative.
- A for-cause termination forfeits everything unexercised; real plans differ. Acceleration is data plus
  recorded triggers.
- The web UI covers part of the API ([specs/066](../specs/066-equity-ui/spec.md)); no investor portal, the `board` and `entity` modules are separate (E17b, `docs/board.md`, `docs/entity.md`), no
  import of Captable files, no PDF export.
- Only installed on a test cluster (CI waits for Ready), not used there; no load or soak measurements beyond the RAM figure in the module README.
