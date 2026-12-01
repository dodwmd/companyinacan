package adminui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/approvals"
	"github.com/dodwmd/companyinacan/core/server/email"
	"github.com/dodwmd/companyinacan/core/server/modmgr"
	"github.com/dodwmd/companyinacan/core/server/overview"
	"github.com/dodwmd/companyinacan/core/server/rbac"
	"github.com/dodwmd/companyinacan/core/server/reconcile"
	"github.com/dodwmd/companyinacan/core/server/registry"
	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/server/ticket"
)

// attentionOf is the "needs attention" section of a person's overview.
func (p *pui) attentionOf(s session) string {
	p.t.Helper()
	r := p.do("GET", "/overview", nil, s.with()...)
	if r.StatusCode != http.StatusOK {
		p.t.Fatalf("%d\n%s", r.StatusCode, r.body)
	}
	if probs := a11yProblems(r.body); len(probs) > 0 {
		p.t.Errorf("accessibility problems: %v", probs)
	}
	from := strings.Index(r.body, `id="h-attention"`)
	return r.body[from : from+strings.Index(r.body[from:], "</section>")]
}

func (p *pui) mailService(t *testing.T, db *store.DB, relay string) *email.Service {
	t.Helper()
	company := filepath.Join(t.TempDir(), "company.yaml")
	if err := os.WriteFile(company, []byte("schema: 1\nname: Acme\ndomain: acme.example\nprovider: {type: local}\n"+relay), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := email.New(db, p.audit, email.Source{CompanyFile: company}, refusingRelay{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.Now = p.db.Now
	return svc
}

// troubled is an installation with something wrong in every platform source: no dump has run, an
// upgrade is held, a module failed, an event delivery and an email were given up.
func troubled(t *testing.T) (*pui, int64) {
	t.Helper()
	p := newPUI(t)
	ctx := context.Background()
	p.seed() // forms, and the failed module wiki
	dead := p.killDelivery()
	held, err := json.Marshal(reconcile.Pending{Approval: "abc", Widens: []string{"may send email"}})
	must(t, err)
	must(t, p.db.SetPendingUpgrade(ctx, "forms", string(held)))
	svc := p.mailService(t, p.db, "email:\n  relay: {host: smtp.relay.example}\n")
	if _, _, err := svc.Send(ctx, email.Request{Source: "forms", To: []string{"x@acme.example"}, Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	p.ui.Email = svc
	p.ui.Mod = &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) {
		return backup.DumpRun{RunID: "r", At: *p.now}, nil // failed
	}}
	p.ui.Mod.RecordReconcile(ctx, reconcile.Result{}, nil)
	return p, dead
}

func TestAttentionListHoldsOnlyWhatThePersonCanActOn(t *testing.T) {
	p, dead := troubled(t)
	ctx := context.Background()
	p.request("user:dave", "A taxi for the finance approver")
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	must(t, p.rb.Grant(ctx, "root", "user:carol", "auditor", ""))
	alice, carol, dave := p.loginAs("alice"), p.loginAs("carol"), p.loginAs("dave")

	platform := []string{
		"FAILED at", `href="/status"`,
		"Upgrade of forms waits for approval", `href="/catalogue"`,
		"Module wiki", `href="/catalogue/wiki"`,
		"Event deliveries given up", `href="/events/` + strconv.FormatInt(dead, 10) + `"`,
		"Emails given up that can be sent again", `href="/email?status=dead"`,
	}
	a := p.attentionOf(alice)
	for _, want := range platform {
		if !strings.Contains(a, want) {
			t.Errorf("the operator's list lacks %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, "Approvals waiting") || strings.Contains(a, "Unknown") {
		t.Errorf("alice approves nothing and everything was read:\n%s", a)
	}
	// carol is the approver and an auditor: she sees the platform but can change none of it.
	c := p.attentionOf(carol)
	if !strings.Contains(c, "Approvals waiting for you") || !strings.Contains(c, `href="/approvals"`) {
		t.Errorf("the approver's list:\n%s", c)
	}
	// dave asked for the approval and holds no role: nothing here is his to act on.
	d := p.attentionOf(dave)
	for name, body := range map[string]string{"carol": c, "dave": d} {
		for _, never := range append(platform, "wiki", "Not checked by this list") {
			if strings.Contains(body, never) {
				t.Errorf("%s's list has %q:\n%s", name, never, body)
			}
		}
	}
	if strings.Contains(d, "Approvals waiting") {
		t.Errorf("a requester is not told to decide their own request:\n%s", d)
	}
	// An auditor still reads the backup state below the list.
	if r := p.do("GET", "/overview", nil, carol.with()...); !strings.Contains(r.body, "FAILED at") {
		t.Error("the backup section is gone for the auditor")
	}
}

func TestAttentionEmailNeedsBothSeeingAndResending(t *testing.T) {
	p, _ := troubled(t)
	ctx := context.Background()
	// notifications.admin without platform.operate sees /email but cannot send again.
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	must(t, p.rb.Override(ctx, "root", "operator", "platform.operate", "revoke"))
	if got := p.attentionOf(p.loginAs("alice")); strings.Contains(got, "Emails given up") || strings.Contains(got, "Event deliveries") {
		t.Errorf("without platform.operate:\n%s", got)
	}
}

func TestAttentionSaysNothingOnlyWhenEverythingWasRead(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	p.ui.Email = p.mailService(t, p.db, "")
	ran := backup.DumpRun{RunID: "r", At: *p.now, OK: true}
	p.ui.Mod = &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) { ran.At = *p.now; return ran, nil }}
	p.ui.Mod.RecordReconcile(ctx, reconcile.Result{}, nil)
	got := p.attentionOf(p.loginAs("alice"))
	if !strings.Contains(got, "Nothing needs your attention") || strings.Contains(got, "may be incomplete") || !strings.Contains(got, "Not checked by this list") {
		t.Errorf("a healthy installation:\n%s", got)
	}
	// Mail was queued and then the relay was taken away.
	queue := p.mailService(t, p.db, "email:\n  relay: {host: smtp.relay.example}\n")
	if _, _, err := queue.Send(ctx, email.Request{Source: "forms", To: []string{"x@acme.example"}, Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if got := p.attentionOf(p.loginAs("alice")); !strings.Contains(got, "Emails waiting while the relay cannot be used") {
		t.Errorf("no relay:\n%s", got)
	}
	// Dumps that are not configured are not all clear either.
	p.ui.Mod.LastDump = nil
	if got := p.attentionOf(p.loginAs("alice")); !strings.Contains(got, "Database dumps are not configured") {
		t.Errorf("dumps off:\n%s", got)
	}
}

func TestAttentionSaysThePlatformIsUnknownWhenRightsCannotBeRead(t *testing.T) {
	p, _ := troubled(t)
	broken, err := store.Open(context.Background(), ":memory:")
	must(t, err)
	must(t, broken.Close())
	alice := p.loginAs("alice")
	p.ui.RBAC = rbac.New(broken, p.audit, rbac.Options{})
	got := p.attentionOf(alice)
	if !strings.Contains(got, "Platform status") || !strings.Contains(got, "Unknown: could not be checked") || strings.Contains(got, "Nothing needs your attention") {
		t.Errorf("unreadable rights:\n%s", got)
	}
	if strings.Contains(got, "wiki") || strings.Contains(got, "Upgrade of") {
		t.Errorf("unreadable rights show platform items:\n%s", got)
	}
}

func TestAttentionShowsUnreadableSourcesAsUnknown(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	broken, err := store.Open(ctx, ":memory:")
	must(t, err)
	must(t, broken.Close())
	p.ui.Email = p.mailService(t, broken, "")
	p.ui.Mod = &modmgr.Service{DB: broken, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) { return backup.DumpRun{}, errors.New("input/output error") }}
	p.ui.Approvals = approvals.New(broken, p.audit, approvals.Deps{Roles: p.rb, Perms: p.rb, Now: p.ui.Now})
	got := p.attentionOf(p.loginAs("alice"))
	for _, area := range []string{"Approvals", "Backups", "Upgrades", "Module health", "Email"} {
		if !strings.Contains(got, `<th scope="row">`+area+`</th>`) {
			t.Errorf("%s is not listed as unknown:\n%s", area, got)
		}
	}
	if strings.Count(got, "Unknown: could not be checked") != 5 || !strings.Contains(got, "may be incomplete") || strings.Contains(got, "Nothing needs your attention") {
		t.Errorf("unreadable sources:\n%s", got)
	}
}

func TestAttentionDoesNotWaitForAHangingSource(t *testing.T) {
	p := newPUI(t)
	must(t, p.rb.Grant(context.Background(), "root", "user:alice", "operator", ""))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	p.ui.Mod = &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) {
		<-release // a dead volume: the read ignores every deadline
		return backup.DumpRun{}, nil
	}}
	alice := p.loginAs("alice")
	// More loads than there are slots: with every slot held by a stuck read, a load still gives up in time.
	for range attentionSlots + 1 {
		start := time.Now()
		got := p.attentionOf(alice)
		if d := time.Since(start); d > 2*attentionTimeout {
			t.Fatalf("the page took %s", d)
		}
		if !strings.Contains(got, "Unknown: could not be checked") || !strings.Contains(got, ">Backups<") || strings.Contains(got, "Nothing needs your attention") {
			t.Fatalf("a hanging source:\n%s", got)
		}
		if strings.Contains(got, ">Module health<") {
			t.Fatalf("one stuck source hid another:\n%s", got)
		}
	}
}

func TestAttentionSurvivesAPanickingSource(t *testing.T) {
	p := newPUI(t)
	must(t, p.rb.Grant(context.Background(), "root", "user:alice", "operator", ""))
	p.ui.Mod = &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) { panic("bug") }}
	if got := p.attentionOf(p.loginAs("alice")); !strings.Contains(got, "Unknown: could not be checked") {
		t.Errorf("a panicking source:\n%s", got)
	}
}

type fakeReady struct{ err error }

func (f fakeReady) Ready(context.Context, string) (bool, error) { return false, f.err }

type fakeCerts []modmgr.CertStatus

func (f fakeCerts) Certificates(context.Context) ([]modmgr.CertStatus, error) {
	if f == nil {
		return nil, errors.New("the cluster did not answer")
	}
	return f, nil
}

type fakeDisk []modmgr.DiskUsage

func (f fakeDisk) Usage(context.Context) ([]modmgr.DiskUsage, error) { return f, nil }

func TestAttentionReportsModuleServerAndCertificateState(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	mod := &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) {
		return backup.DumpRun{RunID: "r", At: *p.now, OK: true, Warnings: []string{"a Secret could not be read"}}, nil
	}, Probe: fakeReady{}, Disk: fakeDisk{{Name: "data", TotalBytes: 100, UsedBytes: 90}},
		Ingress: fakeCerts{{Host: "a.example", State: "valid", DaysLeft: 3}, {Host: "b.example", State: "valid", DaysLeft: 60}, {Host: "c.example", State: "failed"}}}
	p.ui.Mod = mod
	mod.RecordReconcile(ctx, reconcile.Result{}, nil)
	*p.now = p.now.Add(2 * time.Hour)
	got := p.attentionOf(p.loginAs("alice"))
	for _, want := range []string{"Module expenses", "Not ready", "No run since", "90% full", "Certificate of a.example", "Expires in 3 days", "Certificate of c.example", "with warnings"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "b.example") {
		t.Errorf("a certificate with 60 days left:\n%s", got)
	}
	mod.Probe, mod.Ingress = fakeReady{err: errors.New("no answer")}, fakeCerts(nil)
	got = p.attentionOf(p.loginAs("alice"))
	for _, want := range []string{"Module expenses", `<th scope="row">Certificates</th>`, "may be incomplete"} {
		if !strings.Contains(got, want) {
			t.Errorf("unreachable: lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Not ready") {
		t.Errorf("a probe that failed says nothing about readiness:\n%s", got)
	}
}

// A module that cannot be asked is unknown to those who could act on its items, and to nobody else.
func TestAttentionUnreachableModuleIsUnknownToThoseWhoActInIt(t *testing.T) {
	p, _ := newOverviewUI(t) // finance answers, work is down; carol holds work.read only
	carol := p.loginAs("carol")
	got := p.attentionOf(carol)
	if strings.Contains(got, ">Work<") || !strings.Contains(got, "may be incomplete") {
		t.Errorf("a reader of work:\n%s", got)
	}
	p.ui.Tickets.Holds = func(_ context.Context, subject, perm string) (bool, error) {
		return subject == "user:alice" && (perm == "work.read" || perm == "work.write"), nil
	}
	got = p.attentionOf(p.loginAs("alice"))
	if !strings.Contains(got, `<th scope="row">Work</th>`) || !strings.Contains(got, "Unknown: could not be checked") {
		t.Errorf("a writer of work:\n%s", got)
	}
}

// Seeing a figure is not enough to be asked to act on it.
func TestAttentionLeavesOutModuleFiguresTheReaderCannotActOn(t *testing.T) {
	p, _ := newOverviewUI(t)
	p.ui.Tickets.Holds = func(_ context.Context, _, perm string) (bool, error) { return perm == "finance.read", nil }
	carol := p.loginAs("carol")
	got := p.attentionOf(carol)
	if strings.Contains(got, "Overdue invoices") {
		t.Errorf("a finance reader is asked to chase invoices:\n%s", got)
	}
	if r := p.do("GET", "/overview", nil, carol.with()...); !strings.Contains(r.body, "Overdue invoices") {
		t.Error("the reader lost the figure itself")
	}
}

// A failed module is not asked, so nobody is told that nothing needs attention.
func TestAttentionIsIncompleteWhileAModuleWithItemsHasFailed(t *testing.T) {
	p := newPUI(t)
	m := store.Module{ID: "finance", Version: "1", Namespace: "mod-finance", ServiceAccount: "finance", State: store.StateFailed, HMACSecret: "s", Manifest: config.Module{ID: "finance"}}
	must(t, p.db.UpsertModule(context.Background(), m, nil, nil))
	got := p.attentionOf(p.loginAs("dave"))
	if strings.Contains(got, "Nothing needs your attention") || !strings.Contains(got, "may be incomplete") || strings.Contains(got, "finance") {
		t.Errorf("with finance failed:\n%s", got)
	}
}

func TestAttentionFiguresNameRealPermissions(t *testing.T) {
	for _, f := range overview.Figures {
		// can-core decides for forms' leads; for every other item a reader must not be asked.
		if len(f.Act) == 0 {
			if f.Attention && f.Module != "forms" {
				t.Errorf("%s: nobody is named who can act", f.Key)
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "modules", f.Module, "module.yaml"))
		must(t, err)
		for _, perm := range slices.Concat(f.Act, f.With, f.ReportedTo) {
			if !f.Attention || !strings.Contains(string(b), perm) {
				t.Errorf("%s: %q is not a permission of %s, or the figure needs no attention", f.Key, perm, f.Module)
			}
		}
		if !f.ActionableBy(append(f.Act[:1:1], f.With...)) || f.ActionableBy([]string{f.Module + ".read"}) {
			t.Errorf("%s: who can act", f.Key)
		}
	}
}

// The link of the given-up emails reaches every one of them, however much newer mail there is.
func TestAttentionEmailLinkReachesEveryRequeueableMessage(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	p.ui.Email = p.mailService(t, p.db, "email:\n  relay: {host: smtp.relay.example}\n")
	add := func(id, status, recipient string, created int) {
		t.Helper()
		_, err := p.db.ExecContext(ctx, `INSERT INTO email_outbox(id, source, recipient, recipient_mask, status, next_attempt_at, created_at, queued_at, finished_at)
			VALUES (?, 'forms', ?, 'x***@acme.example', ?, 0, ?, ?, ?)`, id, recipient, status, created, created, p.now.Unix())
		must(t, err)
	}
	want := map[string]bool{}
	// Two to a second, so that a page ends between messages of the same time.
	for i := range 2*emailPageSize + 5 {
		id := "eml_old" + strconv.Itoa(1000+i)
		add(id, email.StatusDead, "x@acme.example", 1000+i/2)
		want[id] = true
	}
	add("eml_blanked", email.StatusDead, "", 900)
	for i := range emailPageSize + 1 {
		add("eml_new"+strconv.Itoa(1000+i), email.StatusSent, "", 5000+i)
	}
	alice := p.loginAs("alice")
	if got := p.attentionOf(alice); !strings.Contains(got, `href="/email?status=dead"`) {
		t.Fatalf("no link to the given-up mail:\n%s", got)
	}
	form := regexp.MustCompile(`action="/email/(eml_[a-z0-9]+)/requeue"`)
	older := regexp.MustCompile(`href="(/email\?status=dead&amp;after=[^"]+)"`)
	seen := map[string]bool{}
	for path, pages := "/email?status=dead", 0; path != ""; pages++ {
		if pages > 3 {
			t.Fatal("the pages do not end")
		}
		r := p.do("GET", path, nil, alice.with()...)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d\n%s", path, r.StatusCode, r.body)
		}
		if probs := a11yProblems(r.body); len(probs) > 0 {
			t.Errorf("accessibility problems: %v", probs)
		}
		for _, m := range form.FindAllStringSubmatch(r.body, -1) {
			seen[m[1]] = true
		}
		path = ""
		if m := older.FindStringSubmatch(r.body); m != nil {
			path = strings.ReplaceAll(m[1], "&amp;", "&")
		}
	}
	if len(seen) != len(want) {
		t.Errorf("%d of %d messages can be sent again", len(seen), len(want))
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("%s has no button", id)
			break
		}
	}
	// Sending one again from a later page goes back to that page.
	first := p.do("GET", "/email?status=dead", nil, alice.with()...)
	next := strings.ReplaceAll(older.FindStringSubmatch(first.body)[1], "&amp;", "&")
	later := p.do("GET", next, nil, alice.with()...)
	field := regexp.MustCompile(`name="after" value="([^"]+)"`).FindStringSubmatch(later.body)
	if field == nil {
		t.Fatalf("the form does not say which page it is on:\n%s", later.body)
	}
	id := form.FindStringSubmatch(later.body)[1]
	back := p.do("POST", "/email/"+id+"/requeue", url.Values{"csrf": {alice.csrf}, "view": {"dead"}, "after": {field[1]}}, alice.with()...)
	if want := next + "&flash=flash.email_requeued"; back.StatusCode != http.StatusSeeOther || !strings.EqualFold(back.Header.Get("Location"), want) {
		t.Errorf("%d %s, want %s", back.StatusCode, back.Header.Get("Location"), want)
	}
	// Sending one again goes back to the view it was sent from.
	r := p.do("POST", "/email/eml_old1000/requeue", url.Values{"csrf": {alice.csrf}, "view": {"dead"}}, alice.with()...)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/email?status=dead&flash=flash.email_requeued" {
		t.Errorf("%d %s", r.StatusCode, r.Header.Get("Location"))
	}
}

// oneModule is an overview of one module, named mod, that answers body ("" : it is down) to carol,
// who holds perms in it.
func oneModule(t *testing.T, mod, body string, perms ...string) *pui {
	t.Helper()
	p := newPUI(t)
	m := config.Module{ID: mod, Name: strings.ToUpper(mod[:1]) + mod[1:], Version: "1.0.0", Permissions: perms}
	m.Runtime.Subdomain = mod
	m.Runtime.WebLogin = &config.WebLogin{ViaSubdomain: true}
	must(t, p.db.UpsertModule(context.Background(), store.Module{ID: mod, Version: "1.0.0", Namespace: "mod-" + mod, ServiceAccount: mod, State: store.StateEnabled, HMACSecret: "s", Manifest: m}, nil, nil))
	url := "http://127.0.0.1:1"
	if body != "" {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		t.Cleanup(srv.Close)
		url = srv.URL
	}
	tickets := &ticket.Service{DB: p.db, Audit: p.audit, Now: func() time.Time { return *p.now }, Launcher: ticket.Launcher{Domain: "example.org"},
		Holds: func(_ context.Context, subject, _ string) (bool, error) { return subject == "user:carol", nil }}
	p.ui.Tickets = tickets
	p.ui.Overview = &overview.Service{Registry: providers{{ModuleID: mod, URL: url}}, DB: p.db, Grants: tickets, Now: p.ui.Now, Log: p.ui.Log}
	return p
}

func TestAttentionUnreachableFilesAndEntityAreNoRowForReaders(t *testing.T) {
	for mod, c := range map[string]struct{ reader, actor []string }{
		"files":  {[]string{"files.read"}, []string{"files.read", "files.write"}},
		"entity": {[]string{"entity.read", "entity.sensitive-read"}, []string{"entity.read", "entity.write"}},
	} {
		p := oneModule(t, mod, "", c.reader...)
		got := p.attentionOf(p.loginAs("carol"))
		if strings.Contains(got, "Unknown: could not be checked") || !strings.Contains(got, "may be incomplete") {
			t.Errorf("a reader of %s:\n%s", mod, got)
		}
		p = oneModule(t, mod, "", c.actor...)
		if got := p.attentionOf(p.loginAs("carol")); !strings.Contains(got, "Unknown: could not be checked") {
			t.Errorf("someone who acts in %s:\n%s", mod, got)
		}
	}
}

func TestAttentionTakesAnIncompleteAnswerAsUnknown(t *testing.T) {
	for _, body := range []string{
		`{"version":1}`,
		`{"version":1,"figures":[]}`,
		`{"version":1,"figures":[{"key":"work.urgent_overdue"},{"key":"work.urgent_open","count":0}]}`,
		`{"version":1,"figures":[{"key":"work.urgent_open","count":0}]}`,
	} {
		p := oneModule(t, "work", body, "work.read", "work.write")
		got := p.attentionOf(p.loginAs("carol"))
		if !strings.Contains(got, `<th scope="row">Work</th>`) || !strings.Contains(got, "Unknown: could not be checked") || strings.Contains(got, "Nothing needs your attention") {
			t.Errorf("%s:\n%s", body, got)
		}
	}
	// Someone who could not act on the figure gets no row, and is not told it is all clear either.
	p := oneModule(t, "work", `{"version":1,"figures":[{"key":"work.urgent_overdue"}]}`, "work.read")
	if got := p.attentionOf(p.loginAs("carol")); strings.Contains(got, "Unknown: could not be checked") || strings.Contains(got, "Nothing needs your attention") {
		t.Errorf("a reader:\n%s", got)
	}
	// A person a module has nothing for gets an empty answer, which is not missing anything.
	p = oneModule(t, "work", `{"version":1,"figures":[]}`, "work.read")
	if got := p.attentionOf(p.loginAs("carol")); !strings.Contains(got, "Nothing needs your attention") || strings.Contains(got, "may be incomplete") {
		t.Errorf("nothing for a reader:\n%s", got)
	}
}

func TestAttentionLeavesOutWhatTheModuleSaysThePersonCannotResolve(t *testing.T) {
	board := []string{"equity.read", "equity.approve", "equity.sensitive-read", "equity.admin", "equity.board"}
	for body, listed := range map[string]bool{
		`{"version":1,"figures":[{"key":"grants.pending_approval","count":2,"actionable":false}]}`: false,
		`{"version":1,"figures":[{"key":"grants.pending_approval","count":2}]}`:                    true,
	} {
		p := oneModule(t, "equity", body, board...)
		got := p.attentionOf(p.loginAs("carol"))
		if strings.Contains(got, "Grants waiting for approval") != listed || strings.Contains(got, "may be incomplete") {
			t.Errorf("%s:\n%s", body, got)
		}
	}
}

func TestAttentionSaysALinkCouldNotBeLookedUp(t *testing.T) {
	p := oneModule(t, "work", `{"version":1,"figures":[{"key":"work.urgent_overdue","count":2}]}`, "work.read", "work.write")
	broken, err := store.Open(context.Background(), ":memory:")
	must(t, err)
	must(t, broken.Close())
	p.ui.Tickets = &ticket.Service{DB: broken, Audit: p.audit}
	got := p.attentionOf(p.loginAs("carol"))
	if !strings.Contains(got, "Overdue P0 and P1 issues") || !strings.Contains(got, "Link unavailable") || strings.Contains(got, "No web page for this") {
		t.Errorf("the apps could not be listed:\n%s", got)
	}
}

func TestAttentionDoesNotCallAFailedDisableAFailedInstall(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	m := store.Module{ID: "wiki", Version: "1", Namespace: "mod-wiki", ServiceAccount: "wiki", State: store.StateEnabled, HMACSecret: "s", Manifest: config.Module{ID: "wiki"}}
	must(t, p.db.UpsertModule(ctx, m, nil, nil))
	// What the reconciler records when disabling fails.
	must(t, p.db.SetModuleState(ctx, "wiki", store.StateFailed, "uninstall: timed out"))
	got := p.attentionOf(p.loginAs("alice"))
	if !strings.Contains(got, "Module wiki") || strings.Contains(got, "install or upgrade") {
		t.Errorf("a failed disable:\n%s", got)
	}
}

// A failed upgrade of a running module is rolled back, and the next run, which only holds the retry,
// succeeds: the module stays on the list until an upgrade does.
func TestAttentionKeepsAFailedUpgradeThroughTheHeldRetry(t *testing.T) {
	p := newPUI(t)
	ctx := context.Background()
	must(t, p.rb.Grant(ctx, "root", "user:alice", "operator", ""))
	fk := reconcile.NewFakeInstaller()
	rec := reconcile.New(p.db, registry.New(p.db, ""), p.audit, fk)
	rec.Backoff = true
	mod := &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) { return backup.DumpRun{RunID: "r", At: *p.now, OK: true}, nil }}
	apply := func(version string, permissions ...string) reconcile.Result {
		t.Helper()
		man := &config.Module{ID: "work", Version: version, Permissions: permissions}
		res, err := rec.Apply(ctx, reconcile.Desired{Company: &config.Company{Name: "T", Modules: map[string]config.ModuleEntry{"work": {}}},
			Manifests: map[string]*config.Module{"work": man}}, reconcile.Options{})
		mod.RecordReconcile(ctx, res, err)
		return res
	}
	alice := p.loginAs("alice")
	listed := func(when string, want bool) {
		t.Helper()
		for _, m := range []*modmgr.Service{mod, nil} { // with module management, and without
			p.ui.Mod = m
			got := p.attentionOf(alice)
			if strings.Contains(got, "Module work") != want || strings.Contains(got, "The last upgrade failed") != want {
				t.Errorf("%s (module management %v):\n%s", when, m != nil, got)
			}
		}
	}
	// held applies the same failing upgrade again: nothing runs and the run records success.
	held := func(version string, permissions ...string) {
		t.Helper()
		res := apply(version, permissions...)
		h, err := mod.Status(ctx)
		must(t, err)
		if len(res.Held) != 1 || res.Held[0].Held != reconcile.HeldRetry || h.Reconcile == nil || !h.Reconcile.OK {
			t.Fatalf("not a held retry: %+v %+v", res, h.Reconcile)
		}
	}
	apply("1")
	listed("installed", false)
	// The installer fails and rolls back.
	fk.FailEnable["work"] = errors.New("rollout timed out")
	apply("2")
	held("2")
	listed("held after a rollback", true)
	delete(fk.FailEnable, "work")
	apply("1") // company.yaml reverted
	listed("reverted", false)
	// Refused before anything is installed.
	apply("2", "platform.view")
	held("2", "platform.view")
	listed("held after a refusal", true)
	apply("1")
	listed("reverted after a refusal", false)
	fk.FailEnable["work"] = errors.New("rollout timed out")
	apply("3")
	delete(fk.FailEnable, "work")
	*p.now = p.now.Add(2 * time.Minute) // past the backoff
	apply("3")
	alice = p.loginAs("alice")
	listed("after the retry succeeded", false)
}

type noCompanyStore struct {
	modmgr.CompanyStore
	err error
}

func (s noCompanyStore) Get(context.Context) (modmgr.Snapshot, error) {
	return modmgr.Snapshot{}, s.err
}

func TestAttentionWithNoReconcileRecordedIsUnknownUnlessThereIsNothingToApply(t *testing.T) {
	p := newPUI(t)
	must(t, p.rb.Grant(context.Background(), "root", "user:alice", "operator", ""))
	mod := &modmgr.Service{DB: p.db, Now: p.ui.Now, LastDump: func() (backup.DumpRun, error) { return backup.DumpRun{RunID: "r", At: *p.now, OK: true}, nil }}
	p.ui.Mod = mod
	alice := p.loginAs("alice")
	for name, c := range map[string]struct {
		store  modmgr.CompanyStore
		silent bool
	}{
		"no company.yaml":    {noCompanyStore{err: modmgr.ErrNoCompany}, true},
		"a company.yaml":     {noCompanyStore{}, false},
		"an unreadable one":  {noCompanyStore{err: errors.New("no answer")}, false},
		"no store to ask in": {nil, false},
	} {
		mod.Company = c.store
		got := p.attentionOf(alice)
		if strings.Contains(got, "Applying company.yaml") == c.silent || strings.Contains(got, "Nothing needs your attention") != c.silent {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

func TestAttentionShowsNoLeadsRowToWhoeverCannotWorkThem(t *testing.T) {
	p := oneModule(t, "forms", "", "leads.read")
	// The person's rights in the module cannot be read.
	p.ui.Tickets.Holds = func(context.Context, string, string) (bool, error) { return false, errors.New("database is locked") }
	got := p.attentionOf(p.loginAs("carol"))
	if strings.Contains(got, "No web page for this") || strings.Contains(got, ">Forms<") || !strings.Contains(got, "may be incomplete") {
		t.Errorf("not an operator:\n%s", got)
	}
}
