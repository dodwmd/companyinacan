package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/canbin"
	"github.com/dodwmd/companyinacan/core/launch"
	"github.com/dodwmd/companyinacan/core/provider"
)

const upCompany = "schema: 1\nname: Acme Co\ndomain: acme.example\nprovider:\n  type: ssh\n  options:\n    host: 203.0.113.7\nmodules:\n  forms: {}\n"

// upgradeKube is a running company. It logs every call, in order, into log (shared with the host).
type upgradeKube struct {
	log                    *[]string
	stamp                  string // annotations of the can-core Deployment, as JSON members
	available              string
	restore, dump, plan    string
	rolloutErr, dumpFailed error
}

func (k *upgradeKube) Run(_ context.Context, _ []byte, args ...string) (string, error) {
	line := strings.Join(args, " ")
	*k.log = append(*k.log, "kubectl "+line)
	switch {
	case strings.Contains(line, "get deploy can-core --ignore-not-found -o json"):
		return `{"metadata":{"annotations":{` + k.stamp + `}},"status":{"availableReplicas":` + k.available + `}}`, nil
	case strings.Contains(line, "get configmap company"):
		return upCompany, nil
	case strings.Contains(line, "get deploy site"):
		return "1", nil
	case strings.Contains(line, "get configmap site-content"):
		return strings.Repeat("b", 64), nil
	case strings.Contains(line, "restore status"):
		return k.restore, nil
	case strings.Contains(line, "dump-request"):
		return k.dump, k.dumpFailed
	case strings.Contains(line, "modules plan"):
		return k.plan, nil
	case strings.Contains(line, "modules problems"):
		return "[]", nil
	case strings.Contains(line, "rollout status deploy/can-core"):
		return "", k.rolloutErr
	}
	return "", nil
}

type upgradeHost struct {
	*canHost
	log              *[]string
	free             string
	timer            string
	verify, snaps    string
	backupErr, verib error
}

func (h *upgradeHost) Run(ctx context.Context, script string) (string, error) {
	first, _, _ := strings.Cut(script, "\n")
	switch {
	case strings.HasPrefix(script, "# can: upgrade disk"):
		return "CAN_DISK /var/lib/rancher " + h.free + "\nCAN_DISK /var/lib/can " + h.free + "\nCAN_DISK /usr/local/bin " + h.free + "\n", nil
	case strings.Contains(script, "CAN_TIMER_OK"):
		return h.timer + "\n", nil
	case strings.HasPrefix(script, "# can: upgrade"):
		*h.log = append(*h.log, "host "+first)
		switch first {
		case "# can: upgrade backup":
			return "", h.backupErr
		case "# can: upgrade verify":
			return h.verify, h.verib
		default:
			return h.snaps, nil
		}
	case strings.Contains(script, "LAST-RUN"):
		return "", nil
	case strings.HasPrefix(script, "install -d"):
		return "", nil
	case strings.Contains(script, "can-bootstrap") || strings.Contains(script, "ufw") || strings.Contains(script, "iptables"):
		return "", nil
	}
	return h.canHost.Run(ctx, script)
}

type fakeSource struct{}

func (fakeSource) Binary(context.Context, string) (canbin.Binary, error) {
	return canbin.Binary{Data: []byte("v1"), Origin: "a test"}, nil
}
func (fakeSource) Available() error       { return nil }
func (fakeSource) Identity() canbin.Build { return canbin.Build{Version: version, Commit: "abc123"} }

type noLoader struct{}

func (noLoader) Load(context.Context, launch.ImageSet, func(string)) error { return nil }

type upgradeFixture struct {
	dir  string
	log  []string
	kube *upgradeKube
	host *upgradeHost
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	dir, r := setup(t)
	f := &upgradeFixture{dir: dir}
	f.kube = &upgradeKube{
		log: &f.log, available: "1", restore: "normal",
		stamp: `"can.dev/installed-version":"dev","can.dev/installed-commit":"abc123","can.dev/schema-high":"1"`,
		dump:  "dump run 20261201T020000Z-aabbccdd complete\n",
		plan:  `{"actions":[]}`,
	}
	f.host = &upgradeHost{
		canHost: &canHost{cliRunner: r}, log: &f.log, free: "20000000", timer: "CAN_TIMER_OK",
		verify: `{"snapshot":"5nap","check_ok":true}`,
		snaps:  `[{"id":"5nap","tags":["can","run-20261201T020000Z-aabbccdd"]}]`,
	}
	useLifecycle(t, func() provider.Deps {
		return provider.Deps{Runner: func(provider.Target) provider.Runner { return f.host }}
	}, goodResolver())
	lifecycle.lookPath = func(string) (string, error) { return "/usr/bin/kubectl", nil }
	lifecycle.access = func(context.Context, provider.Target) (func(), error) { return func() {}, nil }
	lifecycle.kube = func(string, string) launch.Kube { return f.kube }
	oldSource, oldLoader := newCanSource, upgradeLoader
	newCanSource = func(string, launch.ImageSet) canSource { return fakeSource{} }
	upgradeLoader = func(provider.Runner) launch.ImageLoader { return noLoader{} }
	moduleWaitSleep = func(context.Context, time.Duration) {}
	t.Cleanup(func() { newCanSource, upgradeLoader, moduleWaitSleep = oldSource, oldLoader, nil })
	store := provider.NewStore(dir)
	if err := store.Mutate(func(s *provider.State) error {
		s.Provider, s.Server = "ssh", &provider.ServerState{IP: "203.0.113.7"}
		s.Launch = &provider.LaunchState{Phases: map[string]string{"ready": "x"}, BackupInstalled: true, BackupVersion: launch.BackupInstallVersion}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *upgradeFixture) run(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	args := append([]string{"upgrade", f.dir, "--images-from", testImagesDir2, "--modules-dir", "../../modules"}, extra...)
	code, out, errs := run(t, args...)
	return code, out + errs
}

func (f *upgradeFixture) index(sub string) int {
	for i, l := range f.log {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

// changed reports whether anything that alters the server was run.
func (f *upgradeFixture) changed() bool {
	return f.index("apply -f -") >= 0 || f.index("rollout restart") >= 0 || f.host.installed != ""
}

func (f *upgradeFixture) state(t *testing.T) *provider.State {
	t.Helper()
	s, err := provider.NewStore(f.dir).Load()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantAll(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func TestUpgradePlanChangesNothing(t *testing.T) {
	f := newUpgradeFixture(t)
	code, out := f.run(t, "--plan")
	if code != ExitOK {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "installed: dev (abc123)", "[ok  ] version", "[ok  ] backup", "verify the new snapshot", "No automatic rollback")
	if f.changed() || f.index("dump-request") >= 0 || f.index("host # can: upgrade") >= 0 || f.state(t).Upgrade != nil {
		t.Fatalf("--plan acted:\n%s", strings.Join(f.log, "\n"))
	}
}

func TestUpgradeNeedsYes(t *testing.T) {
	f := newUpgradeFixture(t)
	if code, out := f.run(t); code != ExitUsage || f.changed() || f.index("dump-request") >= 0 {
		t.Fatalf("code=%d %s", code, out)
	}
}

func TestUpgradeBacksUpAndVerifiesBeforeItChangesAnything(t *testing.T) {
	f := newUpgradeFixture(t)
	code, out := f.run(t, "--yes")
	if code != ExitOK {
		t.Fatalf("code=%d %s\n%s", code, out, strings.Join(f.log, "\n"))
	}
	wantAll(t, out, "snapshot 5nap verified", "docs/upgrading.md")
	dump, backupRun, verify, apply := f.index("dump-request"), f.index("host # can: upgrade backup"), f.index("host # can: upgrade verify"), f.index("apply -f -")
	if dump < 0 || dump >= backupRun || backupRun >= verify || verify >= apply {
		t.Fatalf("order: dump %d backup %d verify %d apply %d", dump, backupRun, verify, apply)
	}
	if f.index("modules approve") >= 0 {
		t.Fatal("an upgrade must not approve anything")
	}
	u := f.state(t).Upgrade
	if u == nil || u.Snapshot != "5nap" || u.FinishedAt == "" || f.host.installed == "" {
		t.Fatalf("%+v installed=%q", u, f.host.installed)
	}
}

// Every reason to stop leaves the server as it was.
func TestUpgradeBlockedChangesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(f *upgradeFixture)
		args []string
		want string
	}{
		"newer database": {set: func(f *upgradeFixture) { f.kube.stamp = `"can.dev/schema-high":"9999"` }, args: []string{"--allow-unknown-version"}, want: "downgrade refused"},
		"no record":      {set: func(f *upgradeFixture) { f.kube.stamp = "" }, want: "--allow-unknown-version"},
		"unhealthy":      {set: func(f *upgradeFixture) { f.kube.available = "0" }, want: "starts from a working company"},
		"restoring":      {set: func(f *upgradeFixture) { f.kube.restore = "restoring abc" }, want: "middle of a restore"},
		"full disk":      {set: func(f *upgradeFixture) { f.host.free = "1000" }, want: "MiB wanted"},
		"no timer":       {set: func(f *upgradeFixture) { f.host.timer = "CAN_TIMER_MISSING" }, want: "--without-backup"},
		"backup warning": {set: func(f *upgradeFixture) { f.kube.dump += "WARNING: module \"x\": DATABASE IS NOT BACKED UP\n" }, want: "--accept-backup-warnings"},
		"dumps fail":     {set: func(f *upgradeFixture) { f.kube.dumpFailed = errors.New("boom") }, want: "did not produce the dumps"},
		"backup fails":   {set: func(f *upgradeFixture) { f.host.backupErr = errors.New("exit 20") }, want: "backup on the server failed"},
		"verify fails":   {set: func(f *upgradeFixture) { f.host.verib = errors.New("exit 1") }, want: "did not pass"},
		"not verified":   {set: func(f *upgradeFixture) { f.host.verify = `{"snapshot":"5nap","check_ok":false}` }, want: "good snapshot"},
		"another run's":  {set: func(f *upgradeFixture) { f.host.snaps = `[]` }, want: "is not the one of dump run"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeFixture(t)
			tc.set(f)
			code, out := f.run(t, append([]string{"--yes"}, tc.args...)...)
			if code != ExitFailure {
				t.Fatalf("code=%d %s", code, out)
			}
			wantAll(t, out, tc.want)
			if f.changed() || f.state(t).Upgrade != nil {
				t.Fatalf("something changed:\n%s", strings.Join(f.log, "\n"))
			}
		})
	}
}

func TestUpgradeWithBackupsOffNeedsToBeToldSo(t *testing.T) {
	f := newUpgradeFixture(t)
	f.host.timer = "CAN_TIMER_MISSING"
	if err := provider.NewStore(f.dir).Mutate(func(s *provider.State) error { s.Launch.BackupInstalled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "--yes"); code != ExitFailure || !strings.Contains(out, "backups are off") || f.changed() {
		t.Fatalf("code=%d %s", code, out)
	}
	code, out := f.run(t, "--yes", "--without-backup")
	if code != ExitOK || f.index("dump-request") >= 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "to go back: none was taken")
}

func TestUpgradeResumeKeepsTheFirstSnapshot(t *testing.T) {
	f := newUpgradeFixture(t)
	f.kube.rolloutErr = errors.New("timed out")
	code, out := f.run(t, "--yes")
	if code != ExitFailure {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "run `can upgrade` again", "to go back: snapshot 5nap")
	if u := f.state(t).Upgrade; u == nil || u.FinishedAt != "" || u.Snapshot != "5nap" {
		t.Fatalf("%+v", u)
	}

	// can-core is now down: it cannot dump, and the first snapshot stands.
	f.kube.rolloutErr, f.kube.available, f.log = nil, "0", nil
	code, out = f.run(t, "--yes")
	if code != ExitOK || f.index("dump-request") >= 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "resuming the upgrade", "no new backup", "to go back: snapshot 5nap")
	if u := f.state(t).Upgrade; u.Snapshot != "5nap" || u.FinishedAt == "" {
		t.Fatalf("%+v", u)
	}
}

func TestUpgradeLeavesHeldModulesHeld(t *testing.T) {
	f := newUpgradeFixture(t)
	f.kube.plan = `{"actions":[{"kind":"upgrade","module":"forms","reason":"manifest changed","widens":["new permission x"],"held":"approval","approval":"0123456789abcdef"}]}`
	code, out := f.run(t, "--yes")
	if code != ExitOK || f.index("modules approve") >= 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "waiting for approval: upgrade: forms", "HELD for your approval")
}

func TestUpgradeFailsWhenAModuleUpgradeFailed(t *testing.T) {
	f := newUpgradeFixture(t)
	f.kube.plan = `{"actions":[{"kind":"upgrade","module":"forms","reason":"manifest changed","held":"retry"}]}`
	code, out := f.run(t, "--yes")
	if code != ExitFailure {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, "the platform was upgraded, but the upgrade of these modules failed", "forms")
}

func TestUpgradeSaysWhichModulesAreNotDone(t *testing.T) {
	f := newUpgradeFixture(t)
	f.kube.plan = `{"actions":[{"kind":"upgrade","module":"forms","reason":"manifest changed"}]}`
	code, out := f.run(t, "--yes", "--module-wait", "1m")
	if code != ExitOK {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, `module "forms" is not done yet`)
}

func TestUpgradeNeedsADeployedCompany(t *testing.T) {
	dir, _ := setup(t)
	code, _, errs := run(t, "upgrade", dir, "--yes", "--images-from", testImagesDir2, "--modules-dir", "../../modules")
	if code != ExitFailure || !strings.Contains(errs, "run `can up`") {
		t.Fatalf("code=%d %s", code, errs)
	}
}
