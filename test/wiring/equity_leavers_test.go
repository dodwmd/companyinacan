package wiring

// Offboarding (people) -> can-core -> signed webhook -> equity lists the leaver's grants and changes
// none of them (specs/080-equity-leavers): the real people service, bus and equity manifest.

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/equity"
	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/people"
)

func TestALeaversGrantsAreListedInEquity(t *testing.T) {
	w := newWorld(t)
	svc, disp, _ := newPeople(t, w)

	man, _, secret := w.register("equity")
	kr, err := equity.ParseKeyring("k1 000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n")
	if err != nil {
		t.Fatal(err)
	}
	eq, err := equity.Open(filepath.Join(t.TempDir(), "equity.db"), equity.Options{Keyring: kr})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eq.Close() })
	tokens := &equity.StaticTokens{}
	const hrTok, boardTok = "hr-token-0123456789abcdefghij", "board-token-0123456789abcdefgh"
	tokens.Add(hrTok, equity.Principal{Subject: "user:hana", Roles: []string{equity.RoleHR}})
	tokens.Add(boardTok, equity.Principal{Subject: "user:bea", Roles: []string{equity.RoleBoard}})
	h := (&equity.API{Svc: eq, Auth: tokens, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Can: &modclient.Receiver{Secret: secret, Handle: eq.CanEventHandler()}}).Handler()
	w.serve(man, h)

	hr := people.Actor{Subject: "user:hr", Roles: []string{people.RoleHR}}
	p, err := svc.CreatePerson(w.ctx, hr, people.PersonInput{Kind: "employee", Status: people.StActive, GivenName: "Ada", FamilyName: "Example", SSOSubject: "user:ada", StartDate: "2025-01-06"})
	if err != nil {
		t.Fatal(err)
	}
	id := func(m map[string]any) string { s, _ := m["id"].(string); return s }
	ent := id(mustCall(t, h, 201, boardTok, "POST", "/v1/entities", map[string]any{"name": "Example", "currency": "USD"}))
	stk := id(mustCall(t, h, 201, hrTok, "POST", "/v1/entities/"+ent+"/stakeholders", map[string]any{"kind": "employee", "person_id": p.ID, "name": "Ada Example"}))
	class := id(mustCall(t, h, 201, boardTok, "POST", "/v1/entities/"+ent+"/share-classes", map[string]any{"name": "Common", "kind": "common", "par_minor": 1, "currency": "USD", "authorised": "100000"}))
	plan := id(mustCall(t, h, 201, boardTok, "POST", "/v1/entities/"+ent+"/plans", map[string]any{"name": "Plan", "class_id": class, "authorised": "10000", "adopted_on": "2026-01-02"}))
	grant := id(mustCall(t, h, 201, hrTok, "POST", "/v1/plans/"+plan+"/grants", map[string]any{
		"stakeholder_id": stk, "type": "NSO", "quantity": "480", "strike_minor": 125, "currency": "USD", "grant_date": "2026-01-15", "vesting_start": "2026-01-15",
		"schedule": map[string]any{"kind": "periodic", "months": 48, "cliff_months": 12, "interval": "monthly"}, "expiry_date": "2036-01-15",
	}))

	listed := func() []any { return mustCall(t, h, 200, hrTok, "GET", "/v1/leavers", nil)["items"].([]any) }
	deliver := func() {
		t.Helper()
		if _, err := svc.DeliverPending(w.ctx, disp); err != nil {
			t.Fatal(err)
		}
		w.pump()
	}
	change := func(to people.Status) {
		t.Helper()
		if _, err := svc.ChangeStatus(w.ctx, hr, p.ID, to, "", ""); err != nil {
			t.Fatal(err)
		}
		deliver()
	}
	state := func() string {
		t.Helper()
		l := listed()
		if len(l) != 1 {
			t.Fatalf("%d leavers", len(l))
		}
		return l[0].(map[string]any)["state"].(string)
	}
	change(people.StOffboarding)
	if s := state(); s != equity.LeaverLeaving {
		t.Fatalf("state %s", s)
	}
	change(people.StActive) // called off
	if n := len(listed()); n != 0 {
		t.Fatalf("%d listed after the call-off", n)
	}
	change(people.StOffboarding)
	change(people.StFormer)
	if s := state(); s != equity.LeaverLeft {
		t.Fatalf("state %s", s)
	}
	if got := listed()[0].(map[string]any)["leaving_on"]; got != time.Now().UTC().Format(time.DateOnly) {
		t.Fatalf("leaving_on %v", got)
	}
	g := mustCall(t, h, 200, hrTok, "GET", "/v1/grants/"+grant, nil)
	if g["status"] != "draft" || g["termination_date"] != nil {
		t.Fatalf("the events changed the grant: %v", g)
	}
	w.noPersonalDataInCanCore("Ada", "user:ada")

	if _, err := svc.RequestErasure(w.ctx, people.Actor{Subject: "user:admin", Roles: []string{people.RoleHR, people.RoleAdmin}}, p.ID); err != nil {
		t.Fatal(err)
	}
	deliver()
	if s := state(); s != equity.LeaverErased || listed()[0].(map[string]any)["leaving_on"] != nil {
		t.Fatalf("after erasure: %v", listed())
	}
}
