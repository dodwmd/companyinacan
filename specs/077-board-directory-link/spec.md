# 077: the directory link for board and entity

**Depends on**: board and entity (`specs/029`), their web UI (`specs/075`), holder identity (`specs/051`), module
wiring and capability connections (`specs/016`, `specs/057`), the equity board role (`specs/068`).
**Status**: unit and contract tested; the directory client against the real people API in process; the connection in a
fake cluster. Not run on a cluster or in the Compose stack, and no real sign-in has voted or attested.

## Problems

1. On a stock installation a can-core sign-in names no directory person, so nobody could vote, sign a written
   consent, approve minutes or attest a register entry.
2. `entity:officer` and `entity:director` carried identical permissions, so both were refused sign-in.
3. Minutes approval checked the shown text and then updated without conditioning on it.

## Requirements

- **FR-001 Opt-in.** `modules.board.settings.identity` and `modules.entity.settings.identity` are `none` (default) or
  `directory`. A mistyped value is an error. `directory` without `people` providing the directory is a validation
  error. Without it nothing is connected and nothing depends on `people`.
- **FR-002 The connection** is that of `specs/057`: two NetworkPolicies, the provider's address as `directory.url`,
  and `CAN_PEOPLE_LOOKUP_TOKEN` copied as `CAN_BOARD_DIRECTORY_TOKEN`. Grants `board` and `entity` to `people`; the
  admission policy lists the pairs; adding or leaving the connection on an installed module waits for approval.
- **FR-003 Identity.** With a directory the caller's person comes only from it: the record whose `sso_subject` equals
  the subject byte for byte, not erased. A claimed `person_id` that disagrees leaves the caller unlinked. Service
  tokens are no person. Answers are cached 15 seconds; the web step-up asks again.
- **FR-004 A linked caller** is needed for voting and signing, approving minutes, attesting, drafting minutes,
  drafting resolutions and recording register entries (403 `identity_required`).
- **FR-005 Fail closed.** When the directory cannot answer, those are refused (503 `directory_unavailable`) and no
  membership is known. What a role alone allows still works.
- **FR-006 Without a directory** a can-core credential may not attest: nothing could tell that the entry names the
  person attesting. An introspection token behaves as before.
- **FR-007 No account acts as two persons, nor a person through two accounts.** One account casts one vote on a
  resolution (`votes.voter_ref`; for secret ballots `receipt_staging.account`, deleted when voting closes). The
  persons who drafted or edited minutes and recorded a register entry (`register_entries.recorded_person`) cannot
  approve or attest them through another account.
- **FR-008 A body member** added with a directory configured must be a person in it who is not erased.
- **FR-009 Officer and director** are recognised by `entity.officer` and `entity.director`, each declared by that role
  alone, together with `entity.read`, `entity.attest` and `entity.sensitive-read`. Nothing is inferred from a missing
  permission. Manifest 0.4.0: the upgrade is held for approval.
- **FR-010 Tokens** carrying `board.vote`, `board.approve` or `entity.attest` are issued only after a recent sign-in.
  The web pages keep their step-up (`specs/075`).
- **FR-011 Minutes approval** updates only while the draft has the content hash that was shown (web) or read (API)
  and the same editors; otherwise 409.
- Granting `board.minutes` or `entity.write` to a role that holds the rest of the secretary's permissions makes it
  secretary (documented in `docs/board.md` and `docs/entity.md`).

## Upgrade

Migration 006 adds the two columns. Entries recorded and drafts edited before it carry no person, so for them
separation of duties compares accounts, as before. Staged secret ballots cast before it carry no account.

## Trust

The directory is trusted to say who an account is. Whoever can edit it, or holds a people credential that can write
`sso_subject`, can make an account anybody (`specs/051`, threat model 4); people refuses only self-linking. The
lookup token is shared by equity, board and entity, and so is its request limit at people. A person added to a body
by the secretary is a member on the secretary's word. An owner holds every role.

## Not built

- `board:officer`, `board:observer`, `board:employee` and the audit viewers still cannot sign in through can-core:
  none has a permission of its own.
- An `entity` director sees no entity on a can-core installation: access is through a body governing the entity, and
  the `entity` instance has its own database, with no board pages and no way for a can-core secretary to add members.
- Person ids entered elsewhere (invitees, attendance, register party references, subjects, assignees) are not checked
  against the directory, and names are not shown.
- The attention list still offers filing figures to the secretary only.
- Compose stack and k3d coverage.

## Success criteria

- `core/board/directory_test.go`: identity, fail closed, relinking, the shown text, can-core sign-ins through the web
  pages. `test/wiring/board_identity_test.go`: the real people API.
- `core/server/installer`, `core/server/reconcile`, `core/validate`, `core/server/pat`, `test/contract`.
