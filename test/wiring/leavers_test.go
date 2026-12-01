package wiring

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/dodwmd/companyinacan/core/people"
	"github.com/dodwmd/companyinacan/core/work"
)

// person.offboarded and person.erased (people) -> can-core -> signed webhook -> the tracker lists,
// and then forgets, the open work of the person who left (specs/079-hire-leave).
func TestALeaversOpenWorkIsListedInTheTracker(t *testing.T) {
	w := newWorld(t)
	svc, disp, _ := newPeople(t, w)

	man, can, secret := w.register("work")
	cfg := work.DefaultConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "work.db")
	const admin = "admin-token-0123456789abcdefABCDEF-xyz"
	app, err := work.NewApp(cfg, work.Secrets{AdminToken: admin, CanSecret: secret},
		work.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Can: can})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	wh := app.Handler()
	w.serve(man, wh)
	mustCall(t, wh, 201, admin, "POST", "/v1/projects", map[string]any{"key": "WEB", "name": "Website"})
	mustCall(t, wh, 201, admin, "POST", "/v1/projects/WEB/issues", map[string]any{"type": "task", "title": "Renew the certificate", "assignee": "user:ada"})

	hr := people.Actor{Subject: "user:hr", Roles: []string{people.RoleHR}}
	p, err := svc.CreatePerson(w.ctx, hr, people.PersonInput{Kind: "employee", Status: people.StActive, GivenName: "Ada", FamilyName: "Example", SSOSubject: "user:ada", StartDate: "2025-01-06"})
	if err != nil {
		t.Fatal(err)
	}
	deliver := func() {
		t.Helper()
		if _, err := svc.DeliverPending(w.ctx, disp); err != nil {
			t.Fatal(err)
		}
		w.pump()
	}
	listed := func() int {
		t.Helper()
		return len(mustCall(t, wh, 200, admin, "GET", "/v1/reports/leavers", nil)["items"].([]any))
	}
	for _, st := range []people.Status{people.StOffboarding, people.StFormer} {
		if n := listed(); n != 0 {
			t.Fatalf("listed before leaving: %d", n)
		}
		if _, err := svc.ChangeStatus(w.ctx, hr, p.ID, st, "", ""); err != nil {
			t.Fatal(err)
		}
		deliver()
	}
	if n := listed(); n != 1 {
		t.Fatalf("%d listed after leaving", n)
	}
	w.noPersonalDataInCanCore("Ada", "user:ada")

	if _, err := svc.RequestErasure(w.ctx, people.Actor{Subject: "user:admin", Roles: []string{people.RoleHR, people.RoleAdmin}}, p.ID); err != nil {
		t.Fatal(err)
	}
	deliver()
	if n := listed(); n != 0 {
		t.Fatalf("%d listed after the erasure", n)
	}
}
