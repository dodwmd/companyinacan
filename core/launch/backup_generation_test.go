package launch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/provider"
)

// shHost runs the host probe in a local shell; the probe only reads the script it is given.
type shHost struct{ provider.Runner }

func (shHost) Run(ctx context.Context, script string) (string, error) {
	out, err := exec.CommandContext(ctx, "sh", "-c", script).Output()
	return string(out), err
}

func TestBackupScriptOutdatedAsksTheScript(t *testing.T) {
	s := backup.DefaultSettings()
	s.ScriptPath = filepath.Join(t.TempDir(), "can-backup")
	generated := backup.GenerateScript(&backup.Plan{}, backup.DefaultSettings())
	record := func(v int) *provider.State {
		return &provider.State{Launch: &provider.LaunchState{BackupInstalled: true, BackupVersion: v}}
	}
	none := &provider.State{}
	for _, c := range []struct {
		name, script string
		state        *provider.State
		want         bool
	}{
		// `can backup install` on the server: the record stays old, or there is none
		{"current script, old record", generated, record(1), false},
		{"current script, no record", generated, none, false},
		{"older script, current record", backup.GenerationMarker + "1\n", record(BackupInstallVersion), true},
		{"older script, no record", backup.GenerationMarker + "1\n", none, true},
		{"no generation, no record", "#!/bin/sh\n", none, true},
		{"no generation, current record", "#!/bin/sh\n", record(BackupInstallVersion), false},
		{"no script, no record", "", none, false},
		{"no script, old record", "", record(1), true},
	} {
		_ = os.Remove(s.ScriptPath)
		if c.script != "" {
			if err := os.WriteFile(s.ScriptPath, []byte(c.script), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := BackupScriptOutdated(context.Background(), shHost{}, s, c.state); got != c.want {
			t.Errorf("%s: outdated = %v", c.name, got)
		}
	}
}

func TestUpJudgesTheBackupScriptOnTheServer(t *testing.T) {
	warned := func(t *testing.T, generation string, st *provider.LaunchState) bool {
		t.Helper()
		k := &fakeKube{rules: []kubeRule{{contains: "admin bootstrap", out: bootstrapOut}}}
		o, d, _ := newStack(t, k, &fakeLoader{})
		d.Host = &hostFake{out: map[string]string{"CAN_BACKUP_GEN": "CAN_BACKUP_GEN " + generation + "\n"}}
		if err := d.Store.Mutate(func(s *provider.State) error { s.Launch = st; return nil }); err != nil {
			t.Fatal(err)
		}
		res, err := Run(context.Background(), o, d)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(res.Warnings, "\n"), "installed by an older version")
	}
	if warned(t, "7", &provider.LaunchState{BackupInstalled: true}) {
		t.Error("warned although `can backup install` rewrote the script")
	}
	if !warned(t, "1", &provider.LaunchState{}) {
		t.Error("no warning for an older script this directory did not install")
	}
}

// A script rewritten on the server by an older `can` is replaced, whatever the record says.
func TestOlderScriptOnTheServerIsRedone(t *testing.T) {
	k := &fakeKube{rules: []kubeRule{{contains: "admin bootstrap", out: bootstrapOut}}}
	o, d, _ := newStack(t, k, &fakeLoader{})
	h := &hostFake{out: map[string]string{"cat /etc/can/backup.d/restic.password": "hostpw-0123456789abcdef\n", "CAN_BACKUP_GEN": "CAN_BACKUP_GEN 1\n"}}
	d.Host = h
	o.Backup = backupInstall(t, o)
	if err := d.Store.Mutate(func(s *provider.State) error {
		s.Launch = &provider.LaunchState{BackupInstalled: true, BackupVersion: BackupInstallVersion, KitShown: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), o, d); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.copied["/usr/local/sbin/can-backup"]; !ok {
		t.Fatal("the older script was left in place")
	}
}
