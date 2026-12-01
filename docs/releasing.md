# Releasing

Runbook for cutting, checking, rolling back and (when needed) withdrawing a release. Spec:
[specs/024-release-security](../specs/024-release-security/spec.md). Everything here describes the pipeline as
written; **it has not yet run for real** (see "Status" at the end).

## What a release is

A git tag `vX.Y.Z` (or `vX.Y.Z-rc.N`) on `main`. The tag is the version of the release and of the binaries.
The module images have versions of their own, which the module charts pull:
[core/modimages/images.txt](../core/modimages/images.txt) is the one place they are set. The release pushes each
image under the release tag (`:vX.Y.Z`) and under its own version, which it never moves once published (and the release fails if the sources changed since); a
pre-release does not publish the plain versions. The
tag starts `.github/workflows/release.yml`, which, in order:

1. **verify**: strict semver check, tag is an ancestor of `main`, `make test` (lint, unit, contract, licences),
   `can licences --check` (so `THIRD_PARTY_LICENSES` is current and every wrapped-app licence is accepted), the
   script self-tests.
2. **build**: static binaries (`CGO_ENABLED=0`, `-trimpath`, linux amd64 and arm64; macOS and Windows are not
   built) for `can`, `can-core`, `can-static`, `can-forms`, `can-work`, `can-people`, `can-jobs`, `can-finance`,
   `can-equity`, `can-board`, `can-provision`, `can-files`. Built **twice**; the sha256 of every archive must match or the release stops. Then a CycloneDX
   SBOM per binary, `THIRD_PARTY_LICENSES`, `SHA256SUMS`, and release notes from the commit log.
3. **images-check**: builds the twelve container images (`deploy/*/Dockerfile`) with the base-image digests
   resolved right then by `scripts/resolve-base-digests.sh` (`docker buildx imagetools inspect`), without pushing.
4. **publish-images** and **publish-release** (only for a real release, only these two jobs hold write
   permissions, behind the `release` environment, which must have required reviewers: the publish jobs abort before any login or push if it does not): push to GHCR, sign each image by digest with keyless cosign,
   attach a build-provenance attestation to each image and to the archives/SBOMs, sign `SHA256SUMS`, and create
   the GitHub release with everything attached. That includes `release-images.json`, the digests of `can-core`,
   `can-static` and `can-forms` for `can up --release-manifest` (listed in `SHA256SUMS`), and the sha256 of the
   `can` archives for linux/amd64 and linux/arm64, from which `can up` installs `can` on the server. A dry run pushes nothing,
   so it writes none.

`can version` reports the tag, the short commit and the commit date (the build date is the commit time, which is
what makes the build reproducible).

## Before the first release (checklist)

- [ ] The **`release` environment exists** with required reviewers and deployments limited to `v*` tags
      (`scripts/gh-protect-main.sh --apply`, see [maintainers.md](maintainers.md)). Without it GitHub creates an
      unprotected environment on first use and the publish jobs refuse to run (`scripts/check-release-env.sh`).
- [ ] The **tag ruleset** `release-tags` is active: only admins can create, update or delete `v*` tags.
- [ ] Branch protection on `main` applied; the five required checks are green on `main`.
- [ ] Dependency graph, secret scanning and private vulnerability reporting enabled.
- [ ] A dry run of this workflow succeeded and its artifacts were inspected.
- [ ] After the first push of each image, make its GHCR package **public** (package settings > visibility). New
      packages are private; servers pull anonymously, and `can up` / `can apply` refuse a module whose image
      they cannot pull anonymously.

## Image versions

Before releasing, bump the version of **every image whose sources changed** since its version was published
(shared code under `core/` and linked dependencies count). The release **fails before pushing** otherwise:
`scripts/check-image-versions.sh` compares `scripts/image-source-digest.sh` (the linked files of this
repository, module versions, the go directive, the Dockerfile) with the digest recorded as a label on the
published image. Base images are not compared: a rebuild on a newer base does not need a new version, and does
not reach the module charts without one. In the pull request that changes the service:

```sh
scripts/set-image-version.sh can-work X.Y.Z    # the list, the charts and the workflows
```

and bump `version` in the module's `module.yaml`. can-core upgrades an installed module when its manifest, its
chart (the values file and its image tag included), its settings or what can-core puts around it changes
([`content.go`](../core/server/reconcile/content.go)). An image rebuilt under the same tag changes none of these and
does not restart the pods: a source change reaches a source-built installation for certain only with a new image
version. `test/contract/module_images_test.go` fails when a chart, a manifest or a workflow disagrees with the list,
not when a source change comes without a new version.

The upgrade notes below are in the order the changes were made. No release exists yet, so the first release's notes
need all of them, and an installation goes straight to the versions in each `module.yaml`: a version named in a note is
the one that introduced the change. [`can upgrade`](upgrading.md) approves none of the held module upgrades.

## Upgrade note: module internet access

Modules reach the internet only when their manifest sets `runtime.internet_egress` (`support`, `newsletter`,
`crm`, `status`, `provisioning`). Say so in the release notes of the first release that has this: a company's
**own modules** that connect outside the cluster must add the flag, and `wiki` can no longer download plugins.

## Upgrade note: module upgrades and the leads view

Say this in the release notes of the first release that has it:

- Modules are upgraded when their content changes. An upgrade that widens what a module may do waits for
  approval (`can apply --plan`, then `--approve <module>=<code>`, or the admin UI catalogue). The forms module
  0.2.0 is one: until it is approved there is no `leads.erase`.
- **The admin UI's leads page now works without setup, so everyone with `platform.view`, the auditor role
  included, can read the leads** (names, addresses, messages). Check who holds those roles.
- **A module waiting for approval gets no change at all**, exposure removal, secret rotation and mail relay
  opt-out included. To take something away at once, approve the upgrade or disable the module (offline).
- can-core uses the forms module's read and write token for it; users with `leads.erase` can erase from the UI.

## Upgrade note: reminders

Say this in the release notes of the first release that has it (what is announced:
[notifications.md](notifications.md#reminders)):

- The `finance`, `jobs`, `work`, `people` and `entity` modules **wait for approval**: they publish new events
  or gain notification recipients. **Nothing of the new reminders works for a module until it is approved**,
  and until then it gets no other change either. `board` is upgraded without asking.
- To approve: `can apply --plan` shows each waiting module, what it widens and its code; then
  `can apply --approve finance=<code>,jobs=<code>,work=<code>,people=<code>,entity=<code>` (name only the
  modules you run). Or use the admin UI's catalogue page. `can status` lists what still waits.
- A first install and a restore ask for nothing.
- Outside consumers of `contract.expiring.v1` or `entity.filing.due.v1` must accept the `{"count": n}` form.
- Time off requests pending at the upgrade do not tell their requester about the decision.
- After approval the first sweep announces what is already overdue or due, as one summary per kind when
  there are more than five. Contract renewal reminders raised before the upgrade are not raised again.

## Upgrade note: work 0.3.0

Say this in the release notes of the first release that has it:

- The `work` module **waits for approval**: it publishes a new event, `work.issue.priority_changed.v1`.
  Until approved it gets no other change either. `can apply --plan` shows the code,
  `can apply --approve work=<code>` approves; the admin UI's catalogue does the same. A first install
  and a restore ask for nothing.
- The tracker's database gains two tables and a column (migration 005). The date of each issue's current
  priority is filled from its history.

## Upgrade note: module settings and company facts

Say this in the release notes of the first release that has it (specs/064-module-settings,
[module-wiring.md](module-wiring.md#settings)):

- Settings in `company.yaml` that were ignored before now reach the installed modules, and the new optional
  `organisation` block supplies company facts. Modules with mapped values are upgraded once (every `finance` install
  gets `seller.name`).
- A previously ignored setting now takes effect. One that widens what the module does, exposes or destroys (for
  example `dry_run: false` or a shorter retention) makes the module upgrade **wait for approval**, and until then it
  gets no change at all.
- Unknown, invalid, not applied and secret-looking settings are warnings in `can validate`, `apply`, `up` and the
  admin UI: read them.
- A forms `notify_email` list with an invalid entry, or more than 10, is now not applied and warned about.
- `can restore` installs nothing wider than the backup recorded as installed; the next plan holds the difference.

## Upgrade note: equity 0.3.0

Say this in the release notes of the first release that has it (specs/068-equity-board-role):

- The `equity` module **waits for approval**: it gains the permission `equity.board`.
- **The release contains a privacy fix that the held upgrade holds back.** Until it is approved, a holder record
  relinked to another person still shows that person the grant and the previous holder's name, email and tax
  id, and lets them request and cancel exercises, before anybody confirmed the new link. Approve it promptly,
  or disable the module (offline).
- **Approving it activates the existing `equity:board` assignments**: everyone assigned that role becomes an
  equity board member, who can approve grants (directory identity mode), as every owner does. The held upgrade
  names them (`can apply --plan`, `can status`, the admin UI catalogue): read the names and remove whoever
  should not be on the board **before** approving.
- After approval, self service shows only records a second person confirmed (**Holder checks**).
- A personal access token carrying `equity.board` is only issued within 10 minutes of a sign-in or
  confirmation (admin UI and API).

## Upgrade note: website leads to support and newsletter

forms 0.4.0, support 0.3.0, newsletter 0.2.0 (specs/069-lead-adapters). Say this in the release notes:

- The `support` and `newsletter` upgrades **wait for approval**: they now receive lead events and personal data. While
  one is held, nothing else about that module is applied either.
- Apply the new `deploy/can-core` (`can up` does): can-core has a new optional mount for the Secret
  `can-system/can-newsletter-api`.
- Nothing is handed on until `company.yaml` names a form (`tickets_from_forms`, `subscribe_from_forms`). Adding a form
  on an installed module waits for approval as well. Leads that arrived before are not handed on later.
- Newsletter needs manual setup in Listmonk first: SMTP and root URL, a public double opt-in list, an API user limited
  to that list, and its token in the Secret ([modules/newsletter](../modules/newsletter/README.md#subscribe-website-leads)).
- To stop support intake write `tickets_from_forms: []`. Removing the line also removes the listener that erasures of
  earlier leads need.
- `forms` gains the consent checkbox field type and one database column.

## Upgrade note: approvals inbox

Say this in the release notes of the first release that has it (specs/070-approvals-inbox):

- `finance` and `people` **wait for approval** (they need different approvers, and `people` receives a new
  event). Until approved, the running release keeps deciding timesheets, expenses, purchase orders and
  time off in the module, and gets no other change. Upgrade can-core first (`can apply` does).
- After approval these are decided in the admin UI under **Approvals**. Give someone the
  `finance:approver` role before approving the upgrade, else the owners are asked. `finance.approve` in a
  token no longer approves them. HR no longer decides time off of someone whose manager has an account
  (use delegation, escalation or a `timeoff` policy).
- An `approvals:` policy already in `company.yaml` for `timesheet`, `expense`, `purchase-order` or
  `timeoff` takes effect now: check it can be staffed. `manager_of_requester` finds nobody for finance
  requests, so such a step needs a `fallback`.
- Records already waiting are sent to the inbox by themselves, at most 90 an hour for each module, and the
  approvers are notified of each. Draft purchase orders need **Request approval**.
- Integrations calling `/approve` or `/reject` get 409 while the engine has the record.
- A time off request in the inbox carries only its id: **the dates and type are seen in People**, through
  the request's "Open People" button. Give approvers a `people` role (`people:manager`, `people:hr`) and
  expose People's web UI before approving the upgrade, or they decide without seeing the dates.
- A manager without an account that can sign in is skipped when the request is made: HR or the owners
  decide. A manager disabled later keeps the request: withdraw it in the inbox (it returns to draft) and
  submit again.

## Upgrade note: 1:1 action items as work issues

people 0.6.0 and work 0.4.0 (specs/072-oneonone-action-issues). Say this in the release notes:

- The `people` upgrade **waits for approval**: its manifest now consumes `work`. This is so whether or not the
  company wants the feature. Until it is approved, nothing else of the new `people` version reaches the server.
- Apply the new `deploy/base` with the can-core upgrade: without the `people>work:8080` pair in the admission
  policy, `people` cannot be connected.
- The feature is off until `modules.work.settings.action_items_project` names a project.

## Upgrade note: supplier bills

specs/074-supplier-bills. Merged without a new version (finance and its image still said 0.4.0): finance 0.5.0 is the
first version that is sure to carry it. Say this in the release notes of the first release that has it:

- finance records supplier bills. **They are not posted to the journal**, neither on approval nor on payment:
  with the ledger on, enter them as manual journals ([accounting.md](accounting.md#supplier-bills-are-not-posted)).
- Bill approval is the approval type `bill`, default `finance:approver`, else the owners.
- Whoever recorded or edited a bill can neither approve it nor mark it paid. Marking paid needs
  `finance.write`, so give a second person that permission (for example the `finance` role beside `approver`).

## Upgrade note: provisioning offboarding

Say this in the release notes (behaviour: [provisioning.md](provisioning.md)):

- A `webhook` receiver must answer 2xx for `disable_account` and `remove_group` on a disabled or unknown account, and
  no longer gets `account.active` on `update_account`.
- A compensated joiner or mover run can no longer be retried. One retried before may read `succeeded` with the account
  still disabled: check those accounts.
- Nothing is given back automatically when an offboarding is called off.
- provisioning 0.2.1: a call-off now clears the urgent flag. Flag a later offboarding again if it is urgent.

## Upgrade note: equity 0.4.0

equity 0.4.0 (specs/076-equity-approvals). Say this in the release notes:

- The `equity` upgrade **waits for approval**: it receives `approval.decided.v1` and its approval chains changed.
- In directory identity mode grants and exercises appear in the approvals inbox. A grant still needs the board
  member's step in equity.
- Under the default policy `board` and `admin` can no longer approve exercises (`finance` or the owners do).

## Upgrade note: board and entity 0.4.0

Say this in the release notes of the first release that has it (specs/077-board-directory-link):

- Both modules also gain web pages (0.3.0, specs/075-board-entity-ui), off until `expose.ui`.
- Apply the new `deploy/base` first: the admission policy gains the pairs `board>people` and `entity>people`.
- The `board` and `entity` modules **both wait for approval**: each may now use the `directory` capability, and the
  `entity` `officer` and `director` roles each gain a permission. Whoever holds those roles can sign in to the entity
  web pages once it is applied (officers see every entity): check the assignments first. Platform owners hold every
  permission, so they gain the entity officer and director roles.
- Nobody can vote, approve or attest through can-core until `identity: directory` is set for the module and accounts
  are linked in `people`. Adding the connection to an installed module waits for approval too.
- A personal access token carrying `board.vote`, `board.approve` or `entity.attest` is only issued within 10 minutes
  of a sign-in or confirmation.

## Upgrade note: open work of people who left

work 0.5.0 and people 0.7.0 (specs/079-hire-leave). Say this in the release notes:

- The `work` upgrade **waits for approval**: its manifest now receives `person.offboarded.v1` and
  `person.erased.v1`. Until it is approved, nothing else of the new `work` version reaches the server.
- Only people who leave after the approval are listed.
- people 0.7.0 gives a leaver a default offboarding checklist where the company has no offboarding template.
  People already in `offboarding` at the upgrade get none.
- people 0.7.0 no longer adds its default onboarding checklist once the company has another automatic
  onboarding template.

## Upgrade note: the equity of people who leave

equity 0.5.0 (specs/080-equity-leavers). Say this in the release notes:

- The `equity` upgrade **waits for approval**: its manifest now receives `person.status_changed.v1`,
  `person.offboarded.v1` and `person.erased.v1`. Until it is approved, nothing else of the new `equity` version
  reaches the server.
- Nothing is terminated by itself. **Only changes after the approval are listed**: for people already
  offboarding or former, record the leaving date on their grants as before.

## Upgrade note: paid exercises

equity 0.6.0, migration `008_exercise_refund.sql` (specs/082-equity-paid-exercise). Say this in the release notes:

- Termination for cause, grant cancellation and amendment approval are now refused while an exercise is paid and
  not issued: issue the shares or record the refund first.
- Grants whose window ended with a paid exercise stayed `active` and stopped the expiry sweep. After the upgrade
  the sweep goes on; check Exercises with status *Payment recorded*.

## Upgrade note: finance 0.5.0, jobs 0.3.0, provisioning 0.2.0, files 0.2.0, forms 0.5.0

These versions deliver source changes that were merged without a new module or image version. For a release:

- `finance`: supplier bills and their follow-ups, the delegated self-approval check on invoices, export.
- `jobs`: the delegated self-approval check on requisitions, export.
- `provisioning`: the delegated self-approval check, no retry of a compensated run, the offboarding fixes
  ([above](#upgrade-note-provisioning-offboarding)), export.
- `files`: a web session is checked again every minute before a write, export.
- `forms`: export.
- The new version by itself asks for no approval. A module whose earlier upgrade still waits (for example `finance`
  from the approvals inbox) gets none of this until it is approved.
- Source-built installations: build and ship the new images (`make images`, then `can upgrade` or `can up`).

## Upgrade note: can-core tokens and external introspection

people 0.8.0 (image 0.6.0), equity 0.6.0, board 0.5.0 and entity 0.5.0. Say this in the release notes:

- These modules no longer send a token with can-core's `canpat_` prefix to a configured external introspection URL,
  from the API or the web UI. An endpoint of your own that issues tokens with that prefix stops working.
- The new version by itself asks for no approval. A module whose earlier upgrade still waits gets none of this until
  it is approved.

## Upgrade note: outbound webhooks

can-core (specs/081-outbound-webhooks). Say this in the release notes:

- **Rewrite the backup script before adding the first webhook.** `can upgrade` does not rewrite it: run `can up`
  with the `--backup-*` flags, or `can backup install --kit <kit file> --enable` on the server, with the new `can`.
  An older script copies the key that seals the webhook secrets into the backup. If it did, replace the sealing key on
  the Webhooks page, then make new secrets.
- A restore switches every webhook off.

## Upgrade note: equipment register

people 0.9.0, image `can-people` 0.7.0, migration `010_assets.sql` (specs/083-assets). Say this in the release notes:

- The `people` upgrade **waits for approval**: it keeps a new data class (`people-assets`) and adds the web UI path
  `/assets`. Until it is approved, nothing else of the new `people` version reaches the server.
- `hr` and `admin` keep the register; no new permission or role. Employees see their own items.
- The register starts empty: nothing is imported, and items given out before are entered by hand.

## Cutting a release

```sh
git checkout main && git pull --ff-only
make test                                  # must be green
scripts/bump-version.sh minor              # dry run: prints current and next version
scripts/bump-version.sh minor --tag        # creates the annotated tag LOCALLY (SIGN=1 for a signed tag)
scripts/release-notes.sh v0.2.0            # preview the notes
git push origin v0.2.0                     # THIS starts the release workflow
```

Before pushing, rehearse: **Actions > release > Run workflow** on `main` with `dry_run` left true. It does all
the building and checking and publishes nothing; download the `release-out` artifact and look. Check
`scripts/lint-dockerfiles.sh --release` is expected to fail on `main` (placeholders): the release workflow
does not need it to pass because it resolves the digests into build arguments instead of editing the files.

Pre-releases (`v0.2.0-rc.1`) go through the same pipeline, are marked as pre-releases and do not move `:latest`.

If the workflow fails before `publish-images`, nothing was published: fix `main`, delete the tag
(`git push --delete origin vX.Y.Z`, `git tag -d vX.Y.Z`) and tag the fixed commit. If it fails **after** some
images were pushed, do not re-tag: see rollback.

## Verifying a release

See [SECURITY.md](../SECURITY.md#verifying-a-release) for `cosign verify`, `cosign verify-blob`,
`gh attestation verify`, the SBOM and the reproducibility check.

## Rollback

Published tags, images and signatures are immutable by policy; a bad release is fixed forward.

- **Operators** upgrade with `can upgrade` ([upgrading.md](upgrading.md)). There is no automatic rollback:
  database migrations only go forward. Going back means restoring the snapshot `can upgrade` took, with the previous
  `can` and images (digests of every release are in its notes).
- **Maintainers**: cut `vX.Y.Z+1` from the last good commit (`git revert` on `main` or a fix) and mark the bad
  release in its GitHub release notes ("do not use, see vX.Y.Z+1"). Mark it as a pre-release or edit the notes;
  do not delete the tag or the images: people may already pin their digests and deleting breaks them silently.
  `:latest` is re-pointed by the next stable release automatically.
- A partial release (some images pushed, then a failure): fix the cause and cut the next patch version. Do not
  push the same tag again.

## Security advisory flow

1. Receive the report through private vulnerability reporting ([SECURITY.md](../SECURITY.md)); acknowledge within 7 days.
2. Open a **draft security advisory**; develop the fix in its private fork; request a CVE if warranted.
3. Merge the fix to `main` through the normal required checks (publicly, once the advisory is ready to publish).
4. Cut the patch release as above. `govulncheck` and CodeQL (security workflow) should be green for the fix.
5. Publish the advisory, naming affected and fixed versions; edit the affected releases' notes to point at the fix.
6. If a dependency was the cause, note the upstream advisory id. If a leaked credential was involved, rotate it
   first and release afterwards.

## Dependencies and pinned actions

Dependabot (`.github/dependabot.yml`) opens weekly, grouped pull requests for Go modules, GitHub Actions and
Dockerfiles. Actions are pinned by commit SHA with the tag in a comment; Dependabot updates both. When adding an
action by hand, resolve the tag to a commit (`gh api repos/<owner>/<repo>/commits/<tag> --jq .sha`), pin the SHA,
and write the tag in the comment: a contract test (`test/contract/workflows_test.go`) fails the build otherwise.
`go run ...@version` tools (golangci-lint, govulncheck) are pinned by version in `Makefile` / `security.yml`.

## Status: what has and has not been verified

Verified offline: the shell scripts (unit-style self-tests, shellcheck), a local `build-release.sh` and the reproducibility check
(run when there were 18 archives; there are 24 now), SBOM generation on a real binary, the YAML of the workflows and their
hygiene (contract tests). **Not verified, because no real release has been run:** GHCR push, cosign signing,
provenance attestation, the `gh release create` step, `docker buildx imagetools inspect` digest resolution and the
image builds on a runner, and whether CodeQL supports the Go version in `go.mod`. Treat the first release as a
rehearsal: run the dry run, then cut an `-rc.1` tag before the first stable one. arm64 container images are not built
yet (the images are linux/amd64; the arm64 binaries are in the archives).
