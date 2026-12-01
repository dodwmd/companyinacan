package adminui

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/exportcrypt"
	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/companyexport"
	"github.com/dodwmd/companyinacan/core/server/dumps"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// withExport gives the server an export over a state database of its own.
func withExport(t *testing.T, h *harness) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := store.Open(context.Background(), path)
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	h.ui.Export = &companyexport.Service{DBPath: path, Company: "Acme", Audit: h.audit,
		Modules: func(context.Context) ([]store.Module, error) { return nil, nil }, Now: func() time.Time { return *h.now }}
}

func gunzips(t *testing.T, b []byte) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	must(t, err)
	_, err = io.Copy(io.Discard, zr)
	must(t, err)
}

func TestExportDownload(t *testing.T) {
	h := newHarness(t)
	withExport(t, h)
	s := h.login()
	page := h.do("GET", "/export", nil, s.with()...)
	if page.StatusCode != 200 || !strings.Contains(page.body, `action="/export"`) {
		t.Fatalf("%d %s", page.StatusCode, page.body)
	}
	if probs := a11yProblems(page.body); len(probs) > 0 {
		t.Error(probs)
	}
	post := func(kv ...string) resp {
		form := url.Values{"csrf": {s.csrf}}
		for i := 0; i+1 < len(kv); i += 2 {
			form.Set(kv[i], kv[i+1])
		}
		return h.do("POST", "/export", form, s.with()...)
	}
	for name, kv := range map[string][]string{
		"sealed unconfirmed":   {"sealed", "yes", "passphrase", "a long enough passphrase", "passphrase2", "a long enough passphrase"},
		"sealed unencrypted":   {"sealed", "yes", "understood", "yes"},
		"passphrases differ":   {"passphrase", "a long enough passphrase", "passphrase2", "another long passphrase"},
		"passphrase too short": {"passphrase", "short", "passphrase2", "short"},
	} {
		if r := post(kv...); r.StatusCode != 400 || r.Header.Get("Content-Disposition") != "" {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	r := post()
	if r.StatusCode != 200 || !strings.HasSuffix(r.Header.Get("Content-Disposition"), `.tar.gz"`) || r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", r.StatusCode, r.Header, r.body)
	}
	gunzips(t, []byte(r.body))
	r = post("sealed", "yes", "understood", "yes", "passphrase", "a long enough passphrase", "passphrase2", "a long enough passphrase")
	if r.StatusCode != 200 || !strings.HasSuffix(r.Header.Get("Content-Disposition"), `.canenc"`) {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	var plain bytes.Buffer
	must(t, exportcrypt.Decrypt(&plain, strings.NewReader(r.body), []byte("a long enough passphrase")))
	gunzips(t, plain.Bytes())
	recs, err := h.audit.Query(context.Background(), audit.Filter{ActionPrefix: "company."})
	must(t, err)
	raw, err := json.Marshal(recs)
	must(t, err)
	got := string(raw)
	if strings.Count(got, `"company.export.completed"`) != 2 || !strings.Contains(got, `include_sealed\":true`) || strings.Contains(got, "long enough passphrase") {
		t.Errorf("audit: %s", got)
	}
	if strings.Contains(h.logs.String(), "long enough passphrase") {
		t.Error("the passphrase is in the log")
	}

	// An old sign-in must be proved again before anything leaves.
	*h.now = h.now.Add(time.Hour)
	if r := post(); r.StatusCode != 303 || r.Header.Get("Location") != "/reauth?next=%2Fexport" || r.Header.Get("Content-Disposition") != "" {
		t.Fatalf("stale session: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if page := h.do("GET", "/export", nil, s.with()...); strings.Contains(page.body, `action="/export"`) {
		t.Error("the form is offered to a stale session")
	}
	// A post without the CSRF token is refused.
	if r := h.do("POST", "/export", url.Values{}, s.with()...); r.StatusCode != 403 {
		t.Error(r.StatusCode)
	}
}

func TestExportIsTheOwners(t *testing.T) {
	p := newPUI(t)
	withExport(t, p.harness)
	_, err := p.db.ExecContext(context.Background(), `INSERT INTO rbac_assignments(subject, role, scope, granted_by, granted_at) VALUES ('user:alice','operator','','test',0)`)
	must(t, err)
	p.rb.Invalidate()
	alice := p.loginAs("alice")
	for _, method := range []string{"GET", "POST"} {
		if r := p.do(method, "/export", url.Values{"csrf": {alice.csrf}}, alice.with()...); r.StatusCode != 403 {
			t.Errorf("%s as an operator: %d", method, r.StatusCode)
		}
	}
	if page := p.do("GET", "/settings", nil, alice.with()...); strings.Contains(page.body, `href="/export"`) {
		t.Error("an operator is shown the link")
	}
	root := p.loginAs("root")
	if page := p.do("GET", "/settings", nil, root.with()...); !strings.Contains(page.body, `href="/export"`) {
		t.Error("the owner has no link")
	}
}

// failAfterFirst takes the first write of a download and fails the next.
type failAfterFirst struct {
	*httptest.ResponseRecorder
	writes int
}

func (f *failAfterFirst) Write(p []byte) (int, error) {
	if f.writes++; f.writes > 1 {
		return 0, errors.New("the connection is gone")
	}
	return f.ResponseRecorder.Write(p)
}

// An encrypted download whose last chunk is not written is recorded as failed, not completed.
func TestExportLastChunkFailureIsRecorded(t *testing.T) {
	h := newHarness(t)
	withExport(t, h)
	s := h.login()
	form := url.Values{"csrf": {s.csrf}, "passphrase": {"a long enough passphrase"}, "passphrase2": {"a long enough passphrase"}}
	req := httptest.NewRequest("POST", h.srv.URL+"/export", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range s.with() {
		req.AddCookie(c)
	}
	w := &failAfterFirst{ResponseRecorder: httptest.NewRecorder()}
	func() {
		defer func() { _ = recover() }() // the handler breaks the connection
		h.ui.Handler(nil).ServeHTTP(w, req)
	}()
	if w.writes < 2 {
		t.Fatalf("%d writes, status %d", w.writes, w.Code)
	}
	recs, err := h.audit.Query(context.Background(), audit.Filter{ActionPrefix: "company."})
	must(t, err)
	raw, err := json.Marshal(recs)
	must(t, err)
	if got := string(raw); !strings.Contains(got, `"company.export.failed"`) || strings.Contains(got, `"company.export.completed"`) {
		t.Errorf("audit: %s", got)
	}
}

// A part of can-core that cannot be read is answered with a page, encrypted or not: it is found
// before the download starts.
func TestExportFailurePage(t *testing.T) {
	h := newHarness(t)
	withExport(t, h)
	h.ui.Export.CompanyFile = filepath.Join(t.TempDir(), "company.yaml")
	must(t, os.WriteFile(h.ui.Export.CompanyFile, []byte("name: [unclosed\n"), 0o600))
	s := h.login()
	for name, pass := range map[string]string{"plain": "", "encrypted": "a long enough passphrase"} {
		r := h.do("POST", "/export", url.Values{"csrf": {s.csrf}, "passphrase": {pass}, "passphrase2": {pass}}, s.with()...)
		if r.StatusCode != 502 || r.Header.Get("Content-Disposition") != "" || !strings.Contains(r.body, `action="/export"`) {
			t.Errorf("%s: %d %v", name, r.StatusCode, r.Header)
		}
	}
}

// wikiHasNoExport runs no Job: every module but wiki has an export and no data.
type wikiHasNoExport struct{}

func (wikiHasNoExport) Exportable(_ context.Context, module string) error {
	if module == "wiki" {
		return fmt.Errorf("%w: its data hooks are shell scripts", dumps.ErrNoExport)
	}
	return nil
}

func (r wikiHasNoExport) RunExport(ctx context.Context, module string, _ bool) error {
	if err := r.Exportable(ctx, module); err != nil {
		return err
	}
	return dumps.ErrNoData
}

// A module installed after an export is not among what that export "included".
func TestExportPageNamesWhatWasInstalledSince(t *testing.T) {
	h := newHarness(t)
	withExport(t, h)
	h.ui.Export.Hooks = wikiHasNoExport{}
	ids := []string{"forms"}
	h.ui.Export.Modules = func(context.Context) ([]store.Module, error) {
		var out []store.Module
		for _, id := range ids {
			out = append(out, store.Module{ID: id})
		}
		return out, nil
	}
	s := h.login()
	if r := h.do("POST", "/export", url.Values{"csrf": {s.csrf}}, s.with()...); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, r.body)
	}
	const since = "Installed after the last finished export"
	if page := h.do("GET", "/export", nil, s.with()...); !strings.Contains(page.body, "included every application installed at that time") || strings.Contains(page.body, since) {
		t.Fatal(page.body)
	}
	ids = []string{"forms", "work"}
	page := h.do("GET", "/export", nil, s.with()...)
	if !strings.Contains(page.body, since) || !strings.Contains(page.body, "<li>work</li>") || strings.Contains(page.body, "<li>forms</li>") {
		t.Fatal(page.body)
	}
	if probs := a11yProblems(page.body); len(probs) > 0 {
		t.Error(probs)
	}
}

// The page names what a download will not hold, before it and after it.
func TestExportPageNamesWhatIsMissing(t *testing.T) {
	h := newHarness(t)
	withExport(t, h)
	h.ui.Export.Hooks = wikiHasNoExport{}
	h.ui.Export.Modules = func(context.Context) ([]store.Module, error) {
		return []store.Module{{ID: "forms"}, {ID: "wiki"}}, nil
	}
	s := h.login()
	page := h.do("GET", "/export", nil, s.with()...)
	if !strings.Contains(page.body, "will NOT hold everything") || !strings.Contains(page.body, "<li>wiki: ") ||
		strings.Contains(page.body, "<li>forms") || strings.Contains(page.body, "The last finished export") || strings.Contains(page.body, "everything the company holds") {
		t.Fatal(page.body)
	}
	if probs := a11yProblems(page.body); len(probs) > 0 {
		t.Error(probs)
	}
	if r := h.do("POST", "/export", url.Values{"csrf": {s.csrf}}, s.with()...); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, r.body)
	}
	page = h.do("GET", "/export", nil, s.with()...)
	if !strings.Contains(page.body, "did NOT hold everything") {
		t.Fatal(page.body)
	}
}
