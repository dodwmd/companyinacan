package cli

import (
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/provider"
)

func TestRestoreSaysToMakeNewWebhookSecrets(t *testing.T) {
	out := restoreDone("co")
	for _, want := range []string{"restore complete", "can up` in co", "make a new secret for each webhook", "BEFORE switching it on"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// The script on the server decides, not the record: `can backup install` does not write the record.
func TestUpgradeJudgesTheBackupScriptOnTheServer(t *testing.T) {
	const older = "backup script on the server is from an older version"
	f := newUpgradeFixture(t)
	f.host.generation = "1"
	if _, out := f.run(t, "--plan"); !strings.Contains(out, older) {
		t.Errorf("no warning for an older script:\n%s", out)
	}
	if err := provider.NewStore(f.dir).Mutate(func(s *provider.State) error { s.Launch.BackupVersion = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	f.host.generation = "7"
	if _, out := f.run(t, "--plan"); strings.Contains(out, older) {
		t.Errorf("warned although the script is current:\n%s", out)
	}
}
