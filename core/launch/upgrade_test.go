package launch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/provider"
)

func TestDirection(t *testing.T) {
	st := func(v, c string, s int) Stamp { return Stamp{Version: v, Commit: c, Schema: s} }
	for _, tc := range []struct {
		name               string
		installed, target  Stamp
		downgrade, unknown bool
	}{
		{"newer release", st("v1.2.0", "a", 5), st("v1.3.0", "b", 6), false, false},
		{"same release", st("v1.2.0", "a", 5), st("v1.2.0", "a", 5), false, false},
		{"release after its candidate", st("v1.2.0-rc.2", "a", 5), st("v1.2.0", "b", 5), false, false},
		{"older release", st("v1.10.0", "a", 5), st("v1.9.9", "b", 5), true, false},
		{"candidate after the release", st("v1.2.0", "a", 5), st("v1.2.0-rc.1", "b", 5), true, false},
		{"fewer migrations, newer version", st("v1.0.0", "a", 9), st("v2.0.0", "b", 8), true, false},
		{"fewer migrations, dev", st("dev", "a", 9), st("dev", "a", 8), true, false},
		{"nothing recorded", Stamp{}, st("v1.0.0", "b", 8), false, true},
		{"same checkout", st("dev", "abc123def", 8), st("dev", "abc123", 8), false, false},
		{"other checkout", st("dev", "abc123", 8), st("dev", "fff000", 8), false, true},
		// as semver "v1.2.0-3-gabc" would sort before v1.2.0, which it comes after
		{"git describe", st("v1.2.0-3-gabc1234", "abc1234", 8), st("v1.2.0", "fff000", 8), false, true},
	} {
		down, unknown := Direction(tc.installed, tc.target)
		if (down != "") != tc.downgrade || (unknown != "") != tc.unknown {
			t.Errorf("%s: downgrade=%q unknown=%q", tc.name, down, unknown)
		}
	}
}

const installedNewer = `{"metadata":{"annotations":{"can.dev/installed-version":"v9.0.0","can.dev/schema-high":"99"}}}`

func TestUpRecordsTheBuildAndNeverLowersTheSchemaMark(t *testing.T) {
	for name, existing := range map[string]string{"first install": "", "over a newer one": installedNewer} {
		k := &fakeKube{rules: []kubeRule{
			{contains: "admin bootstrap", out: bootstrapOut},
			{contains: "get deploy can-core --ignore-not-found -o json", out: existing},
		}}
		o, d, _ := newStack(t, k, &fakeLoader{})
		o.Stamp = &Stamp{Version: "v1.0.0", Commit: "abc", Schema: 18}
		res, err := Run(context.Background(), o, d)
		if err != nil {
			t.Fatal(err)
		}
		var core string
		for _, c := range k.calls {
			if strings.Contains(c.Stdin, "kind: Deployment") && strings.Contains(c.Stdin, "name: can-core") {
				core = c.Stdin
			}
		}
		mark, older := `can.dev/schema-high: "18"`, false
		if existing != "" {
			mark, older = `can.dev/schema-high: "99"`, true
		}
		if !strings.Contains(core, mark) || !strings.Contains(core, "can.dev/installed-version: v1.0.0") {
			t.Fatalf("%s: stamp missing:\n%s", name, core)
		}
		if strings.Contains(strings.Join(res.Warnings, "\n"), "THIS CAN IS OLDER") != older {
			t.Fatalf("%s: warnings %v", name, res.Warnings)
		}
	}
}

const (
	liveCore = `{"metadata":{"annotations":{"can.dev/installed-version":"v1.0.0","can.dev/installed-commit":"aaa","can.dev/schema-high":"7"}},` +
		`"spec":{"template":{"spec":{"containers":[{"env":[{"name":"CAN_COOKIE_SECURE","value":"true"},{"name":"CAN_COMPANY_NAME","value":"Live Co"},{"name":"CAN_COMPANY_DOMAIN","value":"live.example"}]}]}}},` +
		`"status":{"availableReplicas":1}}`
	liveRouting = `{"data":{"domain":"live.example","tls":"true","siteHosts":"live.example,x.sslip.io","catchAll":"false","edgeLimit":"off","edgeLimitReason":"flag"}}`
)

func liveKube() *fakeKube {
	return &fakeKube{rules: []kubeRule{
		{contains: "get deploy can-core --ignore-not-found -o json", out: liveCore},
		{contains: "get configmap company", out: "schema: 1\nname: Live Co\n"},
		{contains: "get deploy site", out: "1"},
		{contains: "get configmap site-content", out: strings.Repeat("a", 64)},
		{contains: "get helmchartconfig traefik", out: "certificatesResolvers:\n  letsencrypt:\n    acme:\n      email: ops@live.example\n"},
		{contains: "get configmap can-routing", out: liveRouting},
		{contains: "restore status", out: "normal"},
	}}
}

func TestReadLive(t *testing.T) {
	l, err := ReadLive(context.Background(), liveKube())
	if err != nil {
		t.Fatal(err)
	}
	if !l.Installed || !l.CoreAvailable || !l.SiteAvailable || !l.CookieSecure || l.Restoring || l.CompanyName != "Live Co" ||
		l.Domain != "live.example" || l.ACMEEmail != "ops@live.example" || len(l.SiteSHA256) != 64 ||
		l.Stamp != (Stamp{Version: "v1.0.0", Commit: "aaa", Schema: 7}) {
		t.Fatalf("%+v", l)
	}
	if l, err = ReadLive(context.Background(), &fakeKube{}); err != nil || l.Installed {
		t.Fatalf("an empty cluster: %+v %v", l, err)
	}
}

func TestRunUpgradeReplacesTheSoftwareOnly(t *testing.T) {
	k := liveKube()
	live, err := ReadLive(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	k.calls = nil
	l := &fakeLoader{}
	o, d, _ := newStack(t, k, l)
	o.Stamp = &Stamp{Version: "v1.1.0", Schema: 18}
	o.CompanyYAML = live.CompanyYAML
	res, err := RunUpgrade(context.Background(), o, d, live)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := phaseNames(res), "base,images,routing,core,site-image,ready"; got != want {
		t.Fatalf("phases %s, want %s", got, want)
	}
	var applied strings.Builder
	for _, c := range k.calls {
		line := strings.Join(c.Args, " ")
		for _, bad := range []string{"admin bootstrap", "reset-password", "modules approve", "delete "} {
			if strings.Contains(line, bad) {
				t.Errorf("upgrade ran %q", line)
			}
		}
		applied.WriteString(c.Stdin + "\n---\n")
	}
	all := applied.String()
	for _, want := range []string{
		"value: Live Co", "value: live.example", "ops@live.example", "can.dev/installed-version: v1.1.0",
		"siteHosts: live.example,x.sslip.io", "edgeLimitReason: flag", "can.dev/site-sha256: " + strings.Repeat("a", 64),
	} {
		if !strings.Contains(all, want) {
			t.Errorf("not applied: %q", want)
		}
	}
	// company.yaml, the site's content and the site's routes are left as they are
	for _, bad := range []string{"company.yaml: |", "\nbinaryData:\n", "kind: IngressRoute"} {
		if strings.Contains(all, bad) {
			t.Errorf("the upgrade wrote %q", bad)
		}
	}
	if st, _ := d.Store.Load(); st.Launch.Phases[PhaseReady] == "" || st.Launch.CompanySHA256 != "" || st.Launch.AdminCreated {
		t.Fatalf("%+v", st.Launch)
	}
}

func TestRunUpgradeFailureSaysHowToResume(t *testing.T) {
	k := liveKube()
	live, err := ReadLive(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	k.rules = append([]kubeRule{{contains: "rollout status deploy/can-core", err: context.DeadlineExceeded}}, k.rules...)
	o, d, _ := newStack(t, k, &fakeLoader{})
	_ = d.Store.Mutate(func(s *provider.State) error { launchOf(s).Phases[PhaseReady] = "before"; return nil })
	_, err = RunUpgrade(context.Background(), o, d, live)
	if err == nil || !strings.Contains(err.Error(), "run `can upgrade` again") || strings.Contains(err.Error(), "run `can up` again") {
		t.Fatalf("%v", err)
	}
	if st, _ := d.Store.Load(); st.Launch.Phases[PhaseReady] != "" || !st.Launch.Upgrading {
		t.Fatalf("a failed upgrade: %+v", st.Launch)
	}
}

func TestReadLiveKnowsARestoreOfADownCanCore(t *testing.T) {
	restoring := `{"spec":{"template":{"spec":{"containers":[{"image":"can-core:dev","env":[{"name":"CAN_RESTORE","value":"abc"}]}]}}},"status":{}}`
	k := &fakeKube{rules: []kubeRule{{contains: "get deploy can-core --ignore-not-found -o json", out: restoring}}}
	l, err := ReadLive(context.Background(), k)
	if err != nil || !l.Restoring || l.CoreAvailable || l.CoreImage != "can-core:dev" {
		t.Fatalf("%+v %v", l, err)
	}
	// running, and not answering that it is restoring: the setting still counts
	k.rules[0].out = strings.Replace(restoring, `"status":{}`, `"status":{"availableReplicas":1}`, 1)
	if l, err = ReadLive(context.Background(), k); err != nil || !l.CoreAvailable || !l.Restoring {
		t.Fatalf("%+v %v", l, err)
	}
}

// importFails is a server whose k3s refuses the import after the first ok ones.
type importFails struct {
	*hostFake
	ok, imports int
}

func (h *importFails) Run(_ context.Context, script string) (string, error) {
	if !strings.Contains(script, "images import") {
		return "", nil
	}
	if h.imports++; h.imports > h.ok {
		return "no space left on device", errors.New("exit 1")
	}
	return "CAN_IMAGE_OK\n", nil
}

// A load that stops half way leaves new images under the old names: going back must load the old
// ones again, although the set is the one recorded before.
func TestAPartialImageLoadForgetsWhatTheServerHeld(t *testing.T) {
	k := &fakeKube{rules: []kubeRule{{contains: "admin bootstrap", out: bootstrapOut}}}
	l := &fakeLoader{}
	o, d, _ := newStack(t, k, l)
	if _, err := Run(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	old := o.Images

	next := o
	next.Images = ImageSet{Source: SourceDir, Images: map[string]Image{}}
	dir := t.TempDir()
	for n, i := range old.Images {
		body := "newer " + n
		writeFile(t, dir, i.File, body)
		i.SHA256, i.path = sum(body), filepath.Join(dir, i.File)
		next.Images.Images[n] = i
	}
	host := &importFails{hostFake: &hostFake{}, ok: 1}
	broken := d
	broken.Loader = SSHImageLoader{Host: host}
	if _, err := RunUpgrade(context.Background(), next, broken, Live{Installed: true}); err == nil || !strings.Contains(err.Error(), "no space left") || host.imports != 2 {
		t.Fatalf("%v (%d imports)", err, host.imports)
	}
	if st, _ := d.Store.Load(); st.Launch.ImagesFingerprint != "" {
		t.Fatalf("the server is still recorded to hold %s", st.Launch.ImagesFingerprint)
	}

	if _, err := Run(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	if len(l.sets) != 2 || l.sets[1].Fingerprint() != old.Fingerprint() {
		t.Fatalf("the old images were not loaded again: %d loads", len(l.sets))
	}
}
