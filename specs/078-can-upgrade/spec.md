# Feature 078: `can upgrade`

Status: built. Checks and backup steps unit tested with fake SSH and kubectl; the in-cluster steps run on k3d in
`make-up-e2e` with the images already installed. No upgrade between two different versions has happened (no release
or image is published), and nothing has run on a real server.

## Why

SPEC.md 6.4/6.5 promise updates that snapshot first. Until now the only way was `can up` again: no backup, no
refusal of an older version, and it also pushes the local `company.yaml` and republishes the site.

## Requirements

- The target is the `can` being run, with images the operator supplies (`--images-from`, `--release-manifest`).
  No daemon, no download of `can`.
- `--plan` runs every check and prints the steps without changing anything. Applying needs `--yes`.
- Refuse a downgrade: a database migration mark higher than this `can` knows (no override), or an older release.
  When the direction cannot be told, require `--allow-unknown-version`.
- Preflight: build direction, release manifest version, cluster `company.yaml` accepted, module images, disk,
  health, backups.
- Every run takes and verifies a new backup before it changes anything. Without one (backups off, or can-core
  down) only with `--without-backup` given on that run. No run relies on an earlier run's backup.
- Images whose can-core is the one installed are not accepted as another version.
- Apply with the idempotent phases of `can up`. Change software only: not `company.yaml`, admin accounts, site
  content or routed hosts.
- Never approve a module upgrade.
- Never claim or attempt a rollback. Document recovery: [docs/upgrading.md](../../docs/upgrading.md).

## Design

- `can up` and `can upgrade` record on the can-core Deployment `can.dev/installed-version`,
  `can.dev/installed-commit` and `can.dev/schema-high` (the highest can-core migration the deploying `can` carries;
  never lowered). `can up` warns when it is older than the mark. `can restore` records nothing.
- `core/launch.RunUpgrade`: base, images, routing facts (re-rendered from the cluster's), can-core, CLI, site
  image, ready. Company name, domain, cookie security, ACME address and site digest come from the cluster.
- The record of which image set the server holds is cleared before a load starts, for `can up` too: a partial
  load replaces some tarballs and tags, so the next run loads everything.
- Backup: `can-core dump-request --wait`, `systemctl start can-backup.service`, `can backup verify` on the server,
  then the verified snapshot must carry the dump run's `run-<id>` tag (one retry, for a backup already running).
  A dump run is used only if its id says it started after the server's clock at the request.
- `.can/state.json` `upgrades` remembers the last 20 runs (target, start, snapshot, finish). Unfinished ones since
  the last finished one are shown, nothing more.
- Health: can-core must be available unless `--without-backup`; an unavailable site is a warning.
- After applying, can-core's module plan is polled until nothing is left to run, then `can-core modules problems`
  says what failed (the plan of a new process never shows a failure). Failed, still pending, unreadable or
  interrupted: exit 1, not called complete, and the run stays unfinished in `.can/state.json`. Held for approval is
  not a failure.
- No new table or migration.

## Limits

- The version record is the deploying tool's word, not a reading of the database. `make images` tarballs carry no
  version.
- Module database migrations are not compared; an older release is refused by version only.
- After a failed image load, a pod restarted before recovery can start the new images under the old tags.
- The schema mark is written when can-core is applied, whether or not it then starts: a pod that migrates and fails
  readiness must still count.
- `can up --provision-only` adopts an existing server of the configured name or host, so recovery depends on the
  operator changing it first (docs/upgrading.md). Nothing in the code prevents the mistake.
- `--accept-backup-warnings` does not override `can backup verify`.
- `can up` still does not refuse an older `can`; it only warns.
- Not done: upgrading one module (`can upgrade <id>`), k3s, Traefik's chart, the backup script and timers, route
  changes, automatic or assisted rollback, release discovery or update notices.
- The in-cluster steps do not roll back on failed readiness: can-core is a plain Deployment, not a Helm release.
  Module upgrades are Helm releases and keep their existing behaviour.
