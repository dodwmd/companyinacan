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

// leaverDeletion sets up a privileged leaver started by initiator whose deletion is due.
func leaverDeletion(t *testing.T, h *harness, initiator string) {
	t.Helper()
	h.dir.put(person(alice, "former", "alice@example.com"))
	h.linkAccounts(alice, "app-a")
	h.accountGone(alice, "app-b")
	h.addGroup("admins", alice)
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: "k1", Initiator: initiator, EffectiveDate: "2026-06-10"}); err != nil {
		t.Fatal(err)
	}
	h.settle()
	h.clk.add(48 * time.Hour)
	h.settle()
}

func stepOf(t *testing.T, h *harness, op, arg string) Step {
	t.Helper()
	for _, s := range h.onlyRun().Steps {
		if s.Op == op && s.Arg == arg && s.Connector == "app-a" {
			return s
		}
	}
	t.Fatalf("no %s step", op)
	return Step{}
}

// The decision is refused when a delegate approved for the subject or the initiator.
func TestADelegatedApprovalForAnInvolvedPersonIsRejected(t *testing.T) {
	for name, forWhom := range map[string]string{"subject": aliceAccount, "subject, other case": "user:SSO-AAAA", "person id": "party:" + alice, "initiator": "user:ops", "initiator, other case": "user:OPS"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
			leaverDeletion(t, h, "user:ops")
			h.mustEvent(EventApprovalDecided, map[string]any{"request_id": stepOf(t, h, opDeleteAccount, "").ApprovalID, "type": "privileged-leaver", "outcome": "approved",
				"approvers": []string{"user:friend"}, "on_behalf_of": []string{forWhom}})
			h.settle()
			if st := stepOf(t, h, opDeleteAccount, ""); h.a.count("delete_account") != 0 || st.State != StepRejected || st.ErrorCode != "separation_of_duties" {
				t.Fatalf("deletes %d, step %+v", h.a.count("delete_account"), st)
			}
		})
	}
}

// core is can-core's approvals engine behind its module API, wired to the provisioning engine the
// way a deployment is: modclient in, approval.decided.v1 out.
type core struct {
	t   *testing.T
	h   *harness
	db  *store.DB
	eng *approvals.Engine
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
	c := &core{t: t, h: h, db: db, eng: approvals.New(db, al, approvals.Deps{Roles: rb, Perms: rb, Bus: bus, Now: h.clk.now})}
	reg := registry.New(db, "http://can-core")
	m := config.Module{ID: "provisioning", Name: "provisioning", Version: "1", Permissions: []string{"provision.admin"},
		Roles: map[string][]string{"admin": {"provision.admin"}},
		Approvals: []config.ManifestApproval{{Type: "privileged-access", DefaultChain: []string{"admin"}},
			{Type: "privileged-leaver", DefaultChain: []string{"admin"}}}}
	if err := reg.Register(ctx, store.Module{ID: m.ID, Version: m.Version, Namespace: "mod-" + m.ID, ServiceAccount: m.ID, State: store.StateEnabled, HMACSecret: "s", Manifest: m}); err != nil {
		t.Fatal(err)
	}
	for _, a := range admins {
		if err := rb.Grant(ctx, rbac.CLIActor, a, "provisioning:admin", ""); err != nil {
			t.Fatal(err)
		}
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

func (c *core) delegate(from, to string) {
	c.t.Helper()
	if _, err := c.eng.Delegate(context.Background(), from, to, c.h.clk.now(), c.h.clk.now().Add(time.Hour)); err != nil {
		c.t.Fatal(err)
	}
}

// deliver hands the one approval.decided.v1 event to the provisioning engine.
func (c *core) deliver() {
	c.t.Helper()
	var id, data string
	if err := c.db.QueryRowContext(context.Background(), `SELECT id, data_json FROM events WHERE type=?`, EventApprovalDecided).Scan(&id, &data); err != nil {
		c.t.Fatal(err)
	}
	if err := c.h.eng.HandleEvent(context.Background(), modclient.Event{ID: id, Type: EventApprovalDecided, Source: "can-core", Data: json.RawMessage(data)}); err != nil {
		c.t.Fatal(err)
	}
	c.h.settle()
}

// End to end, for the deletion of a leaver and for a privileged grant: the subject or the initiator
// delegates to someone with no role, can-core takes the delegate's vote, and the module refuses it, so
// the privileged step never runs. The vote has ended the request.
func TestDelegatedSelfApprovalNeverRunsAPrivilegedStep(t *testing.T) {
	ctx := context.Background()
	for _, delegator := range []string{aliceAccount, "user:ops"} {
		for _, kind := range []Kind{KindLeaver, KindJoiner} {
			t.Run(delegator+" "+string(kind), func(t *testing.T) {
				h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
				c := newCore(t, h, delegator, "user:boss")
				op, arg, ran := opDeleteAccount, "", "delete_account"
				if kind == KindLeaver {
					leaverDeletion(t, h, "user:ops")
				} else {
					op, arg, ran = opAddGroup, "admins", "add_group:admins"
					h.dir.put(person(alice, "onboarding", "alice@example.com"))
					h.addGroup("admins", alice)
					if _, _, err := h.eng.Start(ctx, StartRequest{Kind: kind, PartyID: alice, Trigger: "api", Key: "j1", Initiator: "user:ops"}); err != nil {
						t.Fatal(err)
					}
					h.settle()
				}
				c.delegate(delegator, "user:friend")
				id := stepOf(t, h, op, arg).ApprovalID
				if _, err := c.eng.Decide(ctx, id, "user:friend", "approve", ""); err != nil {
					t.Fatal(err)
				}
				c.deliver()
				if st := stepOf(t, h, op, arg); h.a.count(ran) != 0 || st.State != StepRejected || st.ErrorCode != "separation_of_duties" {
					t.Fatalf("%s ran %d times, step %+v", ran, h.a.count(ran), st)
				}
				if _, err := c.eng.Decide(ctx, id, "user:boss", "approve", ""); !errors.Is(err, approvals.ErrNotPending) {
					t.Fatalf("the request is still open: %v", err)
				}
			})
		}
	}
}
