package modbackup_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/modbackup"
)

func wrappedExport(t *testing.T, module string, w modbackup.Wrapped) map[string]string {
	t.Helper()
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/exports/"+module {
			t.Error(r.URL.Path)
		}
		got, _ = io.ReadAll(r.Body)
		rw.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	check(t, os.WriteFile(token, []byte("tok"), 0o600))
	env := map[string]string{"CAN_API_URL": srv.URL, "CAN_MODULE": module, "CAN_TOKEN_FILE": token}
	w.WorkDir = t.TempDir()
	check(t, modbackup.ExportWrapped(context.Background(), w, func(k string) string { return env[k] }, io.Discard))
	return tarFiles(t, bytes.NewReader(got))
}

func TestWrappedExportKeepsSecretsOut(t *testing.T) {
	data := t.TempDir()
	// As FreeScout lays its volume out: its configuration is a file with no telling name.
	for name, body := range map[string]string{"storage/app/attachment/a.pdf": "an attachment", "config": "APP_KEY=base64:KEYMATERIAL",
		"storage/framework/sessions/abc": "KEYMATERIAL", "storage/logs/x.log": "KEYMATERIAL",
		"storage/app/.env": "APP_KEY=base64:KEYMATERIAL", "storage/app/private.key": "KEYMATERIAL"} {
		check(t, os.MkdirAll(filepath.Dir(filepath.Join(data, name)), 0o700))
		check(t, os.WriteFile(filepath.Join(data, name), []byte(body), 0o600))
	}
	check(t, os.Symlink("/etc/hostname", filepath.Join(data, "storage/app/link")))
	dump := filepath.Join(t.TempDir(), "database.sql")
	// As pg_dump writes it: a table's columns before its rows, constraints after.
	sql := `--
-- PostgreSQL database dump
--
CREATE TABLE public.customers (
    id integer NOT NULL,
    name text,
    api_token text,
    "secret_key" character varying(64) DEFAULT ''::character varying NOT NULL,
    password_hash bytea NOT NULL,
    token_meta jsonb NOT NULL,
    token_count integer NOT NULL,
    remember_me boolean,
    password_changed_at timestamp with time zone NOT NULL,
    CONSTRAINT customers_check CHECK ((id > 0))
);
COPY public.customers (id, name, api_token, "secret_key", password_hash, token_meta, token_count, remember_me, password_changed_at) FROM stdin;
1	Ann	TOKENVALUE	TOKENVALUE	TOKENVALUE	{"k":"TOKENVALUE"}	7	t	2026-01-01 00:00:00+00
2	Bob	\N	TOKENVALUE	TOKENVALUE	{}	0	\N	2026-01-02 00:00:00+00
\.
COPY public.threads (id, body) FROM stdin;
1	my password is in the body
\.
ALTER TABLE ONLY public.threads
    ADD CONSTRAINT threads_user FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;
ALTER TABLE ONLY public.threads
    ADD CONSTRAINT threads_customer FOREIGN KEY (customer_id) REFERENCES public.customers(id);
`
	check(t, os.WriteFile(dump, []byte(sql), 0o600))
	out := wrappedExport(t, "support", modbackup.Wrapped{DataDir: data, Files: true, PGDump: dump})
	got := out["native/database.sql"]
	// Redacted values suit their columns, so the dump still loads: NULL where allowed, a distinct
	// value of the type where not, and numbers, booleans and times as they were.
	for _, want := range []string{
		"1\tAnn\t\\N\t1\t\\\\x0000000000000001\t{\"redacted\":1}\t7\tt\t2026-01-01 00:00:00+00\n",
		"2\tBob\t\\N\t2\t\\\\x0000000000000002\t{\"redacted\":2}\t0\t\\N\t2026-01-02 00:00:00+00\n",
		"my password is in the body",
		"REFERENCES public.users(id) ON DELETE CASCADE NOT VALID;\n",
		"REFERENCES public.customers(id);\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("redaction lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "TOKENVALUE") {
		t.Fatalf("redaction: %q", got)
	}
	if out["files/storage/app/attachment/a.pdf"] != "an attachment" {
		t.Fatal("the attachment is missing")
	}
	for name, body := range out {
		if strings.Contains(body, "KEYMATERIAL") || strings.HasSuffix(name, "/link") {
			t.Errorf("%s is in the export", name)
		}
	}
	if m := moduleManifest(t, out); m.Files != 1 || len(m.Notes) != 2 {
		t.Fatalf("%+v", m)
	}
}

func TestWrappedSQLiteExport(t *testing.T) {
	data := t.TempDir()
	db := sqlDB(t, filepath.Join(data, "goatcounter.sqlite3"))
	sqlExec(t, db, `CREATE TABLE sites (site_id INTEGER PRIMARY KEY, code TEXT, session_secret TEXT, settings TEXT)`)
	sqlExec(t, db, `CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT, password BLOB)`)
	sqlExec(t, db, `CREATE TABLE api_tokens (id INTEGER PRIMARY KEY, token TEXT)`)
	sqlExec(t, db, `INSERT INTO sites VALUES (1, '=cmd', 'SECRETVALUE', '{"public":"secret","secret":"VIEWKEY","data_retention":30}')`)
	sqlExec(t, db, `INSERT INTO users VALUES (1, 'admin@example.com', 'HASHVALUE')`)
	sqlExec(t, db, `INSERT INTO api_tokens VALUES (1, 'TOKENVALUE')`)
	check(t, db.Close())
	out := wrappedExport(t, "analytics", modbackup.Wrapped{DataDir: data, SQLite: "goatcounter.sqlite3"})
	for name, body := range out {
		for _, bad := range []string{"SECRETVALUE", "HASHVALUE", "TOKENVALUE", "VIEWKEY"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s holds %s", name, bad)
			}
		}
	}
	if !strings.Contains(out["records/sites.csv"], "'=cmd") || !strings.Contains(out["records/sites.jsonl"], `"code":"=cmd"`) {
		t.Fatal(out["records/sites.csv"])
	}
	if !strings.Contains(out["records/sites.jsonl"], `\\"data_retention\\":30`) && !strings.Contains(out["records/sites.jsonl"], `\"data_retention\":30`) {
		t.Error("the other settings are gone:", out["records/sites.jsonl"])
	}
	if _, ok := out["records/users.jsonl"]; ok {
		t.Fatal("accounts were exported")
	}
}

func TestWrappedExportNeedsRules(t *testing.T) {
	env := map[string]string{"CAN_API_URL": "http://127.0.0.1:1", "CAN_MODULE": "mystery", "CAN_TOKEN_FILE": "/nonexistent"}
	err := modbackup.ExportWrapped(context.Background(), modbackup.Wrapped{DataDir: t.TempDir(), Files: true, WorkDir: t.TempDir()}, func(k string) string { return env[k] }, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no export rules") {
		t.Fatal(err)
	}
}

// Conversations refer to mailboxes, whose table is left out: their id, name and address are
// exported, and nothing else of them, whatever the file holds.
func TestWrappedExportOfMailboxNames(t *testing.T) {
	work := t.TempDir()
	dump := filepath.Join(work, "database.sql")
	check(t, os.WriteFile(dump, []byte("--\n-- PostgreSQL database dump\n--\n"), 0o600))
	check(t, os.WriteFile(filepath.Join(work, "reference-mailboxes.jsonl"), []byte(
		`{"id":1,"name":"=Help","email":"help@acme.example","in_password":"MAILSECRET"}`+"\n"+`{"id":2,"name":"Sales, \"EU\"","email":null}`+"\n"), 0o600))
	data := t.TempDir()
	out := wrappedExport(t, "support", modbackup.Wrapped{DataDir: data, Files: true, PGDump: dump})
	if got, want := out["records/mailboxes.jsonl"], `{"id":1,"name":"=Help","email":"help@acme.example"}`+"\n"+`{"id":2,"name":"Sales, \"EU\"","email":null}`+"\n"; got != want {
		t.Errorf("%q", got)
	}
	if got, want := out["records/mailboxes.csv"], "id,name,email\n1,'=Help,help@acme.example\n2,\"Sales, \"\"EU\"\"\",\n"; got != want {
		t.Errorf("%q", got)
	}
	for name, body := range out {
		if strings.Contains(body, "MAILSECRET") {
			t.Errorf("%s holds the mailbox password", name)
		}
	}
	if m := moduleManifest(t, out); m.Tables["mailboxes"] != 2 {
		t.Errorf("%+v", m)
	}

	// Without the file, the export says that the names are not there.
	check(t, os.Remove(filepath.Join(work, "reference-mailboxes.jsonl")))
	m := moduleManifest(t, wrappedExport(t, "support", modbackup.Wrapped{DataDir: data, Files: true, PGDump: dump}))
	if !strings.Contains(strings.Join(m.Warnings, " "), "table mailboxes was not found") {
		t.Errorf("%+v", m.Warnings)
	}
}

// A missing uploads directory is not silent: a wrong path looks the same as no uploads.
func TestWrappedExportWarnsOfAMissingUploadsDirectory(t *testing.T) {
	data := t.TempDir()
	check(t, os.MkdirAll(filepath.Join(data, "storage/elsewhere"), 0o700))
	dump := filepath.Join(t.TempDir(), "database.sql")
	check(t, os.WriteFile(dump, []byte("--\n"), 0o600))
	warned := func() bool {
		m := moduleManifest(t, wrappedExport(t, "support", modbackup.Wrapped{DataDir: data, Files: true, PGDump: dump}))
		return strings.Contains(strings.Join(m.Warnings, " "), "uploads directory storage/app is not on the volume")
	}
	if !warned() {
		t.Error("no warning")
	}
	check(t, os.MkdirAll(filepath.Join(data, "storage/app"), 0o700))
	if warned() {
		t.Error("an empty uploads directory is warned about")
	}
}

// A table of which nothing can be exported is named in the warnings, not only in schema.json.
func TestWrappedExportWarnsOfATableWithNothingExportable(t *testing.T) {
	data := t.TempDir()
	db := sqlDB(t, filepath.Join(data, "goatcounter.sqlite3"))
	sqlExec(t, db, `CREATE TABLE keys_only (api_token TEXT, session_secret TEXT)`)
	sqlExec(t, db, `CREATE TABLE users (id INTEGER PRIMARY KEY)`)
	check(t, db.Close())
	m := moduleManifest(t, wrappedExport(t, "analytics", modbackup.Wrapped{DataDir: data, SQLite: "goatcounter.sqlite3"}))
	// users is left out by rule, which the note says; it is not a surprise to warn about.
	if len(m.Warnings) != 1 || !strings.Contains(m.Warnings[0], "table keys_only is NOT in this export") {
		t.Errorf("%+v", m.Warnings)
	}
}
