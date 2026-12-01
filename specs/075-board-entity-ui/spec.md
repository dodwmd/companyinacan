# 075: board and entity web UI

**Depends on**: board and entity (`specs/029`), the UI session kit (`specs/058`), module single sign-on
(`specs/036`), module routing (`specs/040`).
**Status**: unit, contract and session-conformance tested, with a headless Chrome test against an in-process
server. Not in the Compose stack, not run on a cluster, behind TLS, on a real phone or with a screen reader.

**Later**: [specs/077](../077-board-directory-link/spec.md) adds the directory link and the `entity.officer` and
`entity.director` permissions, which lifts the first two limits under "What the UI cannot do" below.

## Problem

`core/board` records companies, registers, filing deadlines, boards, meetings, resolutions and minutes, but only
through a JSON API. Nobody can do the day-to-day work without scripting, and a filing reminder has no page to
lead to.

## What it adds

A server-rendered web UI inside `can-board`: `html/template`, one embedded stylesheet, no JavaScript, the CSP of
the other module UIs, sessions from `core/uikit/session`. The `board` instance serves the board pages and the
`entity` instance the entity pages. The route table is [`contracts/ui-routes.md`](contracts/ui-routes.md); what
the pages cover and who can sign in are in [`docs/board.md`](../../docs/board.md#web-ui).

No new domain feature, table, migration or API route.

## Requirements

1. **One authorisation path.** Every page calls `Service` methods, which ask `policy.go`. `ui*.go` holds no
   authorisation and no SQL; a test checks the sources. `capabilities.go` only chooses what to show.
2. **Invisible stays 404.** What the policy hides is not named, listed or told apart from what does not exist.
3. **Reads are the API's reads.** Each is audited. Identifiers are read only when the person asks. A body or
   meeting page opens at most 30 resolutions to show their titles, each an audited read.
4. **Secret ballot.** A cast is answered in place, with no redirect, so no audited read follows it (the property
   `CastVote` keeps for the API).
5. **Step-up** before what cannot be undone (route table). The API requires none; this only narrows. Approval of
   minutes also carries a hash of the text shown and is refused if it changed.
6. **Sign-in.** A launch ticket from Apps, a can-core personal access token, or a token the configured
   introspection answers for. Service tokens never sign in. The JSON API's authentication is unchanged: it does
   not accept can-core personal access tokens.
7. **Narrowing only ever reduces access** (`canauth.go`). A role is recognised from permissions held, never from
   one being absent, and only if one of them is declared by that role alone: `board:director`, `board:secretary`,
   `entity:secretary`. No `admin`, no `audit-viewer`, no `officer`. No can-core credential names a directory person.
   A test checks every subset of the manifests' permissions.
8. **Off by default** (`ui.enabled`), routed only with `modules.<id>.expose.ui`, which also switches the pasted
   token sign-in off unless `token_login` is set.
9. **Registered**: both manifests declare `runtime.web_login` and `runtime.public_ui` (module 0.3.0, image
   `can-board` 0.3.0). The business overview's filing figures link to `/filings`.

## Change to the shared conformance suite

`conformance.Module.SoleRole` is for a UI where can-core can give one role only (`entity`): a demotion then ends the
session instead of leaving a lesser one.

`conformance.Module.StepUpStatus` lets a module answer a confirmed step-up with a redirect (default 200, as
before). A refused one must now be a 4xx or 5xx (a redirect no longer counts as a refusal).

## What the UI cannot do

- Through can-core: sign in as audit viewer, officer or entity director.
- On a stock `can` installation: vote, sign a written consent, approve minutes, attest a register entry. They
  need a directory person (or, for attestation, an officer or director sign-in), which can-core does not provide.
- Name people: they appear as directory person ids.
- Edit a company's name, jurisdiction, type, dates or identifiers, a body's rules, a meeting's details or an
  obligation: the API has no such operation.
- CSV exports, erasure, legal hold, the equity approval request: API only.

## Budgets

`can-board` goes from 12.90 to 15.65 MiB and its binary budget from 14 to 17
([`docs/measurements/footprint.md`](../../docs/measurements/footprint.md)). Memory budgets are unchanged.
