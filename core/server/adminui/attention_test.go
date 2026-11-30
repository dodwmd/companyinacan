package adminui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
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
	"github.com/dodwmd/companyinacan/core/server/store"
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
		"Emails given up that can be sent again", `href="/email"`,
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
		if len(f.Act) == 0 {
			continue
		}
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "modules", f.Module, "module.yaml"))
		must(t, err)
		for _, perm := range f.Act {
			if !f.Attention || !strings.Contains(string(b), perm) {
				t.Errorf("%s: %q is not a permission of %s, or the figure needs no attention", f.Key, perm, f.Module)
			}
		}
		if !f.ActionableBy(f.Act[:1]) || f.ActionableBy([]string{f.Module + ".read"}) {
			t.Errorf("%s: who can act", f.Key)
		}
	}
}
