package provision

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/server/approvals"
	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/events"
	"github.com/dodwmd/companyinacan/core/server/modauth"
	"github.com/dodwmd/companyinacan/core/server/moduleapi"
	"github.com/dodwmd/companyinacan/core/server/rbac"
	"github.com/dodwmd/companyinacan/core/server/registry"
	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/server/tokenreview"
)

const aliceAccount = "user:sso-aaaa" // what person(alice, ...) links

// leaverDeletion sets up a privileged leaver whose deletion is due, started by initiator ("" = by
// the offboarding event).
func leaverDeletion(t *testing.T, h *harness, initiator string) {
	t.Helper()
	h.dir.put(person(alice, "former", "alice@example.com"))
	h.linkAccounts(alice, "app-a")
	h.accountGone(alice, "app-b")
	h.addGroup("admins", alice)
	if initiator == "" {
		h.mustEvent(EventPersonOffboarded, map[string]any{"party_id": alice, "kind": "employee", "effective_date": "2026-06-10"})
	} else if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: "k1", Initiator: initiator, EffectiveDate: "2026-06-10"}); err != nil {
		t.Fatal(err)
	}
	h.settle()
	h.clk.add(48 * time.Hour)
	h.settle()
}

func deletionStep(t *testing.T, h *harness) Step {
	t.Helper()
	for _, s := range h.onlyRun().Steps {
		if s.Op == opDeleteAccount && s.Connector == "app-a" {
			return s
		}
	}
	t.Fatal("no deletion step")
	return Step{}
}

// The decision is refused when a delegate approved for the subject or the initiator.
func TestADelegatedApprovalForAnInvolvedPersonIsRejected(t *testing.T) {
	for name, forWhom := range map[string]string{"subject": aliceAccount, "subject, other case": "user:SSO-AAAA", "person id": "party:" + alice, "initiator": "user:ops"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
			leaverDeletion(t, h, "user:ops")
			h.mustEvent(EventApprovalDecided, map[string]any{"request_id": deletionStep(t, h).ApprovalID, "type": "privileged-leaver", "outcome": "approved",
				"approvers": []string{"user:friend"}, "on_behalf_of": []string{forWhom}})
			h.settle()
			if st := deletionStep(t, h); h.a.count("delete_account") != 0 || st.State != StepRejected || st.ErrorCode != "separation_of_duties" {
				t.Fatalf("deletes %d, step %+v", h.a.count("delete_account"), st)
			}
		})
	}
}

func TestApprovalRequestExcludesTheSubjectAndTheInitiator(t *testing.T) {
	for initiator, want := range map[string][]string{
		"user:ops":      {aliceAccount, "user:ops"},
		"":              {aliceAccount},
		"svc:api-token": {aliceAccount}, // not an account: can-core would refuse the request
		aliceAccount:    {aliceAccount},
	} {
		h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
		leaverDeletion(t, h, initiator)
		if len(h.appr.created) != 1 || !reflect.DeepEqual(h.appr.created[0].Exclude, want) {
			t.Fatalf("initiator %q: %+v, want %v", initiator, h.appr.created, want)
		}
	}
}

// While the directory cannot say who the person is, nobody is asked: the request would lack the
// exclusion.
func TestNoApprovalIsAskedWhileTheDirectoryIsDown(t *testing.T) {
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	h.dir.put(person(alice, "former", "alice@example.com"))
	h.linkAccounts(alice, "app-a")
	h.accountGone(alice, "app-b")
	h.addGroup("admins", alice)
	h.mustEvent(EventPersonOffboarded, map[string]any{"party_id": alice, "kind": "employee", "effective_date": "2026-06-10"})
	h.settle()
	h.dir.down = true
	h.clk.add(48 * time.Hour)
	h.settle()
	if st := deletionStep(t, h); len(h.appr.created) != 0 || st.State != StepPending {
		t.Fatalf("approvals %+v, step %+v", h.appr.created, st)
	}
	h.dir.down = false
	h.clk.add(time.Minute)
	h.settle()
	if len(h.appr.created) != 1 || len(h.appr.created[0].Exclude) != 1 {
		t.Fatalf("approvals %+v", h.appr.created)
	}
}

// core is can-core's approvals engine behind its module API, wired to the provisioning engine the
// way a deployment is: modclient in, approval.decided.v1 out.
type core struct {
	t    *testing.T
	h    *harness
	db   *store.DB
	rb   *rbac.Service
	eng  *approvals.Engine
	seen map[string]bool
}

func newCore(t *testing.T, h *harness, admins ...string) *core {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	al := audit.New(db)
	rb := rbac.New(db, al, rbac.Options{BreakGlass: true})
	bus := events.NewBus(db)
	c := &core{t: t, h: h, db: db, rb: rb, seen: map[string]bool{},
		eng: approvals.New(db, al, approvals.Deps{Roles: rb, Perms: rb, Bus: bus, Now: h.clk.now})}
	reg := registry.New(db, "http://can-core")
	m := config.Module{ID: "provisioning", Name: "provisioning", Version: "1", Permissions: []string{"provision.admin"},
		Roles: map[string][]string{"admin": {"provision.admin"}},
		Approvals: []config.ManifestApproval{{Type: "privileged-access", DefaultChain: []string{"admin"}},
			{Type: "privileged-leaver", DefaultChain: []string{"admin"}}}}
	if err := reg.Register(ctx, store.Module{ID: m.ID, Version: m.Version, Namespace: "mod-" + m.ID, ServiceAccount: m.ID, State: store.StateEnabled, HMACSecret: "s", Manifest: m}); err != nil {
		t.Fatal(err)
	}
	for _, a := range admins {
		c.grant(a)
	}
	tr := tokenreview.NewFake()
	tr.Add("tok", "mod-provisioning", "provisioning")
	srv := httptest.NewServer((&moduleapi.Server{Auth: modauth.New(tr, db), Registry: reg, Bus: bus, RBAC: rb, Approvals: c.eng,
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}).Handler())
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.eng.Approvals = &modclient.Client{BaseURL: srv.URL, TokenFile: tokenFile, ModuleID: "provisioning"}
	return c
}

func (c *core) grant(subject string) {
	c.t.Helper()
	if err := c.rb.Grant(context.Background(), rbac.CLIActor, subject, "provisioning:admin", ""); err != nil {
		c.t.Fatal(err)
	}
}

func (c *core) delegate(from, to string) {
	c.t.Helper()
	if _, err := c.eng.Delegate(context.Background(), from, to, c.h.clk.now(), c.h.clk.now().Add(time.Hour)); err != nil {
		c.t.Fatal(err)
	}
}

// deliver hands every new approval.decided.v1 event to the provisioning engine.
func (c *core) deliver() {
	c.t.Helper()
	rows, err := c.db.QueryContext(context.Background(), `SELECT id, data_json FROM events WHERE type=?`, EventApprovalDecided)
	if err != nil {
		c.t.Fatal(err)
	}
	var evs []modclient.Event
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			c.t.Fatal(err)
		}
		if !c.seen[id] {
			c.seen[id] = true
			evs = append(evs, modclient.Event{ID: id, Type: EventApprovalDecided, Source: "can-core", Data: json.RawMessage(data)})
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		c.t.Fatal(err)
	}
	for _, ev := range evs {
		if err := c.h.eng.HandleEvent(context.Background(), ev); err != nil {
			c.t.Fatal(err)
		}
	}
}

// End to end: neither the subject nor the initiator gets their own step approved through a
// delegation (the engine refuses at decision time), and a second person still can.
func TestEngineRefusesDelegatesOfTheSubjectAndTheInitiator(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	c := newCore(t, h, aliceAccount, "user:ops", "user:boss")
	leaverDeletion(t, h, "user:ops")
	c.delegate(aliceAccount, "user:friend")
	c.delegate("user:ops", "user:mate")
	id := deletionStep(t, h).ApprovalID
	if id == "" {
		t.Fatalf("no approval: %+v", deletionStep(t, h))
	}
	for _, who := range []string{aliceAccount, "user:ops", "user:friend", "user:mate"} {
		if _, err := c.eng.Decide(ctx, id, who, "approve", ""); !errors.Is(err, approvals.ErrSelfApproval) {
			t.Errorf("%s decided: %v", who, err)
		}
		c.deliver()
		h.settle()
	}
	if h.a.count("delete_account") != 0 {
		t.Fatal("deleted with the subject's or the initiator's approval")
	}
	if _, err := c.eng.Decide(ctx, id, "user:boss", "approve", ""); err != nil {
		t.Fatal(err)
	}
	c.deliver()
	h.settle()
	if h.a.count("delete_account") != 1 || h.onlyRun().State != RunSucceeded {
		t.Fatalf("deletes %d, state %s", h.a.count("delete_account"), h.onlyRun().State)
	}
}

// With nobody but the initiator to ask, the step is refused rather than left waiting, and a retry
// succeeds once someone else holds the role.
func TestSoleAdminInitiatorIsRefusedAndRetryable(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	c := newCore(t, h, "user:ops")
	leaverDeletion(t, h, "user:ops")
	if st := deletionStep(t, h); st.State != StepRejected || st.ErrorCode != "approval_refused" || h.a.count("disable_account") != 1 {
		t.Fatalf("step %+v, disables %d", st, h.a.count("disable_account"))
	}
	c.grant("user:boss")
	if err := h.eng.RetryRun(ctx, "user:ops", h.onlyRun().ID); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if _, err := c.eng.Decide(ctx, deletionStep(t, h).ApprovalID, "user:boss", "approve", ""); err != nil {
		t.Fatal(err)
	}
	c.deliver()
	h.settle()
	if h.a.count("delete_account") != 1 {
		t.Fatalf("step %+v", deletionStep(t, h))
	}
}

// can-core took the request but the module never recorded it, and the account link changed before
// the retry: the retry opens a new request (the same key with another body would be refused).
func TestRetryAfterAnAccountLinkChangeIsNotRefused(t *testing.T) {
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	newCore(t, h, "user:boss")
	leaverDeletion(t, h, "")
	first := deletionStep(t, h)
	lose := func() {
		h.exec(`UPDATE steps SET state='pending', approval_id='' WHERE approval_id<>''`)
		h.exec(`UPDATE runs SET state='pending'`)
		h.clk.add(time.Minute)
		h.settle()
	}
	lose()
	if st := deletionStep(t, h); st.ApprovalID != first.ApprovalID {
		t.Fatalf("an unchanged retry opened another request: %+v, first %s", st, first.ApprovalID)
	}
	p := person(alice, "former", "alice@example.com")
	p.SSOSubject = "user:alice.new"
	h.dir.put(p)
	lose()
	if st := deletionStep(t, h); st.State != StepAwaiting || st.ApprovalID == "" || st.ApprovalID == first.ApprovalID {
		t.Fatalf("step after the link changed: %+v", st)
	}
}
