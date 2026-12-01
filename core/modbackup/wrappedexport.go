package modbackup

// The export of a wrapped application (specs/071-company-export): the application's own data in
// its own schema. A PostgreSQL application gives a plain SQL pg_dump (made by the Postgres image),
// a SQLite one its tables as JSON Lines and CSV, and the files of its volume are copied. Unlike
// the in-house services nobody here owns these schemas, so secrets are kept out by name: whole
// tables that hold credentials or settings are left out, and any other column that is named like a
// credential is blanked.

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/exportfmt"
)

// wrappedRules say what of a wrapped application is never exported.
type wrappedRules struct {
	// secretTables hold credentials, sessions or settings with passwords in them: their rows are
	// never exported.
	secretTables []string
	// uploads is the directory of the volume that holds what people uploaded, "." for a volume that
	// holds nothing else. Only it is copied: an application keeps its configuration (with its keys
	// and database password), sessions and caches elsewhere on the same volume.
	uploads string
	// references are columns of left-out tables that are exported nonetheless.
	references []PGReference
	note       string
}

// PGReference names the columns, an allow-list, of a PostgreSQL table whose rows the dump leaves
// out but other rows refer to by id (the id column is one of them).
type PGReference struct {
	Table   string
	Columns []string
}

// File is the name, in the work directory, of the table's rows as JSON, one object per line.
func (r PGReference) File() string { return "reference-" + r.Table + ".jsonl" }

// PGExportReferences returns the left-out tables of a module of which some columns are exported.
func PGExportReferences(module string) []PGReference { return wrapped[module].references }

var wrapped = map[string]wrappedRules{
	"analytics": {secretTables: []string{"users", "api_tokens", "sessions", "store"},
		note: "GoatCounter: its SQLite tables as they are. Accounts, API tokens and sessions are left out."},
	"newsletter": {secretTables: []string{"users", "sessions", "settings"}, uploads: ".",
		note: "Listmonk: a plain SQL pg_dump (load with psql) and the uploads. Accounts, sessions and the settings (which hold the mail relay password) are left out."},
	"support": {secretTables: []string{"users", "password_resets", "sessions", "options", "mailboxes", "jobs", "failed_jobs"}, uploads: "storage/app",
		references: []PGReference{{Table: "mailboxes", Columns: []string{"id", "name", "email"}}},
		note:       "FreeScout: a plain SQL pg_dump (load with psql) and the attachments (storage/app). The id, name and address of each mailbox, which conversations refer to, are in records/mailboxes. Agent accounts, the rest of the mailbox settings (with their passwords), application options and the rest of the volume (configuration, sessions, caches, logs) are left out."},
}

// secretPatterns are table names that are left out of every wrapped export, whatever the rules say.
var secretPatterns = []string{"*password*", "*session*", "*token*", "*secret*", "*oauth*", "*api_key*"}

var secretNameRe = regexp.MustCompile(`(?i)password|passwd|secret|token|api_?key|private_?key|remember|totp|two_factor|2fa|smtp|auth_?key|recovery_code`)

// secretFileRe are files of a volume that hold keys or configuration with secrets.
var secretFileRe = regexp.MustCompile(`(?i)^(\.env.*|.*\.(key|pem|p12|pfx|keystore)|id_(rsa|dsa|ecdsa|ed25519).*|\.htpasswd|\.pgpass|\.netrc)$`)

// PGExportExcludes returns the pg_dump --exclude-table-data patterns of a wrapped module, and
// false for a module this version has no export rules for (which is then not exported).
func PGExportExcludes(module string) ([]string, bool) {
	r, ok := wrapped[module]
	if !ok {
		return nil, false
	}
	var out []string
	for _, t := range r.secretTables {
		out = append(out, "public."+t)
	}
	for _, p := range secretPatterns {
		out = append(out, "*."+p)
	}
	return out, true
}

// ExportWrapped sends the export of a wrapped module's data to can-core. w.PGDump, when set, is
// the plain SQL dump.
func ExportWrapped(ctx context.Context, w Wrapped, getenv func(string) string, stdout io.Writer) error {
	if err := w.check(); err != nil {
		return err
	}
	api := newClient(getenv)
	api.export = true
	if err := api.check(); err != nil {
		return err
	}
	rules, ok := wrapped[api.module]
	if !ok {
		return fmt.Errorf("this version has no export rules for %q", api.module)
	}
	tmp, err := os.MkdirTemp(w.WorkDir, ".export-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	taken := time.Now().UTC()
	copyPath := ""
	if w.SQLite != "" {
		src := filepath.Join(w.DataDir, w.SQLite)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			return ErrNoData
		} else if err != nil {
			return err
		}
		copyPath = filepath.Join(tmp, "copy.db")
		if err := snapshot(ctx, src, copyPath); err != nil {
			return err
		}
		if err := integrity(ctx, copyPath); err != nil {
			return fmt.Errorf("the copy of the database: %w", err)
		}
	}
	_, err = api.putStream(ctx, "export.tar", func(out io.Writer) error {
		a := exportfmt.NewArchive(out, taken)
		m := ModuleExport{Format: exportfmt.FormatVersion, Module: api.module, Binary: WrappedBinary, TakenAt: taken, Notes: []string{rules.note}}
		if w.PGDump != "" {
			if err := a.Render("native/database.sql", func(out io.Writer) error { return redactSQL(w.PGDump, out, rules.secretTables) }); err != nil {
				return err
			}
			for _, ref := range rules.references {
				if err := exportReference(a, filepath.Join(filepath.Dir(w.PGDump), ref.File()), ref, &m); err != nil {
					return err
				}
			}
		}
		if copyPath != "" {
			if err := exportForeign(ctx, a, copyPath, rules, &m); err != nil {
				return err
			}
		}
		if w.Files {
			if err := exportVolume(ctx, a, w.DataDir, rules.uploads, &m); err != nil {
				return err
			}
		}
		if err := a.JSON(exportfmt.ManifestName, m); err != nil {
			return err
		}
		return a.Close()
	})
	if err == nil {
		fmt.Fprintln(stdout, "export ok")
	}
	return err
}

// exportReference writes the allowed columns of a left-out table as records/<table>.jsonl and
// .csv, from the JSON lines at file. Anything else in a line is dropped.
func exportReference(a *exportfmt.Archive, file string, ref PGReference, m *ModuleExport) error {
	b, err := os.ReadFile(file) //nolint:gosec // the work directory
	if errors.Is(err, fs.ErrNotExist) {
		m.Warnings = append(m.Warnings, fmt.Sprintf("table %s was not found: its %s are NOT in this export", ref.Table, strings.Join(ref.Columns, ", ")))
		return nil
	} else if err != nil {
		return err
	}
	var jsonl, table bytes.Buffer
	cw := csv.NewWriter(&table)
	if err := cw.Write(ref.Columns); err != nil {
		return err
	}
	rows := 0
	for _, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("the rows of table %s cannot be read", ref.Table)
		}
		rec := make([]string, len(ref.Columns))
		jsonl.WriteByte('{')
		for i, c := range ref.Columns {
			v, ok := row[c]
			if !ok {
				return fmt.Errorf("a row of table %s has no %s", ref.Table, c)
			}
			if i > 0 {
				jsonl.WriteByte(',')
			}
			fmt.Fprintf(&jsonl, "%q:%s", c, v)
			var s string
			switch {
			case string(v) == "null":
			case json.Unmarshal(v, &s) == nil:
				rec[i] = exportfmt.CSVSafe(s)
			default:
				rec[i] = string(v)
			}
		}
		jsonl.WriteString("}\n")
		if err := cw.Write(rec); err != nil {
			return err
		}
		rows++
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	if m.Tables == nil {
		m.Tables = map[string]int{}
	}
	m.Tables[ref.Table] = rows
	if err := a.Bytes("records/"+ref.Table+".jsonl", jsonl.Bytes()); err != nil {
		return err
	}
	return a.Bytes("records/"+ref.Table+".csv", table.Bytes())
}

// exportForeign writes every table of a SQLite database whose schema is not ours.
func exportForeign(ctx context.Context, a *exportfmt.Archive, dbPath string, rules wrappedRules, m *ModuleExport) error {
	db, err := open(dbPath, "mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	names, err := exportfmt.TableNames(ctx, conn)
	if err != nil {
		return err
	}
	skipped := map[string]bool{}
	for _, t := range rules.secretTables {
		skipped[t] = true
	}
	var tables []exportfmt.Table
	for _, n := range names {
		if skipped[n] || secretTable(n) {
			tables = append(tables, exportfmt.Table{Name: n, Skip: whySecret})
			continue
		}
		cols, err := conn.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, n)
		if err != nil {
			return err
		}
		t := exportfmt.Table{Name: n, Omitted: map[string]string{}}
		var keep []string
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				_ = cols.Close()
				return err
			}
			switch {
			case secretNameRe.MatchString(c):
				t.Omitted[c] = whySecret
			case strings.ContainsAny(c, " \t\n"):
				t.Omitted[c] = "column name this version cannot express"
			default:
				keep = append(keep, c)
			}
		}
		if err := errors.Join(cols.Err(), cols.Close()); err != nil {
			return err
		}
		t.Columns = strings.Join(keep, " ")
		// Settings kept as JSON in one column can hold a key (GoatCounter's sites.settings has the
		// secret that opens the dashboard).
		t.Rewrite = map[string]func(string) string{}
		for _, c := range keep {
			t.Rewrite[c] = redactJSON
		}
		if len(keep) == 0 || !exportfmt.ValidName("records/"+n+".jsonl") || strings.Contains(n, "/") {
			t.Skip = "nothing exportable"
			m.Warnings = append(m.Warnings, fmt.Sprintf("table %s is NOT in this export: nothing in it is exportable (no column this version may and can write, or a name an archive cannot hold)", n))
		}
		tables = append(tables, t)
	}
	schema, warnings, err := exportfmt.Database(ctx, a, conn, tables, exportfmt.Options{})
	if err != nil {
		return err
	}
	m.Tables = map[string]int{}
	for _, t := range schema.Tables {
		m.Tables[t.Name] = t.Rows
	}
	m.Warnings = append(m.Warnings, warnings...)
	return nil
}

func secretTable(name string) bool {
	name = strings.ToLower(name)
	for _, p := range secretPatterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// exportVolume copies the regular files under uploads of a volume. Links are not followed, and
// files that hold keys or secrets are left out.
func exportVolume(ctx context.Context, a *exportfmt.Archive, dir, uploads string, m *ModuleExport) error {
	if uploads == "" {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var secret, unnamed int
	var paths []string
	err = fs.WalkDir(root.FS(), uploads, func(p string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p != "." {
				// Nothing was ever uploaded, or this version looks in the wrong place.
				if p == uploads {
					m.Warnings = append(m.Warnings, fmt.Sprintf("the uploads directory %s is not on the volume: no files are in this export (check that nothing was ever uploaded)", uploads))
				}
				return nil
			}
			return err
		}
		switch {
		case p == stageDir || p == oldDir || p == "lost+found":
			return fs.SkipDir
		case !d.Type().IsRegular():
		case secretFileRe.MatchString(d.Name()):
			secret++
		case !exportfmt.ValidName("files/" + p):
			unnamed++
		default:
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(paths)
	for _, p := range paths {
		f, err := root.Open(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		fi, err := f.Stat()
		if err == nil {
			// A file that shrinks while it is read fails the export: padded, it would pass for whole.
			_, err = a.Copy("files/"+p, fi.Size(), f)
		}
		_ = f.Close()
		if err != nil {
			return err
		}
		m.Files++
		m.FileBytes += fi.Size()
	}
	if secret > 0 {
		m.Notes = append(m.Notes, fmt.Sprintf("%d file(s) holding keys or secrets were left out", secret))
	}
	if unnamed > 0 {
		m.Warnings = append(m.Warnings, fmt.Sprintf("%d file(s) with names an archive cannot safely hold were left out", unnamed))
	}
	return nil
}
