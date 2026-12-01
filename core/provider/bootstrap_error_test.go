package provider

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestBootstrapErrorNamesTheStepAndCause(t *testing.T) {
	exit := errors.New("ssh host: exit status 1")
	at := func(step string) string { return "at step " + step + " (bash " + bootstrapPath + "): " + exit.Error() }
	for name, c := range map[string]struct{ log, want string }{
		// What the acceptance journey saw when GitHub refused the installer's download.
		"installer": {
			"CAN_STEP: k3s\n[INFO]  Downloading hash https://example.invalid/sums\n[ERROR]  Download failed\nCAN_ERROR: the k3s installer failed\n",
			at("k3s") + ": [ERROR]  Download failed",
		},
		"script": {
			"CAN_STEP: images\nCAN_ERROR: checksum mismatch for x.tar\n",
			at("images") + ": CAN_ERROR: checksum mismatch for x.tar",
		},
		"unmarked": {
			"CAN_STEP: firewall\nE: Could not get lock /var/lib/dpkg/lock-frontend\n\n",
			at("firewall") + ": E: Could not get lock /var/lib/dpkg/lock-frontend",
		},
		"no output": {"", "bootstrap failed (bash " + bootstrapPath + "): " + exit.Error()},
	} {
		err := bootstrapError(c.log, exit)
		if !strings.HasSuffix(err.Error(), c.want) || !errors.Is(err, exit) {
			t.Errorf("%s: got %q, want it to end %q", name, err, c.want)
		}
	}
	if got := bootstrapError(strings.Repeat("é", maxCause), exit).Error(); len(got) > maxCause+150 || !strings.HasSuffix(got, "...") {
		t.Errorf("a long line must be cut: %q", got)
	}
}

// An installer error that a retry dealt with must not be given as the cause of what failed later.
// The log comes from the script's own retry helper, so a reworded warning fails here.
func TestBootstrapErrorForgetsARetriedDownload(t *testing.T) {
	exit := errors.New("ssh host: exit status 1")
	installer := flaky("1", "1", "[ERROR]  Download failed")
	retried, _, runErr := runRetry(t, "cat >\"$DIR/installer\" <<'END'\n"+installer+"\nEND",
		`echo "CAN_STEP: k3s"; curl; install_k3s "$DIR/installer" "$DIR/log"`)
	if runErr != nil || !strings.Contains(retried, "[ERROR]  Download failed") || !strings.Contains(retried, installerRetry) {
		t.Fatalf("%v\n%s", runErr, retried)
	}
	for name, c := range map[string]struct{ after, want string }{
		"node not ready": {"CAN_STEP: ready\nCAN_ERROR: node did not become Ready\n", "CAN_ERROR: node did not become Ready"},
		"image checksum": {"CAN_ERROR: checksum mismatch for x.tar\n", "CAN_ERROR: checksum mismatch for x.tar"},
		"unmarked":       {"CAN_STEP: node-firewall\nError: Could not process rule\n", "Error: Could not process rule"},
		"same step":      {"Job for k3s.service failed\n" + installerFailed + "\n", installerFailed},
	} {
		got := bootstrapError(retried+c.after, exit).Error()
		if !strings.HasSuffix(got, ": "+c.want) || strings.Contains(got, "Download failed") {
			t.Errorf("%s: got %q, want it to end %q", name, got, c.want)
		}
	}
	// Without a retry in between, a later CAN_ERROR still wins over an earlier [ERROR].
	got := bootstrapError("CAN_STEP: k3s\n[ERROR]  something minor\nCAN_ERROR: node did not become Ready\n", exit).Error()
	if !strings.HasSuffix(got, ": CAN_ERROR: node did not become Ready") {
		t.Errorf("got %q", got)
	}
}

func TestBootstrapErrorIsPrintableAndBounded(t *testing.T) {
	got := bootstrapError(printable("CAN_STEP: k3s\x1b]0;x\a\n\x1b[31m[ERROR]\x1b[0m\tbad\x00 thing\u202e\r\n"+installerFailed+"\n"), errors.New("exit")).Error()
	if want := "bootstrap failed at step k3s (bash " + bootstrapPath + "): exit: [ERROR] bad thing"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got = bootstrapError("CAN_STEP: "+strings.Repeat("s", 5000)+"\nboom\n", errors.New("exit")).Error()
	if len(got) > 200 || !strings.Contains(got, strings.Repeat("s", maxStep)+"... (bash") {
		t.Errorf("a long step name must be cut: %q", got)
	}
}

func TestSSHCreateBootstrapFailureIsExplainedAndRedacted(t *testing.T) {
	// The secret straddles the cut: it must be redacted before the line is shortened.
	const secret = "hunter2-very-secret-value"
	line := "CAN_ERROR: " + strings.Repeat("x", maxCause-20) + secret
	exit := errors.New("ssh 192.0.2.1: exit status 1")
	r := newFakeRunner(
		fakeRule{contains: "bash " + bootstrapPath, out: "CAN_STEP: k3s\n" + line + "\n", err: exit},
		fakeRule{contains: "uid=", out: probeGood},
	)
	deps := testDeps(r)
	deps.Redactor.Add(secret)
	spec := Spec{Dir: t.TempDir(), Options: map[string]any{"host": "192.0.2.1"}}
	err := (&SSH{deps}).Create(context.Background(), spec, NewStore(spec.Dir), io.Discard)
	if err == nil || !errors.Is(err, exit) || !strings.Contains(err.Error(), "at step k3s") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("secret in the error: %v", err)
	}
}
