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
| can-core image | it is the one already installed although the server records another version than this `can` | none |
| company.yaml | this version does not accept the cluster's copy | none |
| module images | an enabled module's image is not available | `--skip-image-check` |
| disk | less than 2 GiB (plus three times the tarballs to ship) free for images, 1 GiB in `/var/lib/can`, about 200 MiB in `/usr/local/bin` | none |
| health | can-core is not available (an unavailable site is only warned about) | `--without-backup` |
| backup | backups are off, the timer this directory installed is not working, or can-core is down | `--without-backup`: this run takes none |

The version record is what the `can` that deployed said about itself (annotations on the can-core Deployment); it
is not read from the database. Release versions are compared; `dev` and `git describe` builds cannot be ordered.
Tarballs from `make images` carry no version, so nothing checks that they came from the same source as `can`.

Then, in order:

1. **Backup**: can-core writes new dumps (a dump run that was already under way is waited out, not used), the
   server's backup runs, `can backup verify` passes (restic check, sample hashes, the checks a restore makes), and
   the verified snapshot must be the one of those dumps. **Write down the snapshot id and the version that was
   running.** Every run takes its own; `.can/state.json` also remembers earlier ones and a later run lists those of
   runs that did not finish, for your information.

   A dump run that warns it left something out stops here; `--accept-backup-warnings` goes on, **but the snapshot
   must still pass `can backup verify`**. A module database that was provisioned and has never been dumped does not
   pass, with or without the flag: fix its backup, or use `--without-backup`.
2. The platform base, images, routing facts, can-core (the admin UI and module API are down while it is
   replaced), `/usr/local/bin/can`, the site pod's image, and a wait until they are available.
3. can-core upgrades modules by itself. `can upgrade` waits (`--module-wait`) for it to have nothing left to do,
   then reads which modules can-core records as failed. **The command exits 1 and says the upgrade is not complete**
   when a module failed (a failure from before the upgrade that has not been retried successfully counts too), when
   one is still not done at the end of the wait, when can-core cannot be asked, or when the wait is interrupted. The
   platform stays replaced; nothing is undone. A failed upgrade is only reported once the whole wait has passed.
   `--output json` says `platform_applied`, `modules` (`ok`, `failed`, `pending`, `unknown`, `not-checked`) and
   `upgraded`. With `--module-wait 0` modules are not checked and it says so.

**Rewrite the backup script after upgrading** if it warns that the script is from an older version: run `can up` with
the `--backup-*` flags, **before adding an [outbound webhook](../specs/081-outbound-webhooks/spec.md)**. An older script
copies the key that seals the webhook secrets into the backup. If one did while a webhook existed, replace the sealing
key on the Webhooks page after rewriting the script, then make new secrets.

**Module upgrades that widen what a module may do stay held** until you approve them (`can apply --plan`, then
`--approve <module>=<code>`, or the admin UI). `can upgrade` never approves anything.

## What it does not change

`company.yaml` (the cluster's copy is used and not written), admin accounts, the published site content, which
hosts are routed, DNS, mail credentials. It also does **not**: upgrade k3s, Traefik's chart or the operating
system; rewrite the backup script and timers (run `can up` with the `--backup-*` flags if it says so); apply
changes to the site's or admin routes (run `can up` with your usual flags if release notes ask for it). A single
module cannot be upgraded on its own.

## When it fails

**First, fix the cause and run the same command again.** Every step can be repeated. Each run takes a new backup
first. If can-core is down it cannot, and the run stops: `--without-backup` applies this version over it anyway.

**Which snapshot goes with which version.** A snapshot holds the data as the version running at that moment left
it. To go back to a version, use a snapshot taken while only that version (or an older one) had run. If an earlier
attempt already replaced can-core, snapshots taken after it, a later run's backup and the nightly ones included,
may hold data the old version cannot read: use the one from before the first attempt. `can upgrade` prints the
snapshot of each unfinished run with its start time.

**If this run failed before the `can-core` step** (base, images, routing), **and no earlier unfinished attempt had
got to that step** (`can upgrade` lists them), the upgrade itself did not touch the databases. If an earlier attempt
had replaced can-core, this does not apply: see the next case. Otherwise `can up` with the previous `can`, the previous images and your usual flags puts the previous platform back.

**But after a failed `images` step, a restart before that recovery can start the new images.** Tarballs from
`make images` reuse names and tags (`can-core:dev`; module images when their version did not change), so the ones
already shipped have replaced the old ones on the server. A pod that is restarted for any reason, a reboot included,
may then run the new code and migrate its database, although the upgrade never reached that step. Recover at once,
and do not restart anything first. `can up` after such a failure loads all of its images again, but a pod already
running a new image under an unchanged tag is not necessarily restarted by it. If anything restarted since the
failure, treat it as the next case.

**If can-core has started, assume its database and the modules' databases have migrated.** Do not deploy the older
version over them. Either fix forward (a newer `can`, then `can upgrade` again), or restore onto **another** server
as below.

With `--without-backup`, or backups off, this run left nothing to go back to.

## Restoring the previous version onto a new server

Not rehearsed: `can restore` has only been run on test clusters, and this procedure has never been run at all.

**Never restore over the broken server, and never pass `--confirm-overwrite` here**: it destroys the only other
copy of the data. And a plain copy of the company directory is not enough to get a new server: `can up` finds a
Hetzner or DigitalOcean server by its name, and an `ssh` server by `provider.options.host`, so with an unchanged
`company.yaml` it takes the broken server for the new one.

You need: the recovery kit (and its passphrase), the snapshot id, the **previous** `can`, and the previous images
directory (`make images` output) or release manifest.

1. **Stop the old server backing up** into the same repository. On it, as root:

   ```sh
   systemctl disable --now can-backup.timer can-erasure-sync.timer
   ```

   If you can, copy `/usr/local/bin/restic` off it now (same CPU architecture as the new server). Then power it off
   in the provider's console. Do not delete it until the restore is verified. If it cannot be reached, power it off.

2. **Make a recovery directory**: a copy of the company directory **without `.can/`**. In its `company.yaml`,
   point at a new machine, changing nothing else:

   | `provider.type` | change |
   |---|---|
   | `hetzner`, `digitalocean` | set `provider.options.server_name` to a name no server has, for example `acme-recovery` |
   | `ssh` | set `provider.options.host` to the new, empty machine |

3. From that directory, with the previous `can`, make the server with k3s and nothing else:

   ```sh
   can up . --provision-only                                          # from a source checkout
   can up . --provision-only --release-manifest <previous release-images.json>   # from a release
   ```

   **Check the `address:` it prints is not the old server's.** If it is, stop and fix `company.yaml`. With
   `dns.provider: cloudflare` this step already points the records `can` manages at the new server.

4. Put what the restore needs on the new server: restic 0.17 or newer, the kit, and the previous images or
   manifest. `can up --provision-only` installed `can` there, but not restic. Use the copy from step 1, or the
   upstream release binary (the version `can` pins is in `core/backup/provision.go`; check its checksum).
   With an `ssh` user other than root, copy to that user's home and move the files into place with `sudo`.

   ```sh
   scp restic root@<new>:/usr/local/bin/restic
   ssh root@<new> chmod 0755 /usr/local/bin/restic
   scp kit.enc root@<new>:/root/kit.enc
   scp -r build/images root@<new>:/root/images       # or: scp release-images.json root@<new>:/root/
   ```

5. On the new server, as root, run [`can restore`](backup-restore.md#restore-can-restore---kit) **with the snapshot
   id**. Without `--snapshot` it takes the latest, which may be one taken after the upgrade.

   ```sh
   can restore --kit /root/kit.enc --snapshot <id> --images-from /root/images --dir /root/company
   # from a release: --release-manifest /root/release-images.json instead of --images-from
   ```

6. Copy `/root/company/company.yaml` (the one in the snapshot) back over the one in the recovery directory and make
   the step 2 change in it again. Then, from the recovery directory with the previous `can` and your usual flags:

   ```sh
   can up . --force-company --images-from build/images \
     --backup-endpoint <url> --backup-bucket <name> --backup-credentials-file <file>
   ```

   `--force-company` is needed because the restored cluster still names the old server. This publishes the site,
   applies routes and DNS and installs the backup timer ([after a restore](backup-restore.md#restore-can-restore---kit)).

7. The recovery directory is the company directory from now on. The old one's `.can/` still names the broken
   server: do not run `can up` or `can upgrade` there. Remove the old server in the provider's console rather than
   with `can down`, which would also try to remove the firewall and SSH key the new server uses.

What this costs: **everything written after the snapshot is lost**. Erasures made since are replayed from the
erasure ledger, with [the limits listed there](backup-restore.md#erasure-tombstone-ledger). Snapshots are pruned
after the retention period (35 days by default).
