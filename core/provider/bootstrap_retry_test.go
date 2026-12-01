package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runRetry runs the retry helpers of the generated bootstrap script with the script's shell
// options, a fake curl and a fake sleep that only records the pauses.
func runRetry(t *testing.T, curl, call string) (out, pauses string, err error) {
	t.Helper()
	bash, lookErr := exec.LookPath("bash")
	if lookErr != nil {
		t.Skip("bash not installed")
	}
	s, bootErr := Bootstrap(fullOpts())
	if bootErr != nil {
		t.Fatal(bootErr)
	}
	from, to := strings.Index(s, "DOWNLOAD_ATTEMPTS="), strings.Index(s, `if [ "$(id -u)"`)
	if from < 0 || to < from {
		t.Fatal("retry helpers not found in the script")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"curl": curl, "sleep": `echo "$1" >>"$DIR/pauses"`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // test
			t.Fatal(err)
		}
	}
	script := "set -euo pipefail\nK3S_VERSION=v1.33.5+k3s1\nwarn() { echo \"CAN_WARN: $1\"; }\n" + s[from:to] + call + "\n"
	cmd := exec.Command(bash, "-c", script) //nolint:gosec // test
	cmd.Env = append(os.Environ(), "DIR="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
	b, err := cmd.CombinedOutput()
	p, _ := os.ReadFile(filepath.Join(dir, "pauses")) //nolint:gosec // test
	return string(b), strings.Join(strings.Fields(string(p)), " "), err
}

// flaky is the start of a script that fails its first n runs with the given status and message.
func flaky(n, status, message string) string {
	return `echo x >>"$DIR/runs"
if [ "$(wc -l <"$DIR/runs")" -le ` + n + ` ]; then echo "` + message + `"; exit ` + status + `; fi
`
}

func TestBootstrapDownloadRetries(t *testing.T) {
	const call = `download "$DIR/out" https://example.invalid/secret-token x.tar; echo "got $(cat "$DIR/out")"`
	// curl is called as: curl -fsSL -o DEST URL
	out, pauses, err := runRetry(t, flaky("2", "22", "curl: (22) error: 618")+`echo data >"$3"`, call)
	if err != nil || !strings.Contains(out, "got data") || pauses != "5 20" {
		t.Fatalf("%v pauses=%q\n%s", err, pauses, out)
	}
	if strings.Contains(out, "secret-token") {
		t.Errorf("the URL, which may carry a credential, was printed:\n%s", out)
	}

	out, pauses, err = runRetry(t, "exit 22", call)
	if err == nil || pauses != "5 20 45 80" || !strings.Contains(out, "CAN_ERROR: download of x.tar failed 5 times") || strings.Contains(out, "got ") {
		t.Fatalf("a download that keeps failing must stop the run: %v pauses=%q\n%s", err, pauses, out)
	}
}

func TestBootstrapDownloadDoesNotRetryAClientError(t *testing.T) {
	const call = `download "$DIR/out" https://example.invalid/x x.tar; echo reached-the-end`
	// curl -w '%{http_code}' prints the status on standard output, also when -f makes it fail.
	for status, final := range map[string]bool{"404": true, "403": true, "410": true, "408": false, "429": false, "500": false, "000": false} {
		out, pauses, err := runRetry(t, "printf "+status+"; exit 22", call)
		want := "5 20 45 80"
		if final {
			want = ""
		}
		if err == nil || pauses != want || strings.Contains(out, "reached-the-end") {
			t.Errorf("%s: %v pauses=%q\n%s", status, err, pauses, out)
		}
		if final && !strings.Contains(out, "CAN_ERROR: download of x.tar failed with HTTP status "+status) {
			t.Errorf("%s: %s", status, out)
		}
	}
}

func TestBootstrapRetriesTheInstallerOnlyForDownloads(t *testing.T) {
	// The fake curl writes the installer that install_k3s then runs with sh.
	run := func(installer string) (string, string, error) {
		return runRetry(t, "cat >\"$DIR/installer\" <<'END'\n"+installer+"\nEND",
			`curl; install_k3s "$DIR/installer" "$DIR/log"; echo reached-the-end`)
	}

	out, pauses, err := run(flaky("2", "1", "[ERROR]  Download failed") + `echo "version $INSTALL_K3S_VERSION"`)
	if err != nil || pauses != "5 20" || !strings.Contains(out, "version v1.33.5+k3s1") || !strings.Contains(out, "reached-the-end") {
		t.Fatalf("%v pauses=%q\n%s", err, pauses, out)
	}

	out, pauses, err = run(`echo "[ERROR]  Download failed"; exit 1`)
	if err == nil || pauses != "5 20 45 80" || strings.Contains(out, "reached-the-end") {
		t.Fatalf("%v pauses=%q\n%s", err, pauses, out)
	}

	for _, msg := range []string{"[ERROR]  Download sha256 does not match", "Job for k3s.service failed"} {
		out, pauses, err = run(`echo "` + msg + `" >&2; exit 1`)
		if err == nil || pauses != "" || strings.Count(out, msg) != 1 {
			t.Errorf("%q must fail at once: %v pauses=%q\n%s", msg, err, pauses, out)
		}
	}
}
