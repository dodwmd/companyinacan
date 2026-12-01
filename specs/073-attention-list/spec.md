# Feature specification: the "needs attention" list (SPEC §6.3)

**Depends on**: business overview (`specs/053`), approvals and notifications (`specs/015`), module management
(`specs/017`), outbound email (`specs/039`).
**Status**: built; unit tests against fakes. Not run on a cluster or in a browser.

## Problem

SPEC §6.3 asks for one list of things needing attention. The overview (`specs/053`) had a "needs attention" table
with approvals, some module figures and the last database dump. It showed figures to people who could read but not
change the records, left out most of what can-core itself knows, and a source that failed was only mentioned in a
note under the table.

## What changes

The table at the top of `GET /overview` (where sign-in lands). No new route, page, table, migration, process or
stored state: it is computed on each page load.

### Rules

1. **Only what the person can act on.** Seeing is not enough. The sections below the table are unchanged and still
   show each person every figure they may see.
2. **Every item links to where it is resolved.** Module items open the module's page through the Apps launcher.
   Where there is no web page the row says so.
3. **Unknown is never all clear.** A source that errors, hangs or panics is a row of the table, badged "unknown".
   "Nothing needs your attention" is shown only when nothing is unknown or missing. So is a module answer that is
   incomplete: no `figures`, a figure without a `count` (both spoil the answer), or an item missing for someone the
   module always sends it to (`leads.read` for leads, `files.admin` for retention, otherwise whoever can act). An
   empty list is a complete answer for a person who is owed no item. Where the apps cannot be listed, a row says its
   link is unavailable, not that there is no web page.
4. **Bounded.** Each source can-core reads itself has 2 seconds; the module figures have 3 (each module already has
   2). At most 8 reads of one platform source are in flight, so a read that ignores its limit (a dead volume) holds a
   slot, not a growing pile of goroutines. Nothing runs between page loads.

### Items

"Operator" below means `platform.view` and `platform.operate`.

| Item | Source | Who gets it | Resolved at |
|---|---|---|---|
| Approvals waiting for you | the approval engine (`Waiting`) | whoever can decide them now | `/approvals` |
| New leads | forms summary | operator who has `leads.read` | `/leads?status=new` |
| Overdue invoices; contracts awaiting signature or ending within 60 days | finance summary | `finance.write` or `finance.admin` | finance |
| Overdue P0 and P1 issues | work summary | `work.write` or `work.admin` | work |
| New applications | jobs summary | `jobs.read`, `ats.read`, `ats.write` and `ats.interview` (hiring manager and above) | jobs |
| Interviews awaiting your scorecard | jobs summary | `ats.interview` | jobs |
| Grants waiting for approval | equity summary | the board role's permissions (with `equity.board`), unless equity says the person cannot approve (no directory person) | equity |
| Files whose retention ends within 30 days | files summary | `files.write` or `files.admin`, among those files reports it to (administrators and space managers) | files |
| Filings overdue or due within 30 days | entity summary | `entity.read` and `entity.write` (the secretary) | `/filings` of the entity web UI ([specs/075](../075-board-entity-ui/spec.md)); "no web page" while it is not routed |
| Last database dump failed, older than 36 hours, never run, skipped a module, had warnings, or dumps not configured | `LAST-RUN` | operator | `/status` |
| Upgrade held for approval, one item per module | module records | operator | `/catalogue` |
| Module failed, its last upgrade failed (the previous release still runs), or not ready where a readiness probe exists | module records | operator | `/catalogue/{id}` |
| Last reconcile failed (also before the apply: company store unreadable, company.yaml invalid), or none for an hour; unknown while no run has been recorded and there is a company.yaml (also during a first apply) | `reconcile_status` | operator | `/status` |
| can-core's data volume at least 85% full | `statfs` | operator | `/status` |
| Certificate failed or expiring within 14 days | an ingress reader, **which does not exist yet** | operator | `/status` |
| Event deliveries given up | `deliveries` | operator | `/events/{id}` of the newest |
| Emails given up that can still be sent again; emails waiting while the relay cannot be used | `email_outbox` | `notifications.admin` and `platform.operate` | `/email?status=dead` (every one, 100 to a page); waiting: `/email` |

Without module management (no installer), failed modules are still listed from the records (`/modules/{id}`);
upgrades, reconcile, disk and dumps are not, and the page says so.

### Unreachable sources

- A module that cannot be asked is unknown to a person who could act on one of its items. Someone who can only read
  it sees the section as unavailable and the "may be incomplete" note, without a row. A module with no attention
  items (people) adds no row.
- A failed (not running) module is not asked, and its roles no longer exist, so who had a right in it cannot be
  told. Everyone is told only that the list may be incomplete; operators also get the "module failed" item.
- When the person's rights cannot be read, no platform item is shown and "Platform status" is unknown.

## Not covered

Operators are told these on the page ("Not checked by this list"):

- the off-site copy of the backups (checked on the server with `can status`);
- anything inside the wrapped applications, including open support tickets and Uptime Kuma alerts;
- domain registration expiry;
- TLS certificate expiry: the code handles an ingress reader, but production has none;
- pod health: production has no readiness probe, so only the recorded state and whether a module answers for its
  figures.

Also not covered: update-available badges and a restore button (SPEC §6.3); failures of erasure collection,
webhook channels and Web Push; approvals that a module decides itself (leave, timesheets, expenses and
purchase orders are engine approvals since `specs/070`, and equity grants and exercises in directory mode since
`specs/076`, and counted here); expiring
personal access tokens; email or push digests of this list. An operator with no right in a module is not told that
its summary does not answer.

Dead emails whose content has been blanked cannot be sent again and are not listed.

A module record does not say which change failed, so a failed module is worded "its last change did not complete"
(install, upgrade or disable).

`summary.v1` gains an optional `actionable` per figure; `false` keeps it out of the list. equity sends it for grants
when the person signed in through can-core could not approve them. With the people directory unreachable it cannot
tell, and the grants stay listed for the board; equity waits 300 ms for it.

A failed upgrade is put on the module record whichever step failed, since the held retry that follows records a
successful run. The next successful upgrade, a revert of company.yaml included, clears it.

## Security

- Platform items are derived after the permission check, not filtered afterwards; module items use the permissions
  RBAC says the person holds now, on top of the module's own filtering of the figures.
- Items carry counts, module ids, certificate host names and times. No payload, address, subject or error text is
  shown, so loading the page is not audited (as in `specs/053`).
- Same CSP and headers as the rest of the UI; no script.

## Tests

`core/server/adminui/attention_test.go`: who gets which item (operator, auditor, approver, person without roles,
`notifications.admin` without `platform.operate`, reader and writer of a module); failing, hanging and panicking
sources; incomplete answers; failed link lookups; the pages of given-up mail; unreadable rights; a failed module; the
permissions named are real manifest permissions. `core/jobs` and `core/equity` summary tests check that who is asked
to act matches what the module lets them do.
