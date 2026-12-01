package cli

// `can upgrade` (specs/078-can-upgrade, docs/upgrading.md): replace the software of a running
// company by that of this `can`. It checks, takes a verified backup, applies the same idempotent
// steps as `can up` and checks again. It never changes company.yaml, never approves a module
// upgrade and never rolls back: database migrations only go forward.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/launch"
	"github.com/dodwmd/companyinacan/core/problem"
	"github.com/dodwmd/companyinacan/core/provider"
	"github.com/dodwmd/companyinacan/core/server/reconcile"
	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/validate"
)

type upgradeFlags struct {
	stack                                                              stackFlags
	plan, yes, withoutBackup, allowUnknownVersion, acceptBackupWarning bool
}

// upgradeLoader ships images to the server; tests replace it.
var upgradeLoader = func(host provider.Runner) launch.ImageLoader { return launch.SSHImageLoader{Host: host} }

// platformStamp is what is recorded on the server about the `can` that deploys it.
func platformStamp(src canSource) *launch.Stamp {
	s := launch.Stamp{Version: version, Schema: store.LatestMigration()}
	if c := src.Identity().Commit; c != "none" {
		s.Commit = c
	}
	return &s
}

func newUpgradeCmd(g *globalOpts) *cobra.Command {
	f := &upgradeFlags{}
	cmd := &cobra.Command{
		Use:   "upgrade [dir]",
		Short: "Upgrade a running company to this version of can (verified backup first; no automatic rollback)",
		Long: `Replace the software of the company on its server by that of the can you are running: the platform
base, can-core, the site server, the modules built into can-core and /usr/local/bin/can. It downloads no
can binary: get the new one first and give its images with --images-from or --release-manifest.

Checks first (build direction, the cluster's company.yaml, module images, disk, health), then takes a
backup and verifies it, then applies the same steps as ` + "`can up`" + `. company.yaml, admin accounts, the site's
content and the routed hosts are not changed. A module upgrade that widens what a module may do stays held.

THERE IS NO AUTOMATIC ROLLBACK. Database migrations only go forward. To go back you restore the backup
taken before the upgrade, with the previous can and images (docs/upgrading.md).

Use --plan to run the checks and print the steps without changing anything. Applying needs --yes.
Exit codes: 0 upgraded (or a plan with no blocker), 1 failure, blocked, or replaced but not complete (a
module failed or is not done after --module-wait, or can-core could not be asked), 2 usage.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			t, err := load(cmd, g, dir, f.stack.modulesDir)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			return t.upgrade(ctx, cmd, g, f)
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&f.plan, "plan", false, "check and print what would be done; change nothing")
	fl.BoolVar(&f.yes, "yes", false, "confirm the upgrade")
	fl.StringVar(&f.stack.imagesFrom, "images-from", "", "directory written by `make images` from the same source as this can")
	fl.StringVar(&f.stack.releaseManifest, "release-manifest", "", "release manifest of this can's version (default deploy/release-images.json when present)")
	fl.StringVar(&f.stack.canBinary, "can-binary", "", "static linux can to install on the server (as for `can up`)")
	fl.StringVar(&f.stack.acmeEmail, "acme-email", "", "Let's Encrypt registration address (default: keep what the server has)")
	fl.StringVar(&f.stack.modulesDir, "modules-dir", "", "modules directory (default: ./modules, else the manifests built into can)")
	fl.BoolVar(&f.stack.skipImageCheck, "skip-image-check", false, skipImageCheckHelp)
	fl.DurationVar(&f.stack.moduleWait, "module-wait", defaultModuleWait, "at most how long to wait for can-core to finish upgrading modules (0: do not wait)")
	fl.BoolVar(&f.withoutBackup, "without-backup", false, "upgrade WITHOUT a backup: if it goes wrong there is nothing to go back to")
	fl.BoolVar(&f.acceptBackupWarning, "accept-backup-warnings", false, "go on although the dump run warns that it left something out (the backup must still pass `can backup verify`, which a database that was never dumped does not)")
	fl.BoolVar(&f.allowUnknownVersion, "allow-unknown-version", false, "go on although it cannot be told whether this can is newer than what is installed")
	return cmd
}

type upgradeCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type upgradeResult struct {
	Planned   bool           `json:"planned"`
	Installed launch.Stamp   `json:"installed"`
	Target    launch.Stamp   `json:"target"`
	Checks    []upgradeCheck `json:"checks"`
	Steps     []string       `json:"steps,omitempty"`
	Phases    []phaseJSON    `json:"phases,omitempty"`
	// Snapshot is the verified backup this run took before it changed anything.
	Snapshot string `json:"snapshot,omitempty"`
	// Earlier are the upgrades since the last finished one that did not finish: for information.
	Earlier []provider.UpgradeState `json:"earlier_unfinished,omitempty"`
	// Upgraded is true only when the platform was replaced and no module is known to have failed
	// or to be unfinished. PlatformApplied and Modules say how far it got.
	Upgraded        bool     `json:"upgraded"`
	PlatformApplied bool     `json:"platform_applied"`
	Modules         string   `json:"modules,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

func (r *upgradeResult) check(name string, ok bool, format string, a ...any) {
	r.Checks = append(r.Checks, upgradeCheck{Name: name, OK: ok, Detail: fmt.Sprintf(format, a...)})
}

func (r *upgradeResult) blocked() []string {
	var out []string
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c.Name+": "+c.Detail)
		}
	}
	return out
}

// upgradePrep is what the checks found out.
type upgradePrep struct {
	state      *provider.State
	company    *config.Company
	live       launch.Live
	options    launch.Options
	host       provider.Runner
	kube       launch.Kube
	hasBackups bool
	// sameCore: the can-core image to deploy is the one deployed.
	sameCore bool
}

func (t *target) upgrade(ctx context.Context, cmd *cobra.Command, g *globalOpts, f *upgradeFlags) error {
	out, flush := t.writers(cmd, g)
	defer flush()
	if !f.plan {
		release, err := t.store.LockOperation()
		if err != nil {
			return t.fail(err)
		}
		defer release()
	}
	state, err := t.store.Load()
	if err != nil {
		return t.fail(err)
	}
	if state.Launch == nil || state.Server == nil {
		return failure("no company was deployed from this directory (.can/state.json): `can upgrade` upgrades what `can up` made; run `can up`")
	}
	if _, err := lifecycle.lookPath("kubectl"); err != nil {
		return failure("kubectl was not found in PATH; nothing was changed")
	}
	set, err := launch.ResolveImages(launch.ImageOptions{FromDir: f.stack.imagesFrom, ReleaseManifest: f.stack.releaseManifest})
	if err != nil {
		return failure("%v (nothing was changed)", err)
	}
	tgt, err := provider.TargetFor(t.spec, t.store, t.deps)
	if err != nil {
		return t.fail(err)
	}
	runner := t.deps.Runner
	if runner == nil {
		runner = func(tg provider.Target) provider.Runner { return provider.NewSSHRunner(tg) }
	}
	closeTunnel, err := lifecycle.access(ctx, tgt)
	if err != nil {
		return t.fail(fmt.Errorf("cannot reach the cluster API through the SSH tunnel: %w (nothing was changed)", err))
	}
	defer closeTunnel()
	p := &upgradePrep{state: state, host: runner(tgt), kube: lifecycle.kube(provider.KubeconfigPath(t.dir), kubeName(t.company.Name))}
	res := &upgradeResult{Planned: f.plan}
	if err := t.upgradeChecks(ctx, cmd.ErrOrStderr(), f, set, p, res); err != nil {
		return t.fail(fmt.Errorf("%w (nothing was changed)", err))
	}
	res.Steps = upgradeSteps(f, p)

	if !g.json() {
		fmt.Fprintf(out, "installed: %s\ntarget:    %s\n\nchecks:\n", res.Installed, res.Target)
		for _, c := range res.Checks {
			mark := "ok  "
			if !c.OK {
				mark = "FAIL"
			}
			fmt.Fprintf(out, "  [%s] %s: %s\n", mark, c.Name, c.Detail)
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(out, "warning: %s\n", w)
		}
		fmt.Fprintln(out, "\nsteps:")
		for i, s := range res.Steps {
			fmt.Fprintf(out, "%2d. %s\n", i+1, s)
		}
		fmt.Fprintln(out, "\nNo automatic rollback: database migrations only go forward (docs/upgrading.md).")
	}
	blocked := res.blocked()
	if f.plan || len(blocked) > 0 || !f.yes {
		if g.json() {
			if err := t.emitJSON(cmd, res); err != nil {
				return err
			}
		}
		switch {
		case len(blocked) > 0:
			return failure("the upgrade is blocked; nothing was changed:\n  %s", t.redact.Redact(strings.Join(blocked, "\n  ")))
		case f.plan:
			return nil
		}
		return usage("refusing to upgrade without --yes (--plan shows what would be done); nothing was changed")
	}

	err = t.runUpgrade(ctx, out, f, p, res)
	if g.json() {
		if jerr := t.emitJSON(cmd, res); jerr != nil {
			return jerr
		}
	}
	return err
}

// upgradeChecks fills res with the preflight checks. It changes nothing. An error means the checks
// themselves could not be made.
func (t *target) upgradeChecks(ctx context.Context, warn io.Writer, f *upgradeFlags, set launch.ImageSet, p *upgradePrep, res *upgradeResult) error {
	live, err := launch.ReadLive(ctx, p.kube)
	if err != nil {
		return err
	}
	if !live.Installed {
		return errors.New("there is no can-core in the cluster: run `can up`")
	}
	if live.Restoring {
		return errors.New("this server is in the middle of a restore: finish `can restore` first")
	}
	p.live = live
	src := newCanSource(f.stack.canBinary, set)
	stamp := platformStamp(src)
	res.Installed, res.Target = live.Stamp, *stamp

	down, unknown := launch.Direction(live.Stamp, *stamp)
	switch {
	case down != "":
		res.check("version", false, "downgrade refused: %s", down)
	case unknown != "" && !f.allowUnknownVersion:
		res.check("version", false, "%s; check it yourself and pass --allow-unknown-version", unknown)
	case unknown != "":
		res.check("version", true, "%s (--allow-unknown-version)", unknown)
	default:
		res.check("version", true, "not a downgrade")
	}
	switch {
	case set.Source == launch.SourceRelease && set.Version != version:
		res.check("images", false, "the release manifest is for %s and this can is %s: use the can of that release", set.Version, version)
	case set.Source == launch.SourceDir && launch.IsRelease(set.Version) && set.Version != version:
		res.check("images", false, "the images are %s and this can is %s", set.Version, version)
	case set.Source == launch.SourceDir && !launch.IsRelease(set.Version):
		res.check("images", true, "local tarballs, checksums verified; they carry no version, so make sure `make images` ran on the same source as this can")
	default:
		res.check("images", true, "release %s, pinned by digest", set.Version)
	}

	core := set.Images[launch.ImageCore]
	p.sameCore = live.CoreImage == core.Ref && live.CoreImageSHA256 == core.SHA256
	if p.sameCore {
		switch {
		case live.Stamp.Version != "" && live.Stamp.Version != stamp.Version:
			res.check("can-core image", false, "it is the one already installed, but the server records %s and this can is %s: these images are not of this can's version, so nothing would be upgraded", live.Stamp.Version, stamp.Version)
		case live.Stamp.Commit != stamp.Commit || live.Stamp.Version == "":
			res.Warnings = append(res.Warnings, "the can-core image is the one already installed: can-core and the modules built into it do not change")
		}
	}

	// The company in force, read with this can's rules: what the new can-core will be given.
	company, md, err := t.clusterCompanyFor(f, live.CompanyYAML, res)
	if err != nil {
		return err
	}
	p.company = company
	mods := map[string]*config.Module{}
	if company != nil {
		tc := *t
		tc.company = company
		sf := f.stack
		sf.noDefaultBundle = true
		narrowed, err := tc.preflightImages(ctx, warn, md, set, live.CompanyYAML, &sf)
		if err != nil {
			res.check("module images", false, "%v", err)
		} else {
			set = narrowed
			res.check("module images", true, "every enabled module's images are available")
		}
		for id := range company.Modules {
			if m, err := loadModule(md, id); err == nil {
				mods[id] = m
			}
		}
	}

	st := p.state
	res.Earlier = unfinishedUpgrades(st)
	for _, u := range res.Earlier {
		res.Warnings = append(res.Warnings, "an earlier upgrade did not finish: "+describeUpgrade(u))
	}
	detail := fmt.Sprintf("can-core available: %v, site available: %v", live.CoreAvailable, live.SiteAvailable)
	switch {
	case live.CoreAvailable && live.SiteAvailable:
		res.check("health", true, "%s", detail)
	case live.CoreAvailable:
		res.check("health", true, "%s", detail)
		res.Warnings = append(res.Warnings, "the site is not available before the upgrade")
	case f.withoutBackup:
		res.check("health", true, "%s (--without-backup)", detail)
	default:
		res.check("health", false, "%s: fix it first (`can status`, `can up`); to apply this version over a can-core that is down, with no new backup, pass --without-backup", detail)
	}
	if live.CoreAvailable {
		for _, w := range launch.ModuleWarnings(ctx, p.kube) {
			res.Warnings = append(res.Warnings, "before the upgrade: "+w)
		}
	}

	upload := set.Upload()
	if st.Launch.ImagesFingerprint == set.Fingerprint() {
		upload = nil
	}
	diskCheck(ctx, p.host, upload, res)

	settings := backup.DefaultSettings()
	onHost, err := launch.TimerOnHost(ctx, p.host, settings)
	if err != nil {
		return err
	}
	p.hasBackups = onHost
	switch {
	case f.withoutBackup:
		res.check("backup", true, "SKIPPED (--without-backup): this run takes none")
	case !live.CoreAvailable:
		res.check("backup", false, "can-core is down, so no new backup can be taken; --without-backup upgrades without one")
	case onHost:
		res.check("backup", true, "a new backup is taken and verified before anything changes")
	case st.Launch.BackupInstalled:
		res.check("backup", false, "this directory installed a backup timer but the server has none working: run `can up` with the --backup-* flags, or pass --without-backup")
	default:
		res.check("backup", false, "backups are off, so there would be no way back: turn them on with `can up --backup-*`, or accept that with --without-backup")
	}

	if err := src.Available(); err != nil {
		if p.hasBackups || st.Launch.BackupInstalled {
			res.check("server can", false, "%v", err)
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	}
	if st.Launch.BackupInstalled && st.Launch.BackupVersion < launch.BackupInstallVersion {
		res.Warnings = append(res.Warnings, "the backup script on the server is from an older version and `can upgrade` does not rewrite it: afterwards run `can up` with the --backup-* flags (do this before adding an outbound webhook: an older script copies the webhook sealing key into the backup)")
	}
	if st.Launch.BackupInstalled && !st.Launch.KitShown {
		res.Warnings = append(res.Warnings, "this directory never handed you the recovery kit: without it the backup cannot be restored (`can up` offers it again)")
	}
	if w := firewallWarning(ctx, p.host); w != "" {
		res.Warnings = append(res.Warnings, w)
	}

	p.options = launch.Options{
		Dir: t.dir, Company: company, CompanyYAML: live.CompanyYAML, Images: set, ACMEEmail: f.stack.acmeEmail,
		CLI: src, Mods: mods, Stamp: stamp,
	}
	return nil
}

// clusterCompanyFor decodes and validates the company.yaml of the cluster with this can's schema
// and module manifests. The company is nil when it does not pass (the check says so).
func (t *target) clusterCompanyFor(f *upgradeFlags, raw []byte, res *upgradeResult) (*config.Company, string, error) {
	md := resolveModulesDir(f.stack.modulesDir, t.dir)
	if len(strings.TrimSpace(string(raw))) == 0 {
		res.check("company.yaml", false, "there is none in the cluster: run `can up`")
		return nil, md, nil
	}
	tmp, err := os.MkdirTemp("", "can-upgrade-")
	if err != nil {
		return nil, md, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	file := filepath.Join(tmp, "company.yaml")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		return nil, md, err
	}
	for _, pr := range validate.CompanyFile(file, md) {
		if pr.Severity == problem.Error {
			res.check("company.yaml", false, "this version does not accept the cluster's company.yaml (`can pull`, fix, `can apply` with the installed version): %s", strings.ReplaceAll(pr.String(), tmp+string(os.PathSeparator), ""))
			return nil, md, nil
		}
	}
	doc, ps := config.Load(file)
	if problem.HasErrors(ps) {
		return nil, md, errors.New("the company.yaml in the cluster cannot be read")
	}
	c, err := config.DecodeCompany(doc)
	if err != nil {
		return nil, md, fmt.Errorf("the company.yaml in the cluster: %w", err)
	}
	res.check("company.yaml", true, "the cluster's copy is accepted by this version; it is not changed")
	return c, md, nil
}

// Free space asked for before an upgrade. They are fixed margins, not a measurement of what the
// upgrade needs.
const (
	gib = int64(1 << 20) // in KiB, as df -Pk reports

	diskImagesKiB = 2 * gib
	diskStateKiB  = 1 * gib
	diskBinKiB    = gib / 5
)

const upgradeDiskScript = `# can: upgrade disk
for d in /var/lib/rancher /var/lib/can /usr/local/bin; do
  p=$d; while [ ! -d "$p" ]; do p=$(dirname "$p"); done
  echo "CAN_DISK $d $(df -Pk "$p" | awk 'NR==2 {print $4}')"
done
`

func diskCheck(ctx context.Context, host provider.Runner, upload []launch.Image, res *upgradeResult) {
	out, err := host.Run(ctx, upgradeDiskScript)
	if err != nil {
		res.check("disk", false, "free space on the server cannot be read")
		return
	}
	var tarKiB int64
	for _, i := range upload {
		tarKiB += i.Size() >> 10
	}
	// A tarball is on disk once while it is imported and then unpacked by containerd.
	need := map[string]int64{"/var/lib/rancher": diskImagesKiB + 3*tarKiB, "/var/lib/can": diskStateKiB, "/usr/local/bin": diskBinKiB}
	free := map[string]int64{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "CAN_DISK" {
			if n, err := strconv.ParseInt(f[2], 10, 64); err == nil {
				free[f[1]] = n
			}
		}
	}
	var short []string
	for _, d := range []string{"/var/lib/rancher", "/var/lib/can", "/usr/local/bin"} {
		n, ok := free[d]
		switch {
		case !ok:
			short = append(short, d+": free space unknown")
		case n < need[d]:
			short = append(short, fmt.Sprintf("%s: %d MiB free, %d MiB wanted", d, n>>10, need[d]>>10))
		}
	}
	if len(short) > 0 {
		res.check("disk", false, "%s", strings.Join(short, "; "))
		return
	}
	res.check("disk", true, "%d MiB free for images", free["/var/lib/rancher"]>>10)
}

// unfinishedUpgrades are the runs after the last finished one.
func unfinishedUpgrades(st *provider.State) []provider.UpgradeState {
	var out []provider.UpgradeState
	for _, u := range st.Upgrades {
		if u.FinishedAt != "" {
			out = nil
			continue
		}
		out = append(out, u)
	}
	return out
}

func describeUpgrade(u provider.UpgradeState) string {
	snap := "it took no backup"
	if u.Snapshot != "" {
		snap = "before changing anything it took snapshot " + u.Snapshot
	}
	return fmt.Sprintf("started %s, to %s; %s", u.StartedAt, launch.Stamp{Version: u.Version, Commit: u.Commit}.Name(), snap)
}

func upgradeSteps(f *upgradeFlags, p *upgradePrep) []string {
	var out []string
	if !f.withoutBackup && p.hasBackups {
		out = append(out,
			"ask can-core for new database dumps",
			"run the backup on the server and wait for it",
			"verify the new snapshot (restic check, sample hashes, the checks a restore makes)")
	}
	return append(out, launch.UpgradeSteps(len(p.options.Images.Upload()) > 0)...)
}

const dumpWait = "20m"

var (
	reDumpRun = regexp.MustCompile(`(?m)^dump run ([A-Za-z0-9._-]{1,64}) complete\s*$`)
	reDumpMsg = regexp.MustCompile(`(?m)^WARNING: (.*)$`)
)

// A run id starts with when the run started (core/server/dumps), by the clock the node and its
// pods share.
const upgradeClockScript = `# can: upgrade clock
date -u +%Y%m%dT%H%M%SZ
`

var reClock = regexp.MustCompile(`(?m)^\d{8}T\d{6}Z$`)

// How many dump runs that were already under way are waited out.
const dumpAttempts = 3

// freshDumps asks can-core for dumps until the run it reports started after the request: a run
// that was already under way holds data from before it.
func freshDumps(ctx context.Context, p *upgradePrep) (run, msg string, err error) {
	out, err := p.host.Run(ctx, upgradeClockScript)
	asked := reClock.FindString(out)
	if err != nil || asked == "" {
		return "", "", errors.New("cannot read the server's clock")
	}
	for range dumpAttempts {
		msg, err = p.kube.Run(ctx, nil, "-n", launch.SystemNS, "exec", "deploy/can-core", "--", "/can-core", "dump-request", "--wait", dumpWait)
		if err != nil {
			return "", "", fmt.Errorf("can-core did not produce the dumps: %w", err)
		}
		m := reDumpRun.FindStringSubmatch(msg)
		if m == nil {
			return "", "", errors.New("can-core did not say which dump run it completed")
		}
		if len(m[1]) >= len(asked) && m[1][:len(asked)] >= asked {
			return m[1], msg, nil
		}
	}
	return "", "", errors.New("can-core only reported dump runs that started before they were asked for: try again when it has finished")
}

const upgradeBackupScript = `# can: upgrade backup
systemctl start can-backup.service
`

const upgradeVerifyScript = `# can: upgrade verify
/usr/local/bin/can backup verify --output json
`

func upgradeSnapshotScript(run string) string {
	s := backup.DefaultSettings()
	// run matched reDumpRun, so it needs no quoting.
	return fmt.Sprintf(`# can: upgrade snapshot
set -eu
set -a; . %s/%s; set +a
export RESTIC_PASSWORD_FILE=%s/%s
restic snapshots --json --tag run-%s
`, s.ConfigDir, backup.EnvFileName, s.ConfigDir, backup.PasswordFileName, run)
}

// jsonLine returns the first line of out that starts with open: a server command's stderr is
// mixed into its output.
func jsonLine(out, open string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, open) {
			return l
		}
	}
	return ""
}

// verifiedBackup takes a backup of the company as it is now and returns the id of its snapshot,
// which has passed `can backup verify`.
func (t *target) verifiedBackup(ctx context.Context, out io.Writer, f *upgradeFlags, p *upgradePrep) (string, error) {
	fmt.Fprintln(out, "backup: asking can-core for new dumps")
	run, msg, err := freshDumps(ctx, p)
	if err != nil {
		return "", err
	}
	if w := reDumpMsg.FindAllStringSubmatch(msg, -1); len(w) > 0 {
		var lines []string
		for _, x := range w {
			lines = append(lines, x[1])
			fmt.Fprintf(out, "backup: warning: %s\n", x[1])
		}
		if !f.acceptBackupWarning {
			return "", fmt.Errorf("the backup would leave something out:\n  %s\nfix it, or pass --accept-backup-warnings (a database that was never dumped still fails verification)", strings.Join(lines, "\n  "))
		}
	}
	// A backup already running (the nightly timer) has older dumps: run once more in that case.
	for attempt := 1; ; attempt++ {
		fmt.Fprintln(out, "backup: running it on the server")
		if o, err := p.host.Run(ctx, upgradeBackupScript); err != nil {
			return "", fmt.Errorf("the backup on the server failed (journalctl -u can-backup): %w %s", err, strings.TrimSpace(o))
		}
		fmt.Fprintln(out, "backup: verifying")
		o, err := p.host.Run(ctx, upgradeVerifyScript)
		if err != nil {
			return "", fmt.Errorf("the backup did not pass `can backup verify` (no flag overrides this; fix what it names, or --without-backup upgrades with no backup): %w %s", err, strings.TrimSpace(o))
		}
		var rep backup.VerifyReport
		if json.Unmarshal([]byte(jsonLine(o, "{")), &rep) != nil || !rep.CheckOK || rep.Snapshot == "" || len(rep.Incomplete)+len(rep.Missing)+len(rep.Mismatched) > 0 {
			return "", errors.New("`can backup verify` on the server did not report a good snapshot")
		}
		o, err = p.host.Run(ctx, upgradeSnapshotScript(run))
		if err != nil {
			return "", fmt.Errorf("list the snapshot of this backup: %w %s", err, strings.TrimSpace(o))
		}
		var snaps []backup.Snapshot
		if err := json.Unmarshal([]byte(jsonLine(o, "[")), &snaps); err != nil {
			return "", errors.New("the server's snapshot list is not readable")
		}
		if slices.ContainsFunc(backup.UsableSnapshots(snaps), func(s backup.Snapshot) bool { return s.ID == rep.Snapshot }) {
			fmt.Fprintf(out, "backup: snapshot %s verified\n", rep.Snapshot)
			return rep.Snapshot, nil
		}
		if attempt == 2 {
			return "", fmt.Errorf("the verified snapshot %s is not the one of dump run %s", rep.Snapshot, run)
		}
	}
}

// How many runs .can/state.json remembers.
const maxUpgradeRecords = 20

// How often can-core is asked whether it is done with the modules. Asking renders their charts in
// the can-core pod, so not often.
const convergeEvery = 20 * time.Second

// converge waits until can-core has no module step left to run, and returns the last plan.
func converge(ctx context.Context, kube launch.Kube, company []byte, timeout time.Duration) (reconcile.Result, []reconcile.Action, error) {
	var last error
	var plan reconcile.Result
	var pending []reconcile.Action
	rounds := int(timeout/convergeEvery) + 1
	for i := 0; i < rounds; i++ {
		if i > 0 {
			sleep := moduleWaitSleep
			if sleep == nil {
				sleep = func(ctx context.Context, d time.Duration) {
					select {
					case <-ctx.Done():
					case <-time.After(d):
					}
				}
			}
			sleep(ctx, convergeEvery)
		}
		if err := ctx.Err(); err != nil {
			return plan, pending, err
		}
		out, err := kube.Run(ctx, nil, planArgs(company)...)
		if err == nil {
			plan, err = parsePlan(out)
		}
		if last = err; err != nil {
			continue
		}
		if pending, _ = reconcile.SplitHeld(plan.Actions); len(pending) == 0 {
			return plan, nil, nil
		}
	}
	return plan, pending, last
}

func (t *target) runUpgrade(ctx context.Context, out io.Writer, f *upgradeFlags, p *upgradePrep, res *upgradeResult) error {
	// Every run backs up what is there now, or was told not to: the checks block anything else.
	if !f.withoutBackup {
		var err error
		if res.Snapshot, err = t.verifiedBackup(ctx, out, f, p); err != nil {
			return t.fail(fmt.Errorf("%w\nNothing was upgraded", err))
		}
	}
	rec := provider.UpgradeState{Version: res.Target.Version, Commit: res.Target.Commit, StartedAt: lifecycle.now().UTC().Format(time.RFC3339), Snapshot: res.Snapshot}
	if err := t.store.Mutate(func(s *provider.State) error {
		s.Upgrades = append(s.Upgrades, rec)
		if n := len(s.Upgrades) - maxUpgradeRecords; n > 0 {
			s.Upgrades = s.Upgrades[n:]
		}
		return nil
	}); err != nil {
		return t.fail(err)
	}
	back := "this run took no backup"
	if res.Snapshot != "" {
		back = "backup taken by this run before it changed anything: snapshot " + res.Snapshot
	}
	for _, u := range res.Earlier {
		back += "\n  an earlier, unfinished upgrade: " + describeUpgrade(u)
	}
	back += "\n  recovery: docs/upgrading.md"

	d := launch.Deps{
		Kube: p.kube, Loader: upgradeLoader(p.host), Host: p.host, Store: t.store, Redactor: t.redact,
		Out: t.redact.Writer(out), Now: lifecycle.now,
	}
	// What is collected from here on is printed however the run ends; the warnings of the checks
	// were printed before the steps.
	said := len(res.Warnings)
	flushWarnings := func() {
		for _, w := range res.Warnings[said:] {
			fmt.Fprintf(out, "warning: %s\n", t.redact.Redact(w))
		}
		said = len(res.Warnings)
	}
	defer flushWarnings()
	lr, err := launch.RunUpgrade(ctx, p.options, d, p.live)
	if lr != nil {
		for _, ph := range lr.Phases {
			res.Phases = append(res.Phases, phaseJSON{Name: ph.Name, Skipped: ph.Skipped, Seconds: ph.Duration.Seconds(), Note: ph.Note, Finished: true})
		}
		res.Warnings = append(res.Warnings, lr.Warnings...)
	}
	if err != nil {
		flushWarnings()
		return t.fail(fmt.Errorf("%w\n  %s", err, back))
	}
	res.PlatformApplied = true

	var incomplete error
	if f.stack.moduleWait > 0 {
		fmt.Fprintf(out, "waiting for can-core to finish with the modules (at most %s)\n", f.stack.moduleWait)
		incomplete = t.checkModules(ctx, out, f, p, res)
	} else {
		res.Modules = modulesNotChecked
		res.Warnings = append(res.Warnings, "modules were not checked (--module-wait 0): `can apply --plan` shows held upgrades, `can status` failures")
	}

	applied := fmt.Sprintf("The platform now runs %s", res.Target)
	if p.sameCore {
		applied = fmt.Sprintf("Applied %s; the can-core image did not change", res.Target)
	}
	switch {
	case incomplete != nil:
		applied = fmt.Sprintf("can-core and the site were replaced with %s, but THE UPGRADE IS NOT COMPLETE", res.Target)
	case res.Modules == modulesNotChecked:
		applied += ". Modules were not checked"
	}
	fmt.Fprintf(out, "\n%s.\n%s\n", applied, back)
	flushWarnings()
	if incomplete != nil {
		return t.fail(fmt.Errorf("the platform was replaced, but the upgrade is not complete: %w", incomplete))
	}
	if err := t.store.Mutate(func(s *provider.State) error {
		s.Upgrades[len(s.Upgrades)-1].FinishedAt = lifecycle.now().UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		return t.fail(err)
	}
	res.Upgraded = true
	return nil
}

// What upgradeResult.Modules says.
const (
	modulesOK         = "ok" // nothing failed or left to do; some may wait for approval
	modulesFailed     = "failed"
	modulesPending    = "pending"
	modulesUnknown    = "unknown"
	modulesNotChecked = "not-checked"
)

// checkModules waits for can-core to finish with the modules and says what came of them. A nil
// error means none failed and none is left to do; an upgrade held for approval is neither.
//
// The plan cannot show a failure: it is made by a new process, which knows nothing of the running
// can-core's retries, so a failed upgrade is just a step still to do. can-core's records can.
func (t *target) checkModules(ctx context.Context, out io.Writer, f *upgradeFlags, p *upgradePrep, res *upgradeResult) error {
	plan, pending, planErr := converge(ctx, p.kube, p.options.CompanyYAML, f.stack.moduleWait)
	_, held := reconcile.SplitHeld(plan.Actions)
	printActions(out, "planned", held)
	for _, a := range held {
		if a.Held == reconcile.HeldApproval {
			res.Warnings = append(res.Warnings, fmt.Sprintf("module %q: its upgrade is HELD for your approval and it keeps running as before. Two ways out: %s", a.Module, reconcile.WaysOut))
		}
	}
	if ctx.Err() != nil {
		res.Modules = modulesUnknown
		return errors.New("interrupted while waiting for the modules: check `can status`")
	}
	problems, problemsErr := launch.ModuleProblems(ctx, p.kube)
	res.Warnings = append(res.Warnings, launch.ProblemWarnings(problems)...)
	var failed []string
	for _, m := range problems {
		if m.Failed() {
			failed = append(failed, m.ID)
		}
	}
	for _, a := range pending {
		res.Warnings = append(res.Warnings, fmt.Sprintf("module %q is not done yet (%s: %s): check `can status`", a.Module, a.Kind, a.Reason))
	}
	switch {
	case len(failed) > 0:
		res.Modules = modulesFailed
		return fmt.Errorf("the last install or upgrade of these modules failed, and can-core retries: %s (`can status`)", strings.Join(failed, ", "))
	case planErr != nil:
		res.Modules = modulesUnknown
		return fmt.Errorf("can-core could not be asked what is left to do with the modules (%w): check `can status`", planErr)
	case problemsErr != nil:
		res.Modules = modulesUnknown
		return fmt.Errorf("can-core could not be asked which modules failed (%w): check `can status`", problemsErr)
	case len(pending) > 0:
		res.Modules = modulesPending
		var ids []string
		for _, a := range pending {
			ids = append(ids, a.Module)
		}
		return fmt.Errorf("after %s can-core is not done with: %s (`can status`)", f.stack.moduleWait, strings.Join(ids, ", "))
	}
	res.Modules = modulesOK
	if err := notAppliedError(held); err != nil {
		return fmt.Errorf("not everything in company.yaml is in effect:\n%w", err)
	}
	return nil
}
