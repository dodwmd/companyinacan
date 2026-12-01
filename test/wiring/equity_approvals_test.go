package wiring

// Option grants through the real approvals engine (specs/076-equity-approvals): equity's real
// manifest, can-core's real permission check, delegation and signed decision. The people directory
// is faked.

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/equity"
	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/server/rbac"
)

type fakePeople map[string]string // sso_subject -> person id

func (f fakePeople) PersonForSubject(_ context.Context, sub string) (string, error) {
	return f[sub], nil
}
func (f fakePeople) PersonExists(context.Context, string) (bool, error) { return true, nil }

func TestEquityGrantApprovalThroughTheEngine(t *testing.T) {
	w := newWorld(t)
	man, can, secret := w.register("equity")
	kr, err := equity.ParseKeyring("k1 000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := fakePeople{
		"user:hana": "pers_000000000000000000000001", "user:bea": "pers_000000000000000000000002",
		"user:bob": "pers_000000000000000000000003", "user:temp": "pers_000000000000000000000004",
		"user:holly": "pers_000000000000000000000005",
		"user:olive": "pers_000000000000000000000006",
	}
	svc, err := equity.Open(filepath.Join(t.TempDir(), "equity.db"), equity.Options{Keyring: kr, Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if !svc.UseCore(can, slog.New(slog.NewTextHandler(io.Discard, nil))) {
		t.Fatal("not wired")
	}
	api := &equity.API{Svc: svc, Auth: &equity.CanAuth{In: &modclient.Introspector{API: can}}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Can: &modclient.Receiver{Secret: secret, Handle: svc.CanEventHandler()}}
	h := api.Handler()
	w.serve(man, h)

	boardPerms := []string{"equity.board", "equity.read", "equity.approve", "equity.sensitive-read", "equity.admin"}
	w.grant("hana", "equity:hr")
	w.grant("bea", "equity:board")
	w.grant("bob", "equity:board")
	hr := w.token("hana", "equity", "equity.read", "equity.write", "equity.sensitive-read", "equity.self-read")
	bea := w.token("bea", "equity", boardPerms...)
	bob := w.token("bob", "equity", boardPerms...)
	if _, err := w.db.CreateAdmin(w.ctx, "temp", "x", "y"); err != nil { // an account with no equity permission: the delegate
		t.Fatal(err)
	}

	id := func(m map[string]any) string { s, _ := m["id"].(string); return s }
	ent := id(mustCall(t, h, 201, bea, "POST", "/v1/entities", map[string]any{"name": "Example", "currency": "USD"}))
	class := id(mustCall(t, h, 201, bea, "POST", "/v1/entities/"+ent+"/share-classes", map[string]any{"name": "Common", "kind": "common", "par_minor": 1, "currency": "USD", "authorised": "100000"}))
	plan := id(mustCall(t, h, 201, bea, "POST", "/v1/entities/"+ent+"/plans", map[string]any{"name": "Plan", "class_id": class, "authorised": "10000", "adopted_on": "2026-01-02"}))
	stk := id(mustCall(t, h, 201, hr, "POST", "/v1/entities/"+ent+"/stakeholders", map[string]any{"kind": "employee", "person_id": dir["user:holly"], "name": "Holly Holder"}))
	mustCall(t, h, 200, bea, "POST", "/v1/stakeholders/"+stk+"/verify-person", nil)

	pending := func() string {
		g := id(mustCall(t, h, 201, hr, "POST", "/v1/plans/"+plan+"/grants", map[string]any{
			"stakeholder_id": stk, "type": "NSO", "quantity": "480", "strike_minor": 125, "currency": "USD", "grant_date": "2026-01-15", "vesting_start": "2026-01-15",
			"schedule": map[string]any{"kind": "periodic", "months": 48, "cliff_months": 12, "interval": "monthly"}, "expiry_date": "2036-01-15",
		}))
		mustCall(t, h, 200, hr, "POST", "/v1/grants/"+g+"/submit", nil)
		return g
	}
	// inbox sends the queued request and returns its id in can-core.
	inbox := func() string {
		t.Helper()
		if err := svc.SyncApprovals(w.ctx); err != nil {
			t.Fatal(err)
		}
		var apr string
		if err := w.db.QueryRowContext(w.ctx, `SELECT id FROM approval_requests WHERE module_id = 'equity' AND status = 'pending'`).Scan(&apr); err != nil {
			t.Fatalf("no request in the inbox: %v", err)
		}
		return apr
	}
	decide := func(apr, who string) {
		t.Helper()
		if _, err := w.eng.Decide(w.ctx, apr, who, "approve", ""); err != nil {
			t.Fatal(err)
		}
		w.pump()
	}

	// A delegate without equity.board may vote in the engine for a board member: equity refuses it.
	first := pending()
	apr := inbox()
	if _, err := w.eng.Delegate(w.ctx, "user:bob", "user:temp", time.Now().Add(-time.Minute), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.eng.Decide(w.ctx, apr, "user:hana", "approve", ""); err == nil {
		t.Fatal("the submitter could decide")
	}
	decide(apr, "user:temp")
	mustCall(t, h, 409, bea, "POST", "/v1/grants/"+first+"/approve", nil)
	mustCall(t, h, 200, bea, "POST", "/v1/grants/"+first+"/reject", map[string]any{"reason": "not the board's vote"})

	// A board member's vote, then the board step in equity.
	second := pending()
	apr = inbox()
	mustCall(t, h, 409, bea, "POST", "/v1/grants/"+second+"/approve", nil)
	decide(apr, "user:bob")
	if got := mustCall(t, h, 200, hr, "GET", "/v1/grants/"+second, nil)["status"]; got != "pending_approval" {
		t.Fatalf("status after the vote = %v", got)
	}
	got := mustCall(t, h, 200, bob, "POST", "/v1/grants/"+second+"/approve", nil)
	if got["status"] != "approved" || got["approval_ref"] != apr {
		t.Fatalf("grant = %v", got)
	}
	w.noPersonalDataInCanCore("Holly", dir["user:holly"])

	// The only board member left is granted options: equity knows their account (they confirmed a
	// holder), excludes it, and the real engine falls back to the owner.
	if err := w.rb.Revoke(w.ctx, rbac.CLIActor, "user:bob", "equity:board", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.CreateAdmin(w.ctx, "olive", "x", "y"); err != nil {
		t.Fatal(err)
	}
	w.grant("olive", "owner")
	own := id(mustCall(t, h, 201, hr, "POST", "/v1/entities/"+ent+"/stakeholders", map[string]any{"kind": "founder", "person_id": dir["user:bea"], "name": "Bea Founder"}))
	olive := w.token("olive", "equity", boardPerms...)
	mustCall(t, h, 200, olive, "POST", "/v1/stakeholders/"+own+"/verify-person", nil)
	stk = own
	third := pending()
	apr = inbox()
	if _, err := w.eng.Decide(w.ctx, apr, "user:bea", "approve", ""); err == nil {
		t.Fatal("the holder could decide")
	}
	decide(apr, "user:olive")
	mustCall(t, h, 200, olive, "POST", "/v1/grants/"+third+"/approve", nil)
}
