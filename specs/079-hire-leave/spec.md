# Feature Specification: hire and leave follow-through (first slice)

**Feature Branch**: `epic/E-hire-leave`
**Created**: 2026-12-01
**Status**: Built, experimental. Unit tested, and the real people service, can-core's event bus and the real
tracker are tested together in-process (`test/wiring`). Not run on k3d, in the compose stack, in a browser or on a
real server.
**Input**: SPEC.md section 3.7 (cross-module workflows "Hire" and "Leave", "Manager workflows on the event bus"),
section 4.3 (event catalogue); [012](../012-people-directory/spec.md), [028](../028-identity-provision/spec.md),
[065](../065-work-manager/spec.md).

## What was already there

| Step of SPEC's Hire and Leave flows | State before this slice |
|---|---|
| Accepted offer creates a pre-hire record and an onboarding checklist | Built. The hire action in `jobs` publishes `candidate.hired.v1`; `people` creates one placeholder person in `onboarding` with a checklist, for HR to complete (`core/people/hire.go`). There is no `offer.accepted.v1`: recording the hire is the human confirmation |
| Accounts for the new person | Built: `provisioning` reacts to `person.created.v1`, with its approvals |
| Access ends on the leaving date | Built: `provisioning` leaver, can-core's revocation of tokens and sessions |
| Offboarding checklist | Only if HR had made a template. **Closed here** |
| Open issues of a leaver reassigned or flagged | Not built. **Closed here** (flagged) |
| Equity vesting stops, exercise window starts | Not built here. [080](../080-equity-leavers/spec.md) lists leavers in `equity` for a person to confirm ([below](#not-built)) |

## User stories

1. **Nothing is forgotten.** As HR, when I move somebody to `offboarding` and the company has no offboarding
   template, a default checklist is there: handover, reassigning work, equity, equipment, final timesheets,
   expenses and leave, the final status change, and access.
2. **Open work.** As an administrator of the tracker, I see the unresolved issues still assigned to people who left
   and reassign them myself.

## Requirements

### Offboarding checklist (`people`)

- **FR-001** On entering `offboarding`, while the company has no template of kind `offboarding` of its own, the
  person gets the default checklist, in the same transaction. Its template (`tpl_default_offboarding`, stored with
  no `auto_status`, creation audited) is listed with the others. Once any other offboarding template exists,
  automatic or not, nobody new gets the default; a manual one therefore means no automatic checklist at all.
  Templates cannot be edited or deleted, which is why the default gives way by itself.
- **FR-002** Its tasks have no machine `action`: completing one starts no provisioning and changes nothing in any
  module. None is assigned to the leaver. Modules that are not installed make a task not applicable; HR ticks it.
- **FR-003** Titles carry no personal data. To change the checklist, HR creates the company's own template.
- **FR-003a** The default onboarding template of the hire hand-off gives way in the same manner: it is passed over
  once another automatic onboarding template exists.

### Open work of leavers (`work`)

- **FR-004** `work` subscribes to `person.offboarded.v1` and `person.erased.v1`, signed by can-core, and acts only
  on events whose source is `people`.
- **FR-005** An event changes no issue, membership, watcher or token. Reassigning is done by a person.
- **FR-006** Kept per leaver: the directory's opaque party id, `subject_ref` (the truncated hash of the linked
  account that the event carries), the hash by which an erasure in the tracker names that identifier, the effective
  date and the time received. No name and no account identifier. An event without `subject_ref` (no linked account),
  or about an account the tracker holds nothing of at that moment, records nothing.
- **FR-007** Redelivery, with the same or a new event id, changes nothing: the first record of a party stays, also
  after it was dismissed.
- **FR-008** The report (`GET /v1/reports/leavers`, page **Team > Left the company**) matches the hash against the
  assignees of unresolved issues in unarchived projects the caller may see. It needs `work.admin`: who left is not
  shown to every user of the tracker. At most 200 issues are named.
- **FR-009** An administrator whose token is not limited to projects may dismiss a person, for example when the
  account is now somebody else's. It cannot be undone, and is audited.
- **FR-010** `person.erased.v1` empties the record and blocks a later offboarding event for that party. Erasing an
  identifier in the tracker empties the records that hash it, also when that erasure is replayed on a restored
  database where the identifier is nowhere else. Records go with the issue retention period.
- **FR-011** Without can-core (or without `CAN_WEBHOOK_SECRET`) there is no event endpoint and no tab, and the
  report is empty. Without the `people` module nothing is delivered and the report is empty.
- **FR-012** The records are left out of the company export (`core/modbackup/exportspec.go`).

## Upgrade

work 0.5.0, migration `007_leavers.sql`. The new subscriptions make the upgrade wait for the operator's approval.
people 0.7.0 (image 0.5.0) carries the default checklist; its manifest widens nothing.

## Limits

- The match is exact: an issue is listed only when its assignee is the same string as the person's `sso_subject`
  in the directory (under can-core, `user:<name>`). An assignee typed as an email address or a nickname is not
  listed, so an empty list does not prove that nothing is assigned.
- People who left before the upgrade was approved are not listed: events are not replayed to a new subscriber.
- An account the tracker held nothing of when its owner left is not recorded, so an issue assigned to it afterwards
  is not listed.
- People already in `offboarding` when `people` is upgraded get no default checklist: it is made on entering the
  status. HR can add one with `POST /v1/people/{id}/checklists` once the template exists, or by hand.
- Calling an offboarding off leaves its checklist, with open tasks, on the record: checklists cannot be removed.
  Ignore it or tick it off. Offboarding the same person again does not make a second default checklist, so check the
  ticks of the old one.
- Flagging waits for `former`, which is when `person.offboarded.v1` is published; the checklist covers the time
  before that.
- A restore of an older `work` backup can bring back the record (opaque id, hash, date) of a person erased in the
  directory since that backup. The directory's erasure is not replayed into `work`.
- Nothing notifies the administrator; they open the page, or the checklist's task reminds HR to reassign.

## Not built

- **Equity** (not in this slice): vesting does not stop and the exercise window does not start by itself, and
  neither does [080](../080-equity-leavers/spec.md), added since: it lists a leaver's grants in `equity` for a
  person to confirm. The checklist asks HR to record the leaving date on each grant.
- Assets and equipment (no register at the time; since added by [083](../083-assets/spec.md), which lists what a
  leaver holds), final timesheet and expense automation in `finance`, reassigning support
  tickets and CRM deals, exporting a leaver's files, retention timers started by leaving.
- Starting a hire from a signed offer (`offer.accepted.v1`), onboarding tasks as tracker issues, payroll.
