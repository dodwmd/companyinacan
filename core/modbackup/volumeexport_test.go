package modbackup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/exportfmt"
)

// truncates empties a file as soon as the archive is first written to: after the file's size was
// taken and before its bytes are read.
type truncates struct {
	path string
	bytes.Buffer
}

func (w *truncates) Write(p []byte) (int, error) {
	if err := os.Truncate(w.path, 0); err != nil {
		return 0, err
	}
	return w.Buffer.Write(p)
}

// A file that shrinks while it is copied fails the export; it is not padded out with zeros.
func TestExportVolumeFailsOnAShrinkingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "upload")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &truncates{path: path}
	var m ModuleExport
	if err := exportVolume(context.Background(), exportfmt.NewArchive(w, time.Unix(0, 0)), dir, ".", &m); err == nil {
		t.Fatalf("reported success: %d file(s), %d bytes", m.Files, m.FileBytes)
	}
}
