package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestResticPinsAreRealDigests(t *testing.T) {
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for arch, sum := range ResticSHA256 {
		if !hex64.MatchString(sum) {
			t.Errorf("%s: %q is not a sha256", arch, sum)
		}
	}
	if len(ResticSHA256) != 2 {
		t.Errorf("want amd64 and arm64 pins, got %v", ResticSHA256)
	}
}

// runInstall runs the host tool script with a PATH holding only the given fakes plus the real
// shell utilities, installing into a temp dir.
func runInstall(t *testing.T, fakes map[string]string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil { //nolint:gosec // test
		t.Fatal(err)
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // test
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-c", HostToolsScript(filepath.Join(dir, "restic"))) //nolint:gosec // test
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return dir, string(out), err
}

func TestHostToolsKeepANewEnoughRestic(t *testing.T) {
	_, out, err := runInstall(t, map[string]string{
		"restic":  `echo "restic 0.18.0 compiled with go1.24 on linux/amd64"`,
		"sqlite3": `exit 0`,
		"curl":    `echo "curl must not run" >&2; exit 1`,
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestHostToolsRefuseADownloadWithTheWrongDigest(t *testing.T) {
	dir, out, err := runInstall(t, map[string]string{
		"restic":  `echo "restic 0.14.0 compiled"`,
		"sqlite3": `exit 0`,
		"curl":    `while [ $# -gt 1 ]; do if [ "$1" = -o ]; then echo evil >"$2"; fi; shift; done`,
	})
	if err == nil || !strings.Contains(out, "checksum") {
		t.Fatalf("a download with the wrong digest must fail: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "restic")); err == nil {
		t.Fatal("nothing may be installed after a digest mismatch")
	}
}

// downloadFakes is a server that needs restic. curl fails the first `failures` times as GitHub
// release downloads do; sleep only records the pauses.
func downloadFakes(log string, failures int) map[string]string {
	return map[string]string{
		"restic":  `echo "restic 0.14.0 compiled"`,
		"sqlite3": `exit 0`,
		"sleep":   `echo "$1" >>'` + log + `/pauses'`,
		"bzip2":   `echo binary`,
		"curl": `echo x >>'` + log + `/runs'
if [ "$(wc -l <'` + log + `/runs')" -le ` + strconv.Itoa(failures) + ` ]; then echo "curl: (22) The requested URL returned error: 618" >&2; exit 22; fi
while [ $# -gt 1 ]; do if [ "$1" = -o ]; then echo data >"$2"; fi; shift; done`,
	}
}

func words(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // test
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func TestHostToolsRetryAFailedDownload(t *testing.T) {
	log := t.TempDir()
	fakes := downloadFakes(log, 2)
	fakes["sha256sum"] = `exit 0` // the fake content cannot match the pin
	dir, out, err := runInstall(t, fakes)
	if err != nil || words(t, filepath.Join(log, "pauses")) != "5 20" {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "restic")); err != nil {
		t.Fatalf("restic was not installed: %v\n%s", err, out)
	}
}

func TestHostToolsGiveUpOnADownloadThatKeepsFailing(t *testing.T) {
	log := t.TempDir()
	dir, out, err := runInstall(t, downloadFakes(log, 100))
	if err == nil || !strings.Contains(out, "CAN_NO_RESTIC: download of restic "+ResticVersion+" failed 5 times") {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := words(t, filepath.Join(log, "runs")); got != "x x x x x" {
		t.Errorf("want 5 attempts, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "restic")); err == nil {
		t.Fatal("nothing may be installed")
	}
}

func TestHostToolsDoNotRetryAClientError(t *testing.T) {
	for status, runs := range map[string]string{"404": "x", "403": "x", "408": "x x x x x", "429": "x x x x x", "503": "x x x x x"} {
		log := t.TempDir()
		fakes := downloadFakes(log, 0)
		// curl -w '%{http_code}' prints the status on standard output, also when -f makes it fail.
		fakes["curl"] = `echo x >>'` + log + `/runs'; printf ` + status + `; exit 22`
		_, out, err := runInstall(t, fakes)
		if got := words(t, filepath.Join(log, "runs")); err == nil || got != runs || !strings.Contains(out, "CAN_NO_RESTIC: download of restic") {
			t.Errorf("%s: %v attempts %q\n%s", status, err, got, out)
		}
	}
}

func TestHostToolsDoNotRetryAWrongDigest(t *testing.T) {
	log := t.TempDir()
	_, out, err := runInstall(t, downloadFakes(log, 0))
	if err == nil || !strings.Contains(out, "checksum mismatch") || words(t, filepath.Join(log, "runs")) != "x" {
		t.Fatalf("%v\n%s", err, out)
	}
}
