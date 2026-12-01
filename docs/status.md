# What works today, what is experimental, what is unverified

As of 2026-12-01. Derived from the code, the module manifests and charts, and the CI workflows, not from other
documents. **No part of this project has run on a real server, no release has been published, and no real phone or
https site has been tried in a browser.** Do not put real company data in it yet.

## In short

| If you want to | Today |
|---|---|
| Try it on your own computer | Works: the Docker Compose stack ([getting-started.md](getting-started.md)). Insecure on purpose |
| Put a company website and a contact form on a server | Built (`make up`) and exercised on a local test cluster; never run on a real server or provider account. The site's `contact` section links to the form's own page ([site-contact.md](site-contact.md)) |
| Run the business modules (tracker, people, finance, ...) on a server | Unverified. No image is published; from a source checkout `make images` builds them all and `make up` ships what `company.yaml` enables. Installed on throwaway test clusters ([table](#modules)), never on a real server |
| Upgrade an installed company | Built (`can upgrade`), never run between two different versions or on a real server. No automatic rollback ([upgrading.md](upgrading.md)) |
| Rely on backups | No. Backup and restore have passed on a local test cluster only, never against a real server or bucket |

## Modules

Columns:

- **Installs**: can-core installs it on Kubernetes and it becomes Ready, in a CI workflow, on a throwaway k3d
  cluster with images the workflow built or pulled. Ready does not mean the module was used there.
- **Web UI**: its own pages. "Browser" means the headless Chrome suite opens it on the compose stack.
- **Backup / restore**: what has been exercised on k3d. "Unit" means Go tests only.
- **Erasure survives restore**: whether an erasure made in the module is recorded by itself and re-applied by
  `can restore`. "CI" means a restore on k3d showed it; "unit" means collection and replay are built, and only
  Go tests show the replay (CI reads the feed on k3d).

| Module | Marker | Installs | Web UI | Backup | Restore | Erasure survives restore |
|---|---|---|---|---|---|---|
| site | - | CI (published by `make up`) | the public site; browser | rebuilt from your company repository, not backed up | same | no personal data |
| can-core | - | CI | admin UI; browser | CI | CI | its own copies are cleared at restore (unit) |
| `forms` | ready | CI | a hosted form page (browser). The admin Leads page reads the forms token from the cluster on an install (unit tests with a fake cluster API only); in compose it has no credential | CI | CI | CI |
| `work` | experimental | CI | yes; browser | CI | CI | CI (a person's identifier; texts and the audit log are kept) |
| `people` | experimental | CI | yes; browser | CI (restore test) | CI | CI |
| `files` | experimental | CI; **uploads are refused by default** (no virus scanner ships and a cluster has no supported way to add one; `scanner_required: false` accepts unscanned files, after approval on an installed module; not run on a cluster) | yes; browser | CI | CI (into a fresh instance, not through `can restore`) | unit |
| `finance` | experimental | CI | yes; browser, with contract signing | CI (restore test) | CI | CI (a customer or vendor; what legal retention keeps stays) |
| `jobs` | experimental | CI; resume uploads are refused by default (same scanner requirement and setting) | yes; browser, with a careers application | unit | unit | unit |
| `provisioning` | experimental | CI; reads `people` on k3d. **Cannot yet do its job**: connector credentials cannot be supplied | none | unit | unit | **no** |
| `equity` | experimental | CI | yes; browser (off by default; grant approval needs `equity:board` and directory mode) | unit | unit | unit |
| `board` | experimental | CI | yes, off by default; **in-process tests only**; can-core secretaries and directors sign in; voting and minutes approval need `identity: directory` (off by default, never run on a cluster) | unit | unit | unit |
| `entity` | experimental | CI (its own instance and database) | yes, off by default; **in-process tests only**; can-core secretaries, officers and directors sign in; attesting needs `identity: directory`; a director sees no entity on a stock install | unit | unit | unit |
| `analytics` (GoatCounter) | experimental | CI | upstream | CI | CI (can-core's restore operations, not through restic) | **no** |
| `newsletter` (Listmonk) | experimental | CI | upstream | CI | CI (same) | **no** |
| `support` (FreeScout, third-party image) | experimental | CI; mailbox and mail from company.yaml, against an in-memory mail server | upstream | CI | CI (same) | **no** |
| `wiki` (DokuWiki) | experimental | **never started** (image digests are placeholders) | upstream | **blocks all backups** while enabled without the `can-hooks` image | never run | **no** |
| `status` (Uptime Kuma) | experimental | **never started** (same) | upstream | **blocks all backups** while enabled without the `can-hooks` image | never run | **no** |
| `crm` (EspoCRM) | not-deployable | refused by `can validate` and can-core | upstream | **blocks all backups** if recorded and enabled | never run | **no** |

Limits of the erasure column ([backup-restore.md](backup-restore.md#erasure-tombstone-ledger) has all of them):

- The ledger reaches the backup bucket only through the `can` binary at `/usr/local/bin/can` on the server.
  `can up` installs it; that has been run against fakes and a k3d node, not a real server over SSH.
- An erasure made in about the last quarter hour before a server is lost may be missing.
- `finance` erases customers and vendors only, not what it holds about staff (timesheets, expenses). `work`
  replaces the identifier a person appears under, not mentions in texts
  ([specs/056](../specs/056-erasure-finance-work/spec.md)).
- Where a module is marked **no**, what was erased there comes back with a restore of an older backup. Erase it
  again afterwards, by hand.

**No row is verified on a real server.** The images the in-house charts name in `ghcr.io/dodwmd/` do not exist until
a release. From a source checkout, `make images` builds every in-house image and `can-hooks`, and `make up` ships the
ones `company.yaml` enables over SSH ([make-up.md](make-up.md#getting-the-images)).

The Docker Compose stack runs site, forms, can-core, `work`, `people`, `jobs`, `finance`, `equity` and `files`. It
does not install anything: Compose starts the containers. `board`, `entity`, `provisioning` and the wrapped
applications are not in it.

## Platform features

| Feature | Evidence | Not verified |
|---|---|---|
| Timesheet, expense, purchase order and time off approvals in the approvals inbox ([specs/070](../specs/070-approvals-inbox/spec.md)) | unit tests against a fake can-core; the compose end-to-end suite | a cluster, the upgrade of an installed system. Review releases, board resolutions, manual journals and voiding are not routed |
| Option grant and exercise approvals in the approvals inbox (`equity`, directory mode; a grant keeps its board step and recent sign-in in equity) ([specs/076](../specs/076-equity-approvals/spec.md)) | unit tests against a fake can-core; one grant through the real approval engine in `test/wiring` | the compose and browser suites, a cluster. Rejection in the inbox is confirmed in equity. Under the default policy `board` and `admin` no longer approve exercises |
| The equity of people who leave (`equity`): their grants with what would vest and lapse and a proposed exercise deadline, for `hr` or `admin` to confirm one by one; no event changes a grant; the upgrade waits for approval ([specs/080](../specs/080-equity-leavers/spec.md)) | unit tests; the real people service, event bus and equity manifest together in `test/wiring` | the compose and browser suites, a cluster. A recorded termination cannot be corrected in place (cancel and re-grant) |
| Equipment register in `people` ([specs/083](../specs/083-assets/spec.md)): record laptops, phones, licences and other items, assign and return, history, my own items, what leavers still hold beside the offboarding checklist, erasure and export; the upgrade waits for approval | unit tests of the service, API and web pages | k3d, the compose and browser suites, a cluster. Items cannot be edited, there is no import, and nothing is returned automatically |
| Supplier bills (accounts payable) in `finance`: record, purchase order match, duplicate refusal, approval, mark paid, due and overdue ([specs/074](../specs/074-supplier-bills/spec.md)) | unit tests, approval against a fake can-core | the real approval engine end to end, the compose and browser suites, a cluster. Attachments are metadata only; bills are not posted to the ledger; no payments are made |
| Outbound webhooks: the owner subscribes an outside https address to a fixed list of events and fields; signed, retried, switched off after repeated failure ([specs/081](../specs/081-outbound-webhooks/spec.md)) | unit tests with fake receivers on the loopback interface, including the refusal of private addresses at connect time | any real receiver, the compose and browser suites, a cluster (egress NetworkPolicy). The sealing key of the secrets is not backed up, and a restore switches every webhook off. A backup script installed by an older `can` copies the key until `can up` (with the backup flags) or `can backup install` rewrites it; if a backup ran meanwhile with a webhook present, replace the sealing key on the Webhooks page and make new secrets |
| Admin login (password and TOTP), audit log, approvals, personal access tokens, Apps sign-in, business overview, forms notification email | compose end-to-end suite (`test/e2e`) and, for most, the browser suite; unit tests | real TokenReview in those suites (k3d tests use real tokens) |
| "Needs attention" list on the overview ([specs/073](../specs/073-attention-list/spec.md)) | unit tests with fakes, including failing and hanging sources; the compose suite only loads the page | a cluster, a browser. It does **not** check certificate or domain expiry, pod health, the off-site backup copy, open tickets or anything else inside the wrapped apps |
| Board and entity web pages ([specs/075](../specs/075-board-entity-ui/spec.md)) | unit tests that submit the rendered forms as a browser would, the shared session conformance suite, and a headless Chrome test against an in-process server in the advisory browser job | the compose stack (not wired), a cluster, `expose.ui` routing, launch from a real admin UI, voting by a can-core sign-in against a real can-core and people |
| Board and entity directory link ([specs/077](../specs/077-board-directory-link/spec.md)) | unit tests with a fake directory and fake can-core; the directory client against the real people API in process; connection, config and Secrets in a fake cluster; opt-in, validation and token rules | a cluster (NetworkPolicies, admission policy), the compose stack, a real sign-in followed by a vote or attestation |
| Web pages in a browser | `test/browser`: headless Chrome, desktop and 360 px phone size, with basic accessibility checks | https cookies, separate host names, Firefox, WebKit, screen readers, keyboard-only use, a real phone ([spec](../specs/054-browser-e2e/spec.md)) |
| Website editor (preview, publish, rollback, `can pull`) | unit tests against a fake Kubernetes API; admission policies by dry run on k3d; compose end-to-end and browser suites | publishing from can-core to a site pod on a cluster ([site-editor.md](site-editor.md)) |
| Users and roles, onboarding wizard, module catalogue | unit tests; the catalogue in compose records state only | enabling a module from the admin UI on a cluster |
| OIDC single sign-on, Web Push, SCIM, CSV import, accounting | unit tests against fakes | any real identity provider, push service, SCIM client or accounting system |
| `can export`: company data in open formats, from the CLI and the admin UI ([export.md](export.md)) | unit tests; k3d: forms, work and files (`module-backup`), analytics, support and newsletter (`wrapped-backup`) | a real server or ssh; the other in-house modules' export Jobs on a cluster; large data. **wiki, status and crm are not exported** (the manifest says `complete: false`); there is no import of an export |
| Website leads to the support inbox and the newsletter ([specs/069](../specs/069-lead-adapters/spec.md)) | `lead-adapters` on k3d with the pinned FreeScout and Listmonk images and an in-memory mail server | a real mail provider, an upgrade of a real installation, volume |
| 1:1 action items as work issues | unit tests, and the real `people` and `work` services against each other in-process; the connection against a fake Kubernetes API ([specs/072](../specs/072-oneonone-action-issues/spec.md)) | any cluster (the NetworkPolicies and admission pair), the compose stack (not wired), a browser |
| Hire and leave follow-through ([specs/079](../specs/079-hire-leave/spec.md)): a default offboarding checklist in `people`, and the tracker's list of open issues of people who left | unit tests, and the real `people` service, event bus and tracker together in-process | k3d, the compose stack, a browser. **Equity vesting does not stop by itself** (equity lists leavers for a person to confirm, [specs/080](../specs/080-equity-leavers/spec.md)); equipment is listed for a person to act on ([specs/083](../specs/083-assets/spec.md)); final timesheets and expenses are checklist tasks only. The list matches an assignee only when it is the person's `sso_subject` exactly |
| Contracts signed by emailed link | unit tests; signed in a browser through the compose SMTP sink | a real relay, legal review |
| Outbound email | fake relays and the compose sink | a real relay, deliverability |
| Support inbox mail (`company.yaml`) | `support-mail` on k3d: a message in an in-memory IMAP server becomes a ticket, a reply reaches its SMTP side ([specs/059](../specs/059-support-mailbox/spec.md)) | a real mail provider or relay (the job shows an untrusted relay certificate refused), STARTTLS fetch |
| `can upgrade`: checks, verified backup, platform replaced by the running `can`'s version, no rollback ([upgrading.md](upgrading.md)) | unit tests with fake SSH and kubectl; the in-cluster steps on k3d in `make-up-e2e`, with the images already installed | **an upgrade between two different versions** (no release exists), any real server, the backup steps over SSH, recovery by restoring after a failed upgrade, k3s upgrades (not built) |
| `make up` phases, backup script, `can verify --server` | `make-up-e2e` on k3d with a fake host and a local restic repository | creating a server, cloud-init, k3s install on a fresh OS, ACME certificates, the five-minute target, `can verify` against a real server |
| Hetzner, DigitalOcean, Cloudflare DNS | fake HTTP APIs | any real account |
| The whole journey with the `can` binary: `make up`, form and mail, modules, backup, destroy, restore | `acceptance`: a CI runner VM as the server over ssh, with stand-ins for certificate, DNS, relay and bucket ([measurements](measurements/acceptance.md)) | a fresh cloud server, ACME, real DNS and mail, a restore onto a second machine, 2 GB |
| Restore onto a new cluster | `restore-e2e` (forms, work, people, finance, with erasures) | a real server or bucket, systemd, restore time, large data |
| Module routing, TLS redirect, edge rate limits | `module-routing` on k3d with Traefik's self-signed certificate | real DNS and certificates, client addresses through ServiceLB |
| Pod-to-node isolation | `node-isolation`: network namespaces, a runner's systemd, k3d | `ufw` on a real server, a reboot, a cloud metadata service |
| Release pipeline | shell self-tests, local reproducible build | it has never run |
| Memory footprint | [measurements](measurements/footprint.md) | a 2 GB or 4 GB server, the full starter bundle together |
| Android | installable web app (PWA) only | any phone |

[real-server-verification.md](real-server-verification.md) is the ordered runbook for closing the real-server
gaps, with `can verify --server` for the automatic checks.

## What CI proves, and when it runs

| Workflow | Runs on | If it fails |
|---|---|---|
| `ci` (`lint`, `unit`, `contract`, `licences`, `dco`) | every pull request and `main` | red; intended to be required, but `main` has no branch protection yet |
| `security` | pull requests, `main`, weekly | red (not required); `dependency-review` is informational |
| `modules-k3d`, `module-backup`, `restore-e2e`, `wrapped-backup`, `node-isolation`, `make-up-e2e`, `support-mail`, `lead-adapters` | pull requests touching their paths, on demand. **Not scheduled** | red (not required) |
| `dev-cluster`, `module-routing`, `wrapped-modules` | pull requests touching their paths, on demand. **Not scheduled** | job marked `continue-on-error`: the run can look green while the job failed |
| `acceptance` | pull requests touching its paths, on demand, weekly | red (not required) |
| `e2e` (jobs `e2e` and `browser-e2e`) | pull requests touching their paths, on demand, nightly | same `continue-on-error` caveat |
| `footprint`, `footprint-budgets` | pull requests touching their paths, on demand. Not scheduled | same `continue-on-error` caveat |
| `flaky-hunt` | nightly and on demand, never on pull requests | red (not required): the unit suite repeated under load to find unreliable tests |

Apart from `ci`, `security`, `acceptance`, `e2e` and `flaky-hunt`, nothing runs again after a merge, on `main` or on
a timer. So "CI" above means a run on a pull request passed, not that `main` is re-checked. The latest checked: the
jobs of PRs 113 and 117 on 2026-12-01 passed, apart from the informational `dependency-review` and `release-check`;
neither pull request ran `support-mail` or `wrapped-modules`. The `integration` job belongs to `dev-cluster` and is
not one of the `ci` checks.

## Known defects an operator would hit

- **Enabling a module in the admin UI does not check that its image is there** (`can up` and `can apply` do). The
  install then fails; a first install that failed is reported by the backup and does not stop it.
- The release workflow's `release-images.json` ([make-up.md](make-up.md#getting-the-images)) has not been produced by a
  real release yet.
- Most settings of the wrapped modules, and the forms definitions, are not applied from `company.yaml`
  ([module-wiring.md](module-wiring.md#settings)).
- Security weaknesses are listed in [security-model.md](security-model.md#known-residual-risks).

### Known defects recorded by pull requests and not fixed

- Nothing detects a source change merged without a new image version. can-core upgrades a module when its manifest,
  chart, settings or the platform around it changes ([`content.go`](../core/server/reconcile/content.go)), and an image
  rebuilt under the same tag does not restart pods, so a source-built installation can keep running the old code
  ([releasing.md](releasing.md#image-versions)).
- After a failed `images` step of `can upgrade`, a pod restarted before recovery can start a new image that has an
  unchanged tag (`can-core:dev` always has) and migrate its database ([upgrading.md](upgrading.md)).
- `provisioning` offboarding ([PR 109](https://github.com/dodwmd/companyinacan/pull/109)): an account enabled by hand
  and not linked can be missed; a lost call-off event leaves the old dates; accounts disabled by a called-off leaver are
  not later scheduled for deletion; a directory that is behind can make a due deletion be skipped for good; a second
  administrator who causes steps to be added to a run is not barred from approving them. A disable or group removal
  from an old record's leaver is not checked against other records, so it can hit a rehire's account with the same
  external id. This is left as it is: the module cannot tell a rehire from a second record of the person who is leaving,
  and removal is not to be held back. A mover skips a
  recorded-disabled account and can still end `succeeded`, and leaver retries do not re-check the person
  ([PR 105](https://github.com/dodwmd/companyinacan/pull/105)). Account disables and group removals by an old leaver
  run are not checked against other records (only deletions are), and calling an offboarding off does not clear the
  urgent flag ([PR 109](https://github.com/dodwmd/companyinacan/pull/109)).
- A delegate of the person a step is about can still cast the vote in can-core; the module then rejects the step, and
  the request is over ([PR 103](https://github.com/dodwmd/companyinacan/pull/103)).
- `equity` in the inbox: the requester is told "approved" while the grant still needs the step in equity, and the vote
  of a holder equity had not recorded is refused only after it is cast
  ([specs/076](../specs/076-equity-approvals/spec.md#known-limits)).
- Leavers: a recorded termination cannot be corrected in place; events arriving out of order can leave an old state; a
  restore of an older `equity` or `work` backup can bring back the leaver record of a person erased since
  ([specs/080](../specs/080-equity-leavers/spec.md#limits), [specs/079](../specs/079-hire-leave/spec.md#limits)).
- A supplier bill marked paid by mistake cannot be undone. Erasing a person in `people` leaves the work issues made
  from their 1:1s.
- Export: a module whose export Job finds no database file reports no data even if the volume holds other files; a
  backup dump starting during an export is not held back; wrapped applications' secrets are excluded by name only
  ([specs/071](../specs/071-company-export/spec.md#not-verified--out-of-scope)).
- `can up` only warns when it is older than the installed version, and the version `can upgrade` reads is what the
  deploying `can` said about itself ([specs/078](../specs/078-can-upgrade/spec.md#limits)).
- `board` and `entity`: an entity director sees no entity on an install; board officers, observers, employees and audit
  viewers cannot sign in; most person ids are not checked against the directory
  ([specs/077](../specs/077-board-directory-link/spec.md#not-built)).
- Two cluster network proofs have failed intermittently in CI: `TestModuleEgressDeniedToNodeAndAPI` and
  `TestDiagnosePodToNodeEgress` ([PR 112](https://github.com/dodwmd/companyinacan/pull/112)).

## Decisions waiting on the maintainer

| Decision | Why it matters | Where |
|---|---|---|
| **Protect the repository.** Apply branch protection, the `release-tags` ruleset and the `release` environment (`scripts/gh-protect-main.sh` prints the calls; `--apply` runs them) | On 2026-12-01 `main` was still unprotected, with no ruleset and no environment: the five "required" checks are not enforced | [maintainers.md](maintainers.md) |
| **Enable repository security settings**: private vulnerability reporting, secret scanning with push protection, Dependabot alerts and updates, dependency graph, approval for outside contributors' workflow runs | On 2026-12-01 private reporting, secret scanning and Dependabot security updates were still off; [SECURITY.md](../SECURITY.md) sends reporters to a button that is not there. The advisory `dependency-review` check fails on pull requests | [maintainers.md](maintainers.md) |
| **Publish a first release**, including the `can-hooks` image | Without it module images have to be built from a source checkout (`make images`). Make the new packages public | [releasing.md](releasing.md) |
| **Provide a real server** (and a test bucket, domain and mail relay) for one verification run | Nearly every "not verified" line above depends on it; it costs money (the runbook estimates about US$5 plus a domain) and needs accounts | [real-server-verification.md](real-server-verification.md) |
| **Keep, replace or drop the third-party FreeScout image** (PikaPods) | It is a supply-chain dependency on another party's build, amd64 only, with their patch delay; nothing updates pinned digests automatically | [specs/041](../specs/041-wrapped-modules-live/spec.md) |
| **In-house e-signature or Documenso** | SPEC planned Documenso; finance has its own *simple* signature instead. No legal review; Documenso's licence terms were not checked | [specs/049](../specs/049-contract-esign/spec.md) |
| **Accept or change the sign-in guessing risk** | Someone who has the password can keep guessing authentication codes (per-address limits only). A per-account limit was tried and rejected because it caused other problems | [security-model.md](security-model.md#known-residual-risks), [specs/005](../specs/005-can-core-mvp/deployment.md) |
| **CSV import behaviour** (no web page; work import needs `work.admin`; imported active people start no joiner run) | Flagged for confirmation when it was merged | [PR 65](https://github.com/dodwmd/companyinacan/pull/65) |
| **Outside contributions**: open or not, and DCO only or a CLA | The repository is public; SPEC says any CLA must come before the first external pull request | [SPEC.md](../SPEC.md#12-open-source-plan) |
| **Open product questions**: the name; payment links only or a billing module | Listed as open in SPEC | [SPEC.md](../SPEC.md#11-risks--open-questions) |

### Product behaviour to confirm or change

These were built one way and flagged for review, or left open.

- **Approval defaults** ([PR 97](https://github.com/dodwmd/companyinacan/pull/97)): HR can no longer decide time off
  when the manager has an account, a `finance.approve` token no longer approves timesheets, expenses or purchase orders,
  and only an owner or a holder can assign `finance:approver` and `people:hr`. Confirm these defaults.
- **Equity approvals** ([PR 110](https://github.com/dodwmd/companyinacan/pull/110)): by default `board` and `admin` no
  longer approve exercises, and a grant needs both an inbox decision and a step in equity. Confirm, and decide whether
  the engine should name who rejected so equity can apply an inbox rejection itself.
- **Attention list** ([PR 100](https://github.com/dodwmd/companyinacan/pull/100)): it lists only what the reader can
  act on, so readers are no longer asked to chase overdue items, and backups also need `platform.operate`. Confirm.
- **Supplier bills** ([PR 101](https://github.com/dodwmd/companyinacan/pull/101)): whoever recorded a bill can never
  mark it paid, with no small-company override, so a second person needs `finance.write`. Confirm.
- **1:1 action items** ([PR 102](https://github.com/dodwmd/companyinacan/pull/102)): everyone with `work.read` sees
  these issues, their assignee and that they came from `people`, and the `people` upgrade is held even for companies
  that do not use the feature. Confirm.
- **Newsletter list and consent wording** ([PR 94](https://github.com/dodwmd/companyinacan/pull/94)): changing
  `default_list` or the consent wording of an installed module is applied without approval, because it opens no new
  flow of data. Confirm, or make a change of list wait for approval.
- **Offboarding in `provisioning`** ([PR 109](https://github.com/dodwmd/companyinacan/pull/109)): webhook receivers no
  longer get `account.active` on updates, and nothing is given back automatically after an offboarding is called off.
  Confirm.
- **Export with applications that have none** ([PR 111](https://github.com/dodwmd/companyinacan/pull/111)): with wiki,
  status or crm installed the export succeeds and says `complete: false`, instead of failing. Confirm.
- **Board and entity roles** ([PR 114](https://github.com/dodwmd/companyinacan/pull/114)): platform owners gain the
  entity officer and director roles. Confirm, and decide whether entity directors and the other board roles get a way
  in.
- **Leavers' equity** ([PR 117](https://github.com/dodwmd/companyinacan/pull/117)): `SPEC.md` says offboarding stops
  vesting; the code only lists the grants for a person to confirm. Confirm, or change one of the two.
