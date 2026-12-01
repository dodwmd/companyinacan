# Feature Specification: equipment and asset register

**Feature Branch**: `epic/E-assets`
**Created**: 2026-12-01
**Status**: Built, experimental. Unit tested (service, API, web pages). Not run on k3d, in the compose stack, in a
browser or on a real server.
**Input**: SPEC.md section 5 (catalogue row "Assets & equipment": "Snipe-IT (verify licence/footprint; MariaDB) or
in-house ... Assigned to a person; returned at offboarding via the leave workflow") and section 9 (Phase 3b);
[012](../012-people-directory/spec.md), [079](../079-hire-leave/spec.md).

## Decisions

- **In-house, inside `people`.** SPEC.md allows in-house and asks for a small footprint. The register is about who
  in the directory holds what, and its leaver view needs the directory's status and checklists. No new service,
  container, database, credential or role. Snipe-IT (about 150 MB and a MariaDB) was not evaluated.
- **No `assets` capability or event.** Nothing consumes one yet.
- **Nothing is returned automatically.** Leaving, ticking a checklist task and erasing a person change no fact
  about where an item is; a person records returns.

## User stories

1. As HR, I record laptops, phones, licences and other items, assign them to people and record returns.
2. As an employee, I see what is recorded as mine.
3. As HR, I see what each leaver still holds beside their offboarding checklist.

## Requirements

- **FR-001** An item has a kind (`laptop`, `phone`, `tablet`, `monitor`, `licence`, `access`, `other`), a name, and
  optionally a tag (unique) and a serial number or reference. One record is one item; a licence seat is one item.
  It is not a secret store: licence keys and passwords do not belong in it.
- **FR-002** An item is available, assigned or retired. At most one assignment is open per item (a unique index).
  It can be assigned to a person who is onboarding, active, on leave or offboarding, not to a candidate, a former
  person or an erased record.
- **FR-003** History: each assignment records who, from when, until when, who entered it and how it ended
  (`returned` or `not_returned`). A closed assignment cannot be changed. Dates default to today, are never in the
  future and never before the item's latest entry.
- **FR-004** Return names the assignment it ends, so a stale page cannot end a newer one (409).
- **FR-005** Retiring is final. An assigned item is retired only when the caller names its open assignment as not
  coming back (lost, stolen, written off).
- **FR-006** Authorisation, in the one policy layer. Keeping the register (record, assign, return, retire, list,
  an item's history, the leaver view): `hr` or `admin`, active (not on leave or serving notice), and with
  `people.write` for a restricted token. A person's items: that person, `hr` and `admin`; **not their manager**.
  To anyone who does not keep the register, a single item answers 404.
- **FR-007** Leaver view: former people who still hold something, then people who are offboarding (also those
  holding nothing), each with the items held and the tasks of their offboarding checklists
  ([079](../079-hire-leave/spec.md)); and the items still assigned to people since erased. At most 200 of each,
  and the answer says when it is cut short. HR sees a person's items on their directory page too.
- **FR-008** Audit: every record, assignment, return and retirement is written to the hash-chained audit log in the
  same transaction, and refused attempts are recorded. Reading the register is not audited (class `standard`).
- **FR-009** Data class `people-assets` (standard, default 2 years after a person becomes former,
  `retention.people-assets`). Erasure and retention remove the person from their assignments; the item, the dates
  and the outcome stay. An assignment never recorded as ended stays open, held by nobody named, until somebody
  records the return or retires the item. Legal hold blocks both, as for the other classes. Erasing a person who
  entered records replaces their id there with `erased`.
- **FR-010** Company export: `assets` and `asset_assignments` are exported with every column
  (`core/modbackup/exportspec.go`). Backup and restore cover them as part of the people database; the erasure
  ledger replays the new class.
- **FR-011** API: [`people-api.yaml`](../012-people-directory/contracts/people-api.yaml) (`/v1/assets...`,
  `/v1/people/{id}/assets`). Web: **Equipment** ([routes](../026-people-ui/contracts/ui-routes.md)).

## Upgrade

people 0.9.0 (image 0.7.0), migration `010_assets.sql`. The new data class and the web UI path `/assets` make the
upgrade wait for the operator's approval ([releasing.md](../../docs/releasing.md#upgrade-note-equipment-register)).

## Limits

- The register knows only what is entered. "Nothing recorded" does not prove that a leaver holds nothing.
- Items cannot be edited or deleted. A mistake in a name or serial is corrected by retiring the item and recording
  it again (with a new tag: a retired item keeps its tag). A wrong assignment is corrected by recording a return;
  both stay in the history.
- No separation of duties: somebody in HR can record the return of their own item. It is audited.
- Names, tags and serials are free text. Do not put people's names in them: erasure does not search them.
- Retention also unlinks an item never returned, so after the period the register no longer says who had it. Use a
  legal hold to keep it.
- The web register lists at most 500 items and offers at most 500 people to assign to; the API pages through items.
- Names in the leaver view and the register are read from the directory one by one (fine for a small company).

## Not built

CSV import of items, editing, seat counts for licences, purchase, warranty and renewal dates and reminders, cost and
depreciation, attachments, requests and acknowledgement of receipt by the holder, events or webhooks, search,
business overview counts, blocking an offboarding or its checklist task while items are held, device management.
