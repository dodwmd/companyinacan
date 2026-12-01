# Feature Specification: company policies with acknowledgement

**Feature Branch**: `epic/E-policies`
**Created**: 2026-12-01
**Status**: Built, experimental. Unit and contract tested in process. Not run on k3d, in the compose stack, in a
browser or on a real server.
**Input**: SPEC.md section 5 ("Policies & training": handbook acknowledgements, required training, reviews/OKRs;
"Acknowledgements tracked per person"), section 3.7 (retention, erasure, audit), section 10 (Phase 3b).

This is a tool, not legal or HR advice. Whether such a record proves anything is a question for the operator's
adviser.

## Where it lives

In `people`, not in a `policies` module of its own as SPEC.md section 5 sketches, and not in `files`:

- Who must acknowledge is a question about the directory (teams, departments, who is still staff), which `people`
  answers from its own tables. A separate module would need a copy of it or a call per person.
- Sign-in, the one policy layer, audit, retention, legal hold, erasure, export and the web UI are already there.
- A policy is a page of text. `files` stores uploaded files, needs a virus scanner to accept them and cannot show a
  document inside the strict CSP.
- No new service, container or database; the memory budget of `people` is unchanged (not re-measured).

Reviews and OKRs are already in `people`. Required training is not built.

## User stories

1. As HR, I publish a policy, say who must acknowledge it and how many days they have.
2. As an employee, I read what is asked of me and acknowledge it.
3. As HR, when the text changes I publish a new version and everyone it applies to is asked again.
4. As HR, I see who has and has not acknowledged, what is overdue, and the evidence for one version.

## Requirements

- **FR-001** A policy has numbered versions. A version is a title, a plain-text body (at most 60 000 bytes, line
  ends normalised to LF), an audience, a number of days to acknowledge (0 to 365, default 14) and its content hash:
  SHA-256 of the title, a newline and the body.
- **FR-002** A published version and its audience cannot be changed or deleted (database triggers). A change, of the
  text or of the audience, is a new version, and `base_version` stops two publications from overwriting each other.
- **FR-003** The audience is everyone, or named teams and departments. A department takes in the people recorded in it
  and the people of its teams. Staff are those `onboarding`, `active`, `leave` or `offboarding`.
- **FR-004** Who is asked follows the live directory, for the newest version only: a joiner is asked, with a due date
  counted from then; someone who moves out or leaves no longer is.
- **FR-005** A new version asks everyone again, whether or not they acknowledged an earlier one.
- **FR-006** Archiving a policy stops the asking. It cannot be undone; evidence stays.
- **FR-007** A person acknowledges only for themselves, only a version asked of them, and names the content hash of
  the text they were shown. A different hash, or a version replaced meanwhile, is refused. Repeating it returns the
  first record. Nobody, HR and service tokens included, can acknowledge for somebody else.
- **FR-008** The record is the person id, the version, the content hash, the due date and the time. It cannot be
  updated, and deleted only by an erasure or a retention purge (database triggers). Publication and acknowledgement
  are also entries of the hash-chained audit log with the content hash.
- **FR-009** HR and admin (`people.policies.admin`) publish, archive and see completion, overdue and evidence;
  reading the evidence is audited. Managers get no view of their team. Others see the text of what is asked of them or
  what they acknowledged; anything else is a 404.
- **FR-010** For the current version the completion view lists who is asked and who has acknowledged. For a replaced
  or archived version it lists the acknowledgements only.
- **FR-011** Reminders use can-core's notification rules: `policy.ack_requested.v1` when somebody is asked and
  `policy.ack_overdue.v1` once when the due date has passed, each to that person's account. The events carry ids and
  the account, no title or text. Somebody without an account is not told.
- **FR-012** Data class `people-policy-acks`, default 7 years after the person leaves, set with
  `retention.people-policy-acks` (`legal` keeps it from the retention sweep). A legal hold blocks erasure and the
  sweep. An erasure removes the person's acknowledgements, assignments and queued notices and records a tombstone
  for the restore ledger. Policy texts are company documents and are kept; the publisher's person id becomes
  `erased` with their directory record.
- **FR-013** The company export holds policies, versions, audiences, assignments and acknowledgements.

Routes: [people API](../012-people-directory/contracts/people-api.yaml) (`/v1/policies`, `/v1/policy-versions`),
[web UI](../026-people-ui/contracts/ui-routes.md) (`/policies`).

## Upgrade

people 0.9.0 (image 0.7.0), migration `011_policies.sql`. New permissions, events and notification rules: the upgrade
waits for the operator's approval. Migration number 010 is left to the asset register (spec 083); migrations only run
in rising order, so a database that has applied 011 never applies a 010 added later.

## Limits

- Erasure removes the acknowledgement records even though they are evidence. To keep them, keep a legal hold on the
  person, and do not erase. The audit log keeps its entries (person id, version, hash), as it does for everything.
- A database administrator can drop the triggers. The stored hashes and the audit chain make an edit detectable only
  if the editor did not rewrite them too ([docs/people.md](../../docs/people.md#audit)).
- A record shows that a signed-in account pressed the button, not that the text was read. There is no signature,
  recent sign-in check, IP address or reading time.
- Who was asked, and had not acknowledged, is not kept once a version is replaced or archived.
- Changing only the audience still asks everybody again.
- A person on leave is asked like anyone else, and becomes overdue.
- Someone who joins an audience is asked, and told, within the hour (sooner when a policy page is opened). A manager
  or team change that takes somebody out and back in gives a new due date and a new notice.
- Publishing to many people queues one event each; the outbox sends 20 every five seconds, ahead of later events.
  Notification e-mail counts against the `people` module's quota ([email.md](../../docs/email.md)).
- A restore of an older backup can repeat an overdue notice.
- Plain text only: no formatting, links or attachments.

## Not built

Required training and quizzes, policy templates, attachments, comments, delegating publication to somebody outside
HR, audiences by role, location or single person, scheduled re-acknowledgement (publish a new version instead), a
manager's team view, a download of the evidence report (use the API or `can export`).
