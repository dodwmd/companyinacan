//go:build unix

package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/exportcrypt"
)

// waitFor polls until ok, for at most ten seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func hangUp(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
}

// A closed terminal leaves neither the file nor its partial form.
func TestExportHangupLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	prev := exportKubectl
	t.Cleanup(func() { exportKubectl = prev })
	exportKubectl = func(ctx context.Context, _, _ io.Writer, _ ...string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	done := make(chan int, 1)
	go func() {
		code, _, _ := run(t, "export", "--context", "k3d-x", "--out", filepath.Join(dir, "x.tar.gz"))
		done <- code
	}()
	<-started
	hangUp(t)
	select {
	case code := <-done:
		if code != ExitFailure {
			t.Fatal(code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the export did not stop")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal("left behind:", left)
	}
}

// A signal during a decryption removes the plaintext written so far; it never had the final name.
func TestExportDecryptHangupLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	pipe, out := filepath.Join(t.TempDir(), "x.canenc"), filepath.Join(dir, "x.tar.gz")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	pass := "a long enough passphrase"
	var sealed bytes.Buffer
	w, err := exportcrypt.NewWriter(&sealed, []byte(pass))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 4<<16)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	passphrase := passFile(t, pass)
	go func() {
		code, _, _ := run(t, "export", "decrypt", pipe, "--out", out, "--passphrase-file", passphrase)
		done <- code
	}()
	feed, err := os.OpenFile(pipe, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = feed.Close() }()
	// All but the end, so that the decryption waits for more.
	if _, err := feed.Write(sealed.Bytes()[:3<<16]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "plaintext", func() bool {
		fi, err := os.Stat(out + ".partial")
		return err == nil && fi.Size() > 0
	})
	if _, err := os.Stat(out); err == nil {
		t.Fatal("incomplete plaintext has the final name")
	}
	hangUp(t)
	select {
	case code := <-done:
		if code != ExitFailure {
			t.Fatal(code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the decryption did not stop")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal("left behind:", left)
	}
}
