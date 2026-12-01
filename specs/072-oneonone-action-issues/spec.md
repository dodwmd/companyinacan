# Feature Specification: 1:1 action items become work issues

**Feature Branch**: `epic/E-1on1-actions`
**Created**: 2026-11-30
**Status**: Built, experimental. Unit and contract tested, and the two real services are tested against each other
in-process (`test/wiring`). Not run on k3d, in the compose stack or on a real server.
**Input**: SPEC.md section 3.7 ("action items that become `work` issues assigned to either party, then shown in the
next 1:1 as follow-ups") and section 5 (data classes); [012](../012-people-directory/spec.md),
[026](../026-people-ui/spec.md), [057](../057-module-capability-wiring/spec.md),
[056](../056-erasure-finance-work/spec.md).

## Goal

A manager or a report turns an action item of their 1:1 into an issue of the work tracker. The 1:1 shows how the
issue stands, unfinished actions come up in the next 1:1, and nothing else of the 1:1 reaches the tracker.

## User stories

1. **Make an issue.** As either participant, on the meeting page or through the API, I give an open action item a
   title, an assignee (manager or report), a due date and a priority (P1 to P3) and get a work issue.
2. **Follow it.** The 1:1 shows the issue's key, status, priority and due date as the tracker has them now.
3. **Carry over.** An action whose issue is not in a done status is listed under "Open from earlier meetings" of
   later meetings; a done one is not; a reopened one is again.
4. **Without the tracker.** Where `work` is not enabled or not connected, 1:1s behave as before.

## Requirements

### Who

- **FR-001** Only the two participants of the series, by the live reporting line, may make an issue
  (`1on1.write`; a restricted token needs `performance.write`). Anyone else, HR, administrators, service accounts
  and a replaced manager included, gets 404 before anything is said about the item or the tracker.

### What crosses (privacy)

- **FR-002** The create request holds exactly: a random reference, the title, the assignee's account
  (`sso_subject`), the due date and the priority. No notes, agenda, action item text, ids of meeting, series, item
  or people, and not the other participant. The shape is a closed Go type (`core/worklink`); the tracker refuses
  unknown fields.
- **FR-003** The title is written by the person for the tracker's readers. It is never copied or prefilled from
  the action item, and the form says that everyone who can see the tracker can read it.
- **FR-004** The issue is a `task` with no description, labels or parent. Its reporter is `can:people`, not a
  participant. Everyone with `work.read` over the project can read it, so it still shows that its assignee has this
  task and that it came from the people module.
- **FR-005** Back from the tracker come only key, status, status category, priority and due date: not the title,
  description, comments or assignee, which people with work access may change freely.
- **FR-006** Only issues made through this connection are ever looked up, by reference. A `work_issue_id` typed in
  by hand (specs/012) is shown as text and never queried, so a 1:1 cannot be used to read other issues.
- **FR-007** No event of the people module is added. The tracker's usual events (`work.issue.created.v1` and so on)
  carry the title and assignee as for any issue.

### Service-to-service

- **FR-008** The connection is a can-core grant as in specs/057 (`people` consumes `work`): two `can-wire-*`
  NetworkPolicies, the admission pair `people>work:8080`, `work.url` in the people configuration and a copied
  credential (`CAN_WORK_PEOPLE_TOKEN`, in people as `CAN_PEOPLE_WORK_TOKEN`).
- **FR-009** That credential works only on `POST /v1/action-items` and `POST /v1/action-items/status`
  ([contract](contracts/work-link.md)). Those routes accept no other credential, the administrator token included.
- **FR-010** The tracker decides where the issues go: `modules.work.settings.action_items_project`. Without it
  there is no connection. The caller cannot name a project.
- **FR-011** The connection is optional: it never blocks installing or upgrading `people`. A new connection of an
  installed module waits for approval (specs/057), and so does the first upgrade to a `people` manifest that
  consumes `work`.

### Idempotency and retries

- **FR-012** `people` stores the item's reference before the first call and uses it for every later one. `work`
  records reference to issue in the same transaction that makes the issue, with no expiry (not the 7-day
  `Idempotency-Key` store), so repeats, double submits, lost replies and either participant retrying give one
  issue. A repeat returns the existing issue whatever else it says.
- **FR-012a** The assignee and due date asked for are stored with the reference and applied to the item when an
  issue whose answer was lost is found; a retry asks the tracker about the reference before asking again. A link
  typed by hand over an unconfirmed request sets the reference aside, and clearing the link puts it back. A manager
  who is no longer the report's manager cannot be made the assignee.
- **FR-013** If the issue is later deleted (retention), the reference still exists and a retry answers `gone`
  rather than making it again.
- **FR-014** A request whose outcome is unknown shows as "not confirmed". The next page view finds the issue by
  reference if it was made. Nothing is retried in the background. A definite refusal (no project, project not
  available, invalid) is not "not confirmed": nothing is shown and the item can be closed by hand even while the
  tracker is unreachable.

### Status and carry-over

- **FR-015** Status is asked when a meeting is read, with a 3 s limit. Category `done` marks the action done, any
  other category open; this is written back, so the last known value holds while the tracker is away.
- **FR-016** While the tracker is connected and has the issue, done and open are not set by hand (409), and the
  link cannot be changed. When it is unreachable a change by hand gets 503. When the issue is gone or the tracker
  is not connected, it may be set by hand; a later answer from the tracker overrides it. When the issue is gone its
  stored key is not shown (after a restore of the tracker it may name another issue) and the link may be removed
  (`work_issue_id: ""`), after which a new issue can be asked for.
- **FR-016a** Each person may ask the tracker 30 times a minute about issues and 10 times to make one; past that the
  status shows as unavailable and a create is 409. The tracker counts reads and creates of this connection apart.

### Degrading

- **FR-017** Not connected: no create control, API create 409, linked items show their key and "not connected",
  everything else is unchanged. Unreachable: pages load, status says it cannot be shown. No project, archived or
  missing project, assignee without a linked account: 409 with the reason, nothing made.

### Erasure and retention

- **FR-018** Erasing a person in `people` deletes their 1:1 series, items and references. The issues stay: they are
  work records, and `people` does not reach into the tracker to delete them.
- **FR-019** Erasing a person in `work` replaces them as assignee and watcher like on any issue. Titles are not
  changed, as for all texts (specs/056). The table of references holds no personal data. `can:people` cannot be
  erased or taken by a token.

## Data

| Where | Change | Class |
|---|---|---|
| `people` `action_items.work_ref` (migration 008) | random reference, empty until a create is asked for | `performance-oneonone` |
| `people` migration 009: `held_ref`, `work_refused`, `asked_assignee`, `asked_due` | state of the request; `asked_assignee` is a person id | `performance-oneonone` |
| `work` `action_links` (migration 006): `ref`, `issue_id`, `created_at` | new table; no personal data | `work-issue` (it is kept after the issue is deleted) |

## Threat model

- **A compromised `people`** can make any number of tasks in the configured project with any title, assignee,
  due date and P1 to P3 (rate limited per minute), and read the state of the issues it made. It cannot read or
  change other issues. It already holds everything in the 1:1s.
- **A compromised `work`** learns the titles, assignees and times of issues made from 1:1s, and can answer any
  status. It gets no way into `people`.
- **A participant** can write private things into the title. The form warns; nothing checks.
- **A participant without work access** can create an issue and see its status through the 1:1.
- The credential is not rotatable through `secrets rotate`, does not expire and crosses the pod network over plain
  HTTP, as the other copied tokens (specs/057).

## Not built

- Turning an existing issue into the action's tracked issue (typed links stay untracked), unlinking an issue the
  tracker still has, or editing the issue from the 1:1.
- Choosing a project, type or labels; P0.
- Push updates: nothing subscribes to `work.issue.transitioned.v1`; status is read on demand. The home page and
  meeting lists show no issue status.
- Carry-over across series (after a manager change the new series starts empty, as before).
- Compose stack wiring, a k3d or browser test, a standalone (non can-core) setup guide.
- A check that warns when `action_items_project` is set while `people` or `work` is disabled.
