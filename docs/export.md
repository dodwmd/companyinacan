# Exporting your data (`can export`)

The company's data in open formats, in one file on your machine. **Not every application has an
export** (wiki, status, crm: see [Is everything in it?](#is-everything-in-it)). Design and decisions:
[specs/071-company-export](../specs/071-company-export/spec.md). An export is not a backup: nothing
restores from it (for that, [backup-restore.md](backup-restore.md)), and there is no importer for it.

> Verified by unit tests and on throw-away k3d clusters in CI. **Not run on a real server.**
> What was and was not exercised is listed [below](#what-was-verified).

## Taking one

The default file is written to the directory you run `can export` in. If that is a company directory
or inside a git work tree, `can export` adds `company-export-*` to its `.gitignore` (`can init` does
too). A name you give with `--out` is yours to keep out of git.

```
can export                                   # asks the server of the company directory over ssh
can export --context k3d-companyinacan-dev   # or a cluster of your own, with local kubectl
can export --encrypt                         # asks for a passphrase; writes *.tar.gz.canenc
can export --module finance --module core    # only these parts
can export --skip support                    # everything but this one
can export --include-sealed --encrypt        # with the encrypted fields in clear
can export decrypt company-export-....tar.gz.canenc
```

The owner can also download it in the admin UI (**Export**, permission `platform.export`, which only
the `owner` role holds unless an owner grants it). It asks for a recent sign-in confirmation.

- The data is streamed from the server to you. Nothing of the export is written to the server's
  disk, except that each module's Job takes a temporary copy of its database (sealed fields stay
  sealed in it) in its own scratch volume, as the backup does, and a wrapped application's Job holds
  its `pg_dump` there until it has been sent.
- One export runs at a time, and none starts while a backup dump is running. A dump that starts
  during an export may have to wait for a module's memory quota; avoid exporting around 02:30 UTC.
- Each module's Job has one hour, and it sends at the speed of your download.
- If anything fails, no file is kept (`can`), or the download breaks off (admin UI; a failure to read
  `company.yaml`, the site or the control plane's database is found before the download starts and
  shows as a page). An archive that was written to its end has `manifest.json` as its last entry.
- A module whose export **fails** fails the whole export; `--skip <module>` leaves it out, and the
  manifest says the export is partial. A module that **has no export at all** does not fail it: the
  rest is exported, and the file says what it lacks (below).
  The same holds for the control plane's part: a `company.yaml` that cannot be parsed or a published
  website that cannot be read fails the export (`--skip core` leaves the part out). A server on which
  no site was ever published, or no `company.yaml` applied, only warns. A file of a wrapped
  application that shrinks while it is copied also fails the export.
- Every export is in the control plane's audit log: `company.export` (who, which parts, whether
  sealed fields were included) before any data leaves, then `.completed` or `.failed`.

## Is everything in it?

Check before you delete a server, a module or its data on the strength of an export.

- `manifest.json` has `"complete": false` and lists under `not_included` every installed part that is
  not in the file, with why: a module with no export (wiki, status, crm), or one left out with
  `--skip` or `--module` (`"partial": true` too). `README.txt` in the archive starts with the list.
- `can export` names those parts before the data arrives and again at the end (with `--json`:
  `complete` and `not_included`). It still writes the file and exits 0.
- The admin UI's **Export** page lists what a download would not include, and what the last finished
  export (since can-core started) did not include.
- `"complete": true` is about parts, not about every byte: **read the warnings** too (`can export`
  prints them, and they are in `manifest.json`). They name what is missing from within a part, such
  as files kept in an S3 bucket or a wrapped application's uploads directory that was not found, and
  every module whose export found no database or volume (status `no-data`).
- Left out by design, in every export: [what is never in it](#what-is-never-in-it).

## What is in it

```
README.txt
company/company.yaml               the applied configuration, redacted (see below), without comments
company/records/, schema.json      accounts, roles, approvals, website history, the audit log
site/published.tar.gz              the website as it is served
modules/<id>/records/<table>.jsonl one object per row, exact values
modules/<id>/records/<table>.csv   the same rows for a spreadsheet
modules/<id>/schema.json           tables, columns, types; what was left out and why
modules/<id>/files/                file bytes (files, jobs resumes, wrapped uploads)
modules/<id>/native/database.sql   a wrapped application's own plain SQL dump
modules/<id>/manifest.json         row and file counts, notes, warnings
manifest.json                      last entry: complete, not_included, modules, warnings
```

Conventions:

- JSON Lines hold exact values. In CSV, a text cell that a spreadsheet would run as a formula
  (starting `=`, `+`, `-`, `@`, a tab or a line break, also after spaces) starts with an apostrophe.
  So does what follows a semicolon, a tab or a line break inside a cell (`a;=1` is written
  `a;'=1`), for spreadsheets that split a file there.
- Integer columns ending in `_at` (and `at`, `time`) are Unix seconds, UTC. `_minor` is the
  currency's minor unit. Binary values are base64. SQL `NULL` is JSON `null` and an empty CSV cell.
- Files: `files/<file id>/v<version>.<ext>` (names are in `records/files.*`, sealed);
  `files/resumes/<application id>.<ext>`.
- With the `files` module's `s3` backend, **the bytes are in your bucket, not in the export**.

`schema.json` is the schema of record for each export: it is written from the database that was
exported. The tables and columns each service exports are listed in
[`core/modbackup/exportspec.go`](../core/modbackup/exportspec.go), the control plane's in
[`core/server/companyexport/core.go`](../core/server/companyexport/core.go).

## What is never in it

- Passwords and password hashes, TOTP seeds, sessions, API tokens or their hashes, signing and
  webhook secrets, push keys, encryption keys and keyrings. No Kubernetes Secret is exported.
- Erased data: rows are read from the live data, so what a module erased is not there. Erasure
  bookkeeping (tombstones), event payloads, notification texts, mail queues and API replay caches are
  left out too, because they can name what was erased. Records kept by law (see SPEC section 3.7)
  are still records, and are there.
- The retry references between 1:1 action items and the work issues made of them
  (`action_items.work_ref` and `held_ref` of `people`, `action_links` of `work`), and the state of
  such a request (`work_refused`, `asked_assignee`, `asked_due`). The issue's key stays, in
  `action_items.work_issue_id`. 1:1 notes, shared and private, stay sealed fields as below.
- Diversity answers of `jobs` (published only as suppressed aggregates), `board`'s open ballots and
  vote receipts.
- Peer and upward feedback of `people`, anonymous or not, with or without `--include-sealed`: neither
  who was asked, who answered, nor what they wrote (`review_requests`, `review_responses`), nor the
  audit entries written when somebody answered. Whoever takes an export may be the person the
  feedback is about, and the service itself never shows more than thresholded aggregates and
  comments.
- What would give any of that back. The project's hashes are unkeyed, so over values that can be
  guessed they are as good as the values:
  - `people`: the audit log has **no sequence numbers and no hash chain** (`seq`, `prev`, `hash`), so
    the exported log cannot be verified and does not show where entries are missing (verify it on the
    server: `can-people verify-audit`); `review_participants.touched_by` (hashes of identities).
  - `work`: the audit entry of a person's erasure reads `person-REDACTED`.
  - `finance`: the signature evidence chain (`signing_events`, `chain_head`) of a request whose
    signers were erased: it hashes their names, addresses and IPs.
  - `board`: the content hashes of resolution texts and minutes (the texts are sealed fields).
  - `files`: nothing of a file being purged, its share grants included.
  - the control plane: the account-name hash of offboarded people (`subject_ref`).

Two things in an export still say something about what is not in it. The audit logs of `board` show
who voted in a secret ballot, not how, as in the service itself ([board.md](board.md)). And the
control plane records a short hash of each version of `company.yaml` (`company_changes.base_version`,
audit entries): somebody who can reproduce a version byte for byte, comments and order included, can
confirm it.

## `company.yaml`

An allow-list, not a search for things that look like credentials: a value is exported only where its
place in the schema is known not to be secret
([`redact.go`](../core/server/companyexport/redact.go)). Everything else reads `REDACTED`, also where
it is harmless:

- every value of `provider.options` and of `modules.<id>.settings` (the keys are kept, unless one of
  them does not look like a setting's name: then the whole object is redacted);
- every webhook URL under `notifications.webhooks` (the channel names are kept);
- anything this version does not know, and anything of the wrong type.

Of a field that names where a secret is (`*_secret_ref`) only `env:NAME` and `file:PATH` are kept: a
Secret's bare name looks like many a token pasted there by mistake, so it reads `REDACTED`.

In the URLs that are kept (`sso.issuer`, `sso.redirect_base_url`, the site's links) user
information, query and fragment are removed, so a link to a page anchor reads `REDACTED`;
`backup.endpoint` keeps only scheme and host. Comments are removed and keys are reordered. The admin
UI's recorded edits (`company_changes.patch_json`) are redacted the same way. The file is therefore
**not** one you can apply again: keep your own copy of `company.yaml`.

Two limits. Free text that is on the list (names, the site's copy) is exported as written: do not put
secrets in it. And `site/published.tar.gz` is the website exactly as it is served.

## Sealed fields

Some fields are encrypted in the database: salaries and identity details (`people`), candidate
contact details, notes and cover letters (`jobs`), file and folder names (`files`), holders' names
and tax ids (`equity`), board texts, minutes, ballots and registers (`board`, `entity`), bank account
numbers (`finance`). By default they show as `[sealed]`. `--include-sealed` (admin UI: a checkbox, a
confirmation and a required passphrase) writes them in clear. For that, and only then, a module's
export Job mounts the keyring (finance: the seal key) its service runs with; the key itself is not
exported. The `can` command writes the file unencrypted if you give no passphrase, and says so.

## Wrapped applications

Their schemas are theirs; nothing here maps them.

| Module | What you get | Left out |
|---|---|---|
| analytics (GoatCounter) | its SQLite tables as JSON Lines and CSV | accounts, API tokens, sessions |
| support (FreeScout) | `pg_dump --format=plain`, the volume's `storage/app` (attachments), and each mailbox's id, name and address (`records/mailboxes.*`), which conversations refer to | agent accounts, the other mailbox settings, options, sessions, jobs; the rest of the volume (its configuration file holds the application key and database password; sessions, caches, logs, uploaded add-on modules) |
| newsletter (Listmonk) | `pg_dump --format=plain` and the uploads | accounts, sessions, settings (they hold the relay password) |
| wiki, status, crm | **nothing** (`not_included` in the manifest, `complete: false`) | their hooks are shell scripts without an export: use the application's own export |

Besides the tables above, tables named like credentials are left out, columns named like credentials
are blanked, and files such as `.env` and `*.key` are not copied. **The table and column rules go by name.** A
secret an application stores somewhere unexpected (inside a message, a JSON column, a file with
another name) would be in the export: treat the file as sensitive. Without the accounts, references
to agents by id have no name in the export. Load a dump with `psql -f database.sql` into an empty
database: redacted text is replaced by `NULL` or a placeholder the column accepts, and foreign keys to
tables whose rows were left out are added `NOT VALID`.

## The encrypted format

`.canenc`: the magic `CANEXPORT1\n`, then Argon2id parameters (passes, memory in KiB, threads), a
16-byte salt and a 15-byte nonce prefix, then XChaCha20-Poly1305 chunks of 64 KiB plaintext. The
nonce is the prefix, a 64-bit counter and a last-chunk byte, and the header is each chunk's
additional data, so a changed, reordered or truncated file does not decrypt
([`core/exportcrypt`](../core/exportcrypt/exportcrypt.go)). The passphrase has at least 12
characters and cannot be recovered. `can export` takes it from `--passphrase-file`,
`CAN_EXPORT_PASSPHRASE` or the terminal, never from an argument; it is not sent to the server. The
admin UI sends it to can-core over the admin site's connection, which encrypts there.

Until `can export` or `can export decrypt` has finished, the file is `<name>.partial`; an interrupt,
a terminate or a hangup removes it (a kill that cannot be caught leaves it: delete it, it may be
plaintext).

## What was verified

- Unit tests: every column of every in-house service and of the control plane is classified; sealed
  fields open with the services' own bindings; CSV injection; erased rows and files are absent;
  upload path confinement; encryption tampering; one export end to end through the module API with
  the real `can-forms export`.
- k3d in CI (`module-backup`): `can export --include-sealed` with a passphrase of forms, work and
  files. (`wrapped-backup`): analytics, support and newsletter.
- Not verified: a real server and ssh transport; people, jobs, finance, equity, board and
  provisioning export Jobs on a cluster; large data sets, memory use of the Jobs and of can-core
  under them; the admin UI download through the ingress; a browser.
