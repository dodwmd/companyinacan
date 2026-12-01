# Upgrading a company

`can upgrade` replaces the software on a server `can up` made with that of the `can` you are running
([specs/078-can-upgrade](../specs/078-can-upgrade/spec.md)).

**Status: not proven.** No release or image has been published, so no upgrade from one version to a newer one has
ever happened. The command's checks and backup steps are tested against fakes; its in-cluster steps run on a test
cluster (`make-up-e2e`) with the same images that were already there. It has never run against a real server, and
neither has [restoring](backup-restore.md), which is the way back.

**There is no automatic rollback.** Database migrations only go forward: once a newer can-core or module has
started, the older one must not be put back on the same data.

## Before you start

- Get the new `can` and its images yourself; `can upgrade` downloads no `can`. From a source checkout: update the
  checkout, `make build images`. With a release (none exists yet): that release's `can` and `release-images.json`.
  Keep the **old** `can` and the old images or manifest: going back needs them.
- Read the release notes ([releasing.md](releasing.md)).
- Have the recovery kit, and check it opens the backups: `can backup snapshots --kit <file>`.
- Run it from the company directory (`company.yaml` and `.can/`), as `can up`.

## Running it

```sh
can upgrade --images-from build/images --plan    # checks and steps; changes nothing
can upgrade --images-from build/images --yes
```

Checks, any of which stops it with nothing changed:

| Check | Refused when | Override |
|---|---|---|
| version | the server's database has had a newer migration than this `can` knows, or a newer release is installed | none |
| version | which is newer cannot be told: nothing recorded (installed by an older `can`, or restored), or a build that is not a release | `--allow-unknown-version`, after checking yourself |
| images | a release manifest of another version than this `can` | none |
| company.yaml | this version does not accept the cluster's copy | none |
| module images | an enabled module's image is not available | `--skip-image-check` |
| disk | less than 2 GiB (plus three times the tarballs to ship) free for images, 1 GiB in `/var/lib/can`, about 200 MiB in `/usr/local/bin` | none |
| health | can-core or the site is not available (unless an upgrade is being resumed) | none |
| backup | backups are off, or the timer this directory installed is not working | `--without-backup`: no way back |

The version record is what the `can` that deployed said about itself (annotations on the can-core Deployment); it
is not read from the database. Release versions are compared; `dev` and `git describe` builds cannot be ordered.
Tarballs from `make images` carry no version, so nothing checks that they came from the same source as `can`.

Then, in order:

1. **Backup**: can-core writes new dumps, the server's backup runs, `can backup verify` passes (restic check,
   sample hashes, the checks a restore makes), and the verified snapshot must be the one of those dumps. A dump run
   that warns it left something out stops here (`--accept-backup-warnings`). **Write down the snapshot id.** It is
   also kept in `.can/state.json`.
2. The platform base, images, routing facts, can-core (the admin UI and module API are down while it is
   replaced), `/usr/local/bin/can`, the site pod's image, and a wait until they are available.
3. can-core upgrades modules by itself. `can upgrade` waits (`--module-wait`) and reports what is not done or
   failed.

**Module upgrades that widen what a module may do stay held** until you approve them (`can apply --plan`, then
`--approve <module>=<code>`, or the admin UI). `can upgrade` never approves anything.

## What it does not change

`company.yaml` (the cluster's copy is used and not written), admin accounts, the published site content, which
hosts are routed, DNS, mail credentials. It also does **not**: upgrade k3s, Traefik's chart or the operating
system; rewrite the backup script and timers (run `can up` with the `--backup-*` flags if it says so); apply
changes to the site's or admin routes (run `can up` with your usual flags if release notes ask for it). A single
module cannot be upgraded on its own.

## When it fails

**First, run the same command again.** Every step can be repeated. If can-core is down, the second run takes no new
backup and keeps the one from before the first change.

**If it failed before the `can-core` step** (base, images, routing), the databases were not touched. `can up` with
the previous `can`, the previous images and your usual flags puts the previous platform back.

**If can-core has started, assume its database and the modules' databases have migrated.** Do not deploy the older
version over them. Either fix forward (a newer `can`, then `can upgrade` again), or restore:

1. Use the **previous** `can` and the previous images or release manifest.
2. Make a new server (`can up --provision-only`, in a copy of the company directory without `.can/`). Restoring
   over the broken server is possible with `--confirm-overwrite <company name>`, and destroys what is on it.
3. On that server, as root, run [`can restore`](backup-restore.md) with the previous `can` and **the snapshot id
   from before the upgrade**:

   ```sh
   can restore --kit kit.can --snapshot <id> --images-from <previous images>
   ```

   Without `--snapshot` it takes the latest, which may be one taken after the upgrade.
4. Run `can up` with the previous `can` and your usual flags (routes, DNS, backup timer).

What this costs: **everything written after the snapshot is lost**. Erasures made since are replayed from the
erasure ledger, with [the limits listed there](backup-restore.md#erasure-tombstone-ledger). Snapshots are pruned
after the retention period (35 days by default). `can restore` has only been run on test clusters: rehearse it
before you need it.

With `--without-backup`, or backups off, there is no way back; only fixing forward.
