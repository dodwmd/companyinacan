# Provisioning: joiners, movers, leavers and SCIM

The in-house `provisioning` module (`cmd/can-provision`, library `core/provision`) provides the
`identity.provision` capability. It has two halves that share one SQLite file:

1. a **SCIM 2.0 server** over the people directory, so external applications and identity providers
   can read users and manage access groups;
2. a **provisioning engine**: joiner, mover and leaver workflows made of ordered, idempotent steps
   against *connectors* (downstream systems), with retries, dead-lettering, compensation, approvals for
   privileged access, an audit trail and a can-core kill switch for the tokens and sessions of people
   who left.

**Status: experimental.** Everything below was built and tested offline against fakes. This is a tool,
not legal, security or HR advice: who must lose access when, and what must be retained, is the
operator's responsibility. [Unverified](#what-is-unverified-and-known-gaps) lists exactly what has not
been proven. Spec: [`specs/028-identity-provision/`](../specs/028-identity-provision/).

## The flows

Every workflow starts from an event or an API call, **re-reads the person from the directory** and
refuses to run when the directory status does not fit. An event is a hint, never an authority: a
forged `person.offboarded.v1` for an active person starts nothing.

| Trigger | Workflow | What it does |
|---|---|---|
| `person.created.v1` with status `onboarding` or `active`; `person.status_changed.v1` to `onboarding` or `active`; a completed checklist task with action `identity.provision` | **joiner** | per connector: create the account (adopting one that exists), add default groups and the person's SCIM groups; then create the manager and IT checklist from the people template |
| `POST /v1/provision/runs` (`mover`), or a SCIM group membership change (except while the person's joiner is still running and has recorded no account) | **mover** | per connector with an account: update the account, add the groups gained, remove the groups lost (only groups this module added); [other connectors are reported](#accounts-provisioning-did-not-create) |
| `person.status_changed.v1` to `offboarding`; to `former`; `person.offboarded.v1`; a completed task with action `identity.deprovision` or `identity.disable` | **leaver** | per connector: remove group memberships, disable the account; optionally delete it N days later; revoke the person's can-core tokens and sessions; create the offboarding checklist |

`candidate.hired.v1` is deliberately **not** subscribed. It carries a candidate id, not a person id; the
hire hand-off makes the people module create the person, and `person.created.v1` is what starts the
joiner. Subscribing to both would start two joiners.

### Accounts provisioning did not create

Provisioning records the accounts it creates, and those an administrator links
(`PUT /v1/provision/people/{id}/accounts/{connector}`). A person may have others: staff imported from CSV
publish no joiner event, a connector may be added later, someone may have made an account by hand. A leaver
or mover **never skips such a connector and reports success**. The step is marked `unlinked` and:

| Case | Leaver | Mover |
|---|---|---|
| `scim-client`: exactly one user with the work email as `userName` | disabled and recorded (never deleted, no group changes) | dead: `account_not_linked` |
| `scim-client`: no user with that `userName` or email | step skipped, `no_account_found` | same |
| `scim-client`: two matches, another person's `externalId` or recorded account, or the address only among another user's emails | dead: `ambiguous` or `identity_mismatch` | same |
| another current person has the same work email | dead: `shared_login` | same |
| `webhook` and the stubs (they cannot look up), or no work email | dead: `manual_check_required` | same |
| can-core, when the directory links no `user:...` `sso_subject` | dead: `no_core_account` | not applicable |

A dead step is the manual task: the run ends `failed`, `provision.failed.v1` is published, and
`GET /v1/provision/dead-letters` names the connector. Check that system (for `no_core_account`, the Users
page of the admin UI) and remove the access. To have provisioning do it, link the account (or set the
person's `sso_subject`) and `POST /v1/provision/runs/{id}/retry`. Where there really is no account the run
stays `failed` as the record that someone had to check.

**Limits.** The lookup knows only the current work email: an account under another login or an old address is
reported as not found, and the run can succeed. Dry runs look nothing up. Standalone (no can-core) there is
no can-core step to flag. Verified against a fake SCIM server only.

### Effective dating

A leaver's steps carry a `not_before`: by default the **start of the last day** (`workflows.leaver_cutoff:
end_of_day` makes it the start of the next day) (`effective_date`, in the
configured time zone). Nothing is disabled before it. For a person in `offboarding` with an `end_date`
on record the run waits (state `scheduled`); with no end date it waits indefinitely for the
`person.offboarded.v1` event, which is emitted when people applies the change to `former`.

### Called off, rehired, offboarded again

* **Called off** (status back to `active`, and the directory agrees): the live leaver is cancelled,
  whatever it has done so far. Nothing more is removed or deleted and **nothing is given back**: enable
  the accounts by hand, link them (below) and re-add what they need. A call-off that arrives after the
  person started offboarding again cancels nothing. While the directory still says `offboarding` the
  event is refused (503) so that can-core delivers it again; a call-off that really was overtaken ends
  as a dead delivery there, which needs no action. A call-off the directory confirms also clears the
  urgent flag (also when no leaver is live any more): a later offboarding ends access on its last day
  unless it is flagged again.
* **A live leaver is given more steps, never replaced.** A leaver trigger first releases what the run
  already plans (an earlier date or urgent), which needs no directory. Then missing removal steps are
  appended to the same run: after every `person.status_changed.v1` to `offboarding`, each removal the
  run has finished with or never had (so accounts are disabled again); after any other trigger
  (including urgent and `POST /v1/provision/runs`), those for an account or group now on record that
  the run will not remove. Existing steps are not cancelled or moved later, and an appended removal is
  not dated after the run's date. If the directory cannot answer, the release stands and the event is
  delivered again. A **finished** leaver does not stand for a new offboarding either: a new run starts.
  A live dry-run leaver is cancelled and replaced by a real one.
* Within a leaver, a step that is waiting (a backoff, the kill switch waiting for `former`, a later
  date) does not hold back other removals or the checklist. A deletion still waits for every step
  planned before it.
* **A deletion is checked again when it falls due**: it is skipped (`not_leaving`) if the directory says
  the person is neither `offboarding` nor `former`, waits while the directory cannot answer, and is
  dead-lettered (`identity_mismatch`) if another person's record can still be the holder of the same
  downstream account: it is recorded `active` there, or came to hold it (created, adopted or linked)
  later than this one. So after a rehire adopts an old account, the old record never deletes it and the
  new record's own deletion runs. Accounts recorded before this was tracked are dated by the step that
  created them, else by their last change.
* An account somebody enabled by hand and **did not link** is only noticed by a new
  `person.status_changed.v1` to `offboarding`, or by an old run that has not disabled it yet. Link it.
* Accounts left disabled by a called-off leaver are disabled again by the next one but, being recorded
  `disabled`, are not scheduled for deletion. If the call-off never arrived, the old run keeps its
  dates, and appended steps are dated no later than them.

### Nothing is granted to a person who is leaving

Every `create_account`, `update_account` and `add_group` call, including one made to compensate a failed
mover, reads the person's status when it runs, whenever it was planned. For someone `offboarding` it
is dead-lettered (`person_offboarding`) without compensating the run (the leaver decides when access
ends); for someone no longer employed, `not_employed` (a joiner is then compensated; a mover is not,
and goes on to remove the groups it was to remove). A compensation refused this way is `comp_failed`.
`update_account` never sends `active`, to either connector type: a webhook receiver must leave the
account's enabled state alone on update.

**Terminations that cannot wait for `former`**: can-core refuses the kill switch until the people module
reports the person offboarded, so someone still `offboarding` and flagged urgent keeps their can-core
tokens and sessions until then. An administrator with `rbac.manage` can end them at once with
`POST /api/v1/identity/revoke-now {"subject": "user:..."}` on the can-core admin API (audited with the
actor; not for your own account). Disabling an owner needs an owner (403 otherwise), the last enabled
owner can never be disabled (409; the module-driven revocation obeys the same rule), and an unknown
account is 404, not an audited no-op. To undo a disable: an owner calls
`POST /api/v1/identity/enable {"subject": "user:..."}` (audited), or `can-core admin enable --username <name>`
inside the pod (break-glass, audited). `admin reset-password` refuses a disabled account, so a
password reset can never quietly bring one back. Enabling does not restore tokens or sessions.

**Urgent terminations**: `POST /v1/provision/people/{id}/urgent` (`provision.admin`, never for
yourself, only for someone who is offboarding or former) releases every access-removal step at once and
releases the run at once (removal was never gated; deletion still is). The flag is audited.

### Steps, retries, dead letters, compensation

* Every step is persisted before and after it runs; a step found `running` after a crash is retried
  with the **same idempotency key** (`<run id>:<step number>`) so a connector can de-duplicate.
* Transient failures (network, 5xx, 408, 429) back off exponentially (`base_delay` doubling up to
  `max_delay`) and stop after `max_attempts`. Waiting is different from failing: an outage of can-core
  or the directory, and the directory still saying `offboarding` while the kill switch is due, use a
  separate wait counter, back off exponentially up to `max_delay` and never use up an attempt or
  dead-letter the step. Retrying a dead-lettered step (`POST .../retry`) resets its counters and asks
  for a fresh approval if it needs one; permanent failures (4xx, unimplemented, hostile
  responses) stop at once. A stopped step is **dead-lettered**: `provision.failed.v1` is published and
  the run appears in `GET /v1/provision/dead-letters` until an administrator retries it (a compensated
  run cannot be retried and stays listed).
* A failed **joiner or mover** is compensated: completed steps are undone newest first (accounts are
  disabled, not deleted, unless `compensate_with_delete`). A failed **leaver** is never rolled back
  (access is not handed back automatically) and one dead step does not stop the others: the remaining
  accounts are still disabled and the run ends `failed`.
* A **compensated run cannot be retried** (`POST .../retry` answers 409). This covers a run that ended
  `compensated`, and one that ended `failed` because part of the compensation failed: a retry would run
  only the dead steps, not the undone ones, and report success with the access missing. Fix the cause,
  then start a new run (`POST /v1/provision/runs` with a **new** `Idempotency-Key`; the old key returns
  the old run). It plans every step again, with new connector keys and new approvals. After a failed
  compensation, also check the connector named by the `comp_failed` step. A run retried before this
  rule existed may say `succeeded` with the account still disabled: check the accounts. A leaver is
  never compensated.
* **Provisioning never enables a disabled account.** Where it records the account as `disabled` (by
  compensation or by a leaver), a `create_account` or `add_group` step is dead-lettered with
  `enable_account_manually` and nothing is sent to the connector (a webhook receiver might reactivate
  on `create_account`). The run carries on, nothing is compensated because of it, and it ends `failed`.
  So **a new joiner run after a compensated one needs a manual enable and link for each account that
  compensation disabled** (with `compensate_with_delete` the accounts are created again instead). To
  resolve it:
  1. check the person is not offboarding or former, and has no leaver run. If they are leaving, stop:
     do not enable anything;
  2. enable the account in that system (if it no longer exists there, create it);
  3. record it as active: `PUT /v1/provision/people/{id}/accounts/{connector}`
     `{"external_id": "<its id in that system>"}` (`provision.admin`);
  4. `POST /v1/provision/runs/{id}/retry` on the failed run, which runs the dead steps (and asks again
     for any approval they need). If that run had also been compensated, start a new run instead.
* Retrying a joiner or mover is refused (409), like starting one, for a person who is offboarding or no
  longer employed.
* A **leaver disables every account on record that is not `deleted`**, including one recorded as
  `disabled`, because somebody may have enabled it by hand. It deletes (`delete_after_days`) and so
  waits for approval only for accounts recorded `active`. Disabling an account that is already disabled
  or gone must succeed: `scim-client` treats 404 as done; a `webhook` receiver must answer 2xx for
  `disable_account` and `remove_group` on a disabled or unknown account, or the step is dead-lettered
  and the leaver ends `failed`. A leaver run that already exists keeps the steps it was planned with:
  one planned before this rule has no disable for a recorded-disabled account, so check those by hand.
* A **mover skips a connector whose account is recorded as `disabled`**: it changes nothing there,
  reports no step for it, and can end `succeeded`. An update planned before the account was disabled is
  skipped (`account_disabled`) when it runs.
* The task step is optional: a checklist that cannot be created never fails a run.

### Approvals and separation of duties

A step is **sensitive** when it grants a privileged group (`workflows.privileged_groups`), creates an
account on a `privileged: true` connector, or **deletes** the account of a leaver who is privileged (or
whose connector is). A sensitive step opens a can-core approval (`privileged-access`, or
`privileged-leaver` for a deletion) whose requester is the person the run is about, so can-core's
separation of duties keeps them from approving their own access or removal. The module checks again on
the signed `approval.decided.v1`: it rejects the decision if any approver, **or anyone a delegate
approved for** (`on_behalf_of`), is the person, their linked account, or whoever started the run
(compared without regard to case). Without an approvals engine a sensitive step is rejected (fail
closed).

**Limitation: the refused vote still ends the request.** can-core does not know which accounts belong to
the person or the initiator, so their own `user:` account, or a delegate of it, can be offered the
request and cast the vote. The module then refuses the decision: the step is `rejected`
(`separation_of_duties`), the privileged action is not run, and the run fails as for any rejected
approval. Nobody else can vote on that request any more. For a leaver's deletion, `POST .../retry`
opens a new request. A joiner or mover that had completed steps has been compensated by then and cannot
be retried: start a new run, which opens a new request. A person with no linked account, or with a second
account that is not linked, is not recognised, and a run started with the module's static API token
names no initiator account.

**Access removal is never gated.** A leaver's group removals, account disables and the can-core kill
switch run on the last day whatever the state of any approval: a pending, refused or expired approval can
only ever stop an *irreversible* step (deleting the account, planned last, after `delete_after_days`),
never leave access enabled. A rejected deletion leaves the account disabled. For joiners and movers a
rejected grant fails the run and compensates what it created.

The module never completes a checklist task and never assigns one to the person it concerns; the
checklist templates carry the assignees (the people module refuses an `identity.*` action assigned to
the person themself).

### The can-core kill switch

The last leaver step asks can-core to end the person's personal access tokens and sessions:
`POST /v1/identity/revoke {party_id, subject}` on the module API, authenticated by the module's
projected token. can-core allows it only when

* the caller provides `identity.provision`,
* the **people module** (the authenticated source of the event, never a request field) published
  `person.offboarded.v1` for that `party_id` and its `effective_date` has been reached,
* `subject` is the account the directory linked to that person: the event carries `subject_ref`, the
  first 32 hex characters of the SHA-256 of the person's `sso_subject`, so the link is checked without
  the subject or anything personal being in an event.

It is idempotent, audited in the same transaction as the change (party id and counts), and rate limited
to 120 calls per module and minute (a mass offboarding is many calls; the module treats a 429 or any
outage of can-core as "wait", which never uses up a step's attempts). It also disables the person's
administrator account (a disabled account cannot start a session, by password or by SSO) and removes
their push subscriptions, in the same transaction. The caller must be the resolved provider of
`identity.provision` and enabled. can-core rebuilds its offboarding facts from the stored events at
start. It cannot revoke anyone else. The person's `sso_subject` must be
the can-core subject (`user:<name>`, for SSO users `user:sso-...`) for the revocation to apply; for a
person with any other `sso_subject`, or none, the step is dead-lettered (`no_core_account`) and the run
ends `failed`.

## Connectors

| `type` | What it is |
|---|---|
| `scim-client` | pushes to a downstream SCIM 2.0 server: looks the user up by `userName` before creating (so a retry adopts), treats "already gone" as success for disable and delete, never creates a missing group; a lookup answer without `totalResults` (or with a count but no `Resources`) is a failure, not "no account" |
| `webhook` | one signed JSON POST per operation: headers `Idempotency-Key`, `X-Provision-Timestamp`, `X-Provision-Signature: v1=HMAC-SHA256(secret, "<ts>." + body)`; it may answer `{"external_id": "..."}` |
| `google-workspace`, `github`, `slack` | **stubs**: no network, every operation fails permanently with `unimplemented`. They exist so the interface and the dead-letter behaviour are real; a workflow that names one fails loudly instead of pretending access was changed |

All outbound calls go through one HTTP client that refuses non-public destinations at connect time
(so DNS rebinding does not help; `core/server/netguard`), does not follow redirects, ignores proxy
environment variables, bounds the response to 1 MiB and every call to a deadline. Configured URLs must
be `https` without credentials, query or fragment and, unless `allow_private` is set for an in-cluster
target you chose on purpose, must not be a literal private address. Error text never contains a
downstream response: only a short machine code is stored.

### Configuration (`provisioning.yaml`)

```yaml
directory: { url: "http://people-api.mod-people.svc.cluster.local:8081", allow_insecure_http: true }
tasks: { joiner_template: tpl_..., leaver_template: tpl_... }   # people checklist templates
workflows:
  privileged_groups: [admins]
  dry_run: false            # the chart ships true: record plans, call nothing
  delete_after_days: 0
  timezone: Australia/Sydney
  leaver_cutoff: start_of_day   # or end_of_day: access lasts through the last day
retry: { max_attempts: 5, base_delay: 30s, max_delay: 1h, step_timeout: 30s }
scim: { max_scan: 5000, require_if_match: true }
connectors:
  - { name: wiki, type: scim-client, url: "https://wiki.example.com/scim/v2", token_env: CAN_PROVISIONING_CONN_WIKI_TOKEN, default_groups: [all-staff] }
  - { name: hooks, type: webhook, url: "https://hooks.example.com/provision", secret_env: CAN_PROVISIONING_CONN_HOOKS_SECRET, privileged: true }
  - { name: gws, type: google-workspace }   # stub
```

Secrets come from the environment only: `CAN_PROVISIONING_API_TOKEN` and `CAN_WEBHOOK_SECRET`
(generated by can-core), `CAN_PROVISIONING_DIRECTORY_TOKEN` (limited to `people.read` and `people.write`:
the directory API only returns `sso_subject` to the `hr` role; under can-core the `people` module generates it
and can-core copies it here), and one variable per connector. Nothing logs a token or a secret.

**Dry run** (`workflows.dry_run: true`, or `dry_run: true` on a run) records the plan and marks every
step skipped without calling a connector. `POST /v1/provision/plans` shows the plan of a hypothetical run
without storing anything. Start with dry run on, read the plans, then turn it off.

## The SCIM server

Base path `/scim/v2` (public through the `scim` subdomain). It implements `/ServiceProviderConfig`,
`/Schemas`, `/ResourceTypes`, `/Users` and `/Groups` for the subset documented in
[`contracts/openapi.yaml`](../specs/028-identity-provision/contracts/openapi.yaml):

* **Auth**: `Authorization: Bearer scim_...`. Tokens are created by `provision.admin`
  (`POST /v1/provision/scim-tokens`), shown once, stored as a SHA-256, carry `scim.read` (GET) and/or
  `scim.write` (everything else, implies read), expire (1 hour to 1 year) and can be revoked. A valid
  token is never throttled; invalid ones are slowed after 300 per minute.
* **Format**: requests with a body must be `application/scim+json` (else 415); responses are
  `application/scim+json`; errors follow RFC 7644 (`status` as a string, `scimType`).
* **Filter**: `attr eq "value"` terms joined by `and`, attribute names from an allow-list, at most 512
  characters and 8 terms, parsed in one linear pass and matched in memory (nothing is built into a
  query). Everything else is `400 invalidFilter`.
* **Pagination**: `startIndex`, `count` (at most 100). A listing reads at most `scim.max_scan` people
  (`400 tooMany` beyond that unless the filter is `id eq`, or `userName eq` / `emails.value eq`, which stop
  at the match and may read up to 50,000) and at most four listings run at once.
* **ETag / If-Match**: every user and group has a weak ETag; `If-Match` is **required by default** on PATCH and
  DELETE (`428` without it, `412` when stale); set `scim.require_if_match: false` to make it optional. A user
  PATCH checks the version and writes under one lock, but the directory has no conditional update, so
  this holds for writes through one instance of this module only.
* **Users are owned by the directory.** They cannot be created, replaced or deleted through SCIM
  (`403 mutability`). `PATCH` accepts `add`, `replace` and `remove` on `displayName` (the preferred
  name) and the work phone only; `active`, `userName`, `name`, `emails` and the rest answer
  `400 mutability`. Writes are audited with ids only.
* **What is exposed**: id, userName (work email, else the id), displayName, name, work email, work
  phone, `userType`, `active` and the manager's id. **Never**: date of birth, national id, address,
  personal phone, compensation, `sso_subject`, legal-hold or erasure flags. `active` is true for
  `onboarding`, `active`, `leave` and `offboarding`: **leave is masked** because it can reveal health or
  family circumstances. Candidates are not shown.
* **Groups** are this module's access groups. **`scim.write` on a group is a downstream grant** when a
  connector has `sync_groups: true`; the default is `false` (only the connector's `default_groups` are
  applied), so give `sync_groups` only to connectors whose groups you want the IdP to drive.
  Groups are this module's access groups (up to 500, up to 1000 members each; members must be
  visible directory users). A membership change starts a mover run for the people affected (not while
  their first joiner is still running).

### Setting up an identity provider (illustrative, not tested against any real one)

These are the usual fields; none of them has been tried against a real Okta, Entra ID or Google
Workspace tenant.

* **Okta**: add a SCIM 2.0 app with the *base URL* `https://scim.<domain>/scim/v2`, *unique identifier
  field* `userName`, authentication *HTTP Header* with `Bearer scim_...`, push groups on. Okta sends
  `application/scim+json` and `filter=userName eq "..."`. Okta wants to create users: this server answers
  `403`, so use it as a *read* source or push only groups; users come from the people directory.
* **Microsoft Entra ID**: *Enterprise application, Provisioning, Automatic*, tenant URL
  `https://scim.<domain>/scim/v2`, secret token `scim_...`. Entra uses `PATCH` with the `Operations`
  envelope and `filter=externalId eq` for matching; `externalId` is not stored here, so matching on
  `userName` is the supported path. Entra's required `active` replace is refused as `mutability`.
* **Google Workspace**: has no outbound SCIM client for arbitrary targets; use a connector or the
  `google-workspace` stub's future implementation. Nothing is promised.

## API summary

All under `/v1/provision`, bearer token with `provision.read` (list, plan), `provision.write` (start a
run, retry) or `provision.admin` (cancel, urgent, link account, SCIM tokens, audit). Full contract:
[`openapi.yaml`](../specs/028-identity-provision/contracts/openapi.yaml). Errors are RFC 9457 problems
that never include a downstream response, a token or personal data.

## Security model

* **Fail closed.** No directory answer, no approvals engine, an unreadable token, a sensitive step
  without a second person: nothing proceeds.
* **Bounded work.** Plans (200 steps), PATCH operations (20), filters (512 characters, 8 terms), bodies
  (64 KiB), scans (`max_scan`, 4 at once), steps per worker pass (25), connector calls (deadline), group
  members and groups, SCIM tokens (20), responses (1 MiB).
* **Audit before return.** A state change and its hash-chained audit entry commit in one transaction;
  `can-provision verify-audit` recomputes the chain. Entries hold the actor, the action, ids and counts:
  no names, emails, group names, tokens or downstream responses.
* **No personal data in events.** `provision.step.completed.v1` and `provision.failed.v1` carry run,
  person and connector ids and machine values only.
* **Idempotency everywhere.** Triggers (event ids, `Idempotency-Key`), runs (one live run per person
  and kind; a later leaver trigger may add steps to the live one), steps (keys passed to connectors), outbox events (the can-core `source_id`).
* **Separation of duties.** See approvals above; nobody flags their own termination.
* **No credentials in the database.** Connector secrets are environment only; the SCIM tokens are
  stored hashed.

## What is unverified and known gaps

* **No connector has talked to a real service.** `scim-client` and `webhook` are tested against
  `httptest` fakes only; their `Verified()` is false. `google-workspace`, `github` and `slack` are
  stubs: unverified and unimplemented (each would need an OAuth client or app, the admin API scopes, and
  its own suspend, group and delete calls).
* **The SCIM server has not been used by any real identity provider.** The field lists above are
  illustrative. RFC 7644 features not implemented: `PUT`, bulk, sort, `/.search`, `or`/`not`/`co`
  filters, `attributes`/`excludedAttributes`, user creation and deletion.
* **Cluster networking.** The default module-namespace `NetworkPolicy` (`deploy/templates/module-namespace.yaml`)
  allows a module DNS, can-core, Traefik and the databases; this module's manifest sets
  `runtime.internet_egress`, so it may also reach internet addresses (its connectors' hosts), never the node.
  can-core adds a policy pair to the `people` module's API
  ([specs/057](../specs/057-module-capability-wiring/spec.md)); `modules-k3d` reads a person through it. A
  connector inside another module namespace is still not reachable.
* **Secrets for the connectors.** The directory token is wired by can-core (above; the `people` module must be
  enabled). There is no supported way yet to provide connector credentials.
* **The kill switch needs `sso_subject` to be the can-core subject** (`user:...`). For urgent
  terminations the can-core revocation still waits for the people module to report the person
  `former` (can-core refuses before that), so it retries and, if the status is never set, dead-letters.
* **Time zones.** The provisioning module compares the last day in `workflows.timezone`; can-core
  compares the `effective_date` with the UTC date, so the kill switch can lag by up to a day where the
  zone is ahead of UTC (it answers 409 and the step retries). The two are not unified.
* **Re-hire.** The people module's `former` status is terminal, so a returning person is a new record
  with a new id and a new offboarding fact is not cleared by anything; nothing needs clearing.
* **Mover triggers.** The people module has no "department changed" event; movers start from SCIM
  group changes or the API, not from directory edits.
* **No UI.** Operators use the API; there is no portal or admin UI page.
* **Restart behaviour** (state in SQLite, `running` steps retried with the same key) is tested with a
  database file reopened in-process, not with a killed process.
* Memory: 14.0 to 14.2 MiB RSS idle and 18.7 to 19.0 MiB after 600 requests, static linux/amd64
  build, measured locally (target 20 MiB); not measured with live connectors or a large directory.

Not legal, security or HR advice.
