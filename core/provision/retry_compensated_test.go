package provision

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// start asks for a run through the engine, as POST /v1/provision/runs does.
func (h *harness) start(kind Kind, key string) Run {
	h.t.Helper()
	r, created, err := h.eng.Start(context.Background(), StartRequest{Kind: kind, PartyID: alice, Trigger: "api", Key: key})
	if err != nil || !created {
		h.t.Fatalf("start %s: created=%v %v", kind, created, err)
	}
	return r
}

func (h *harness) run(id string) Run {
	h.t.Helper()
	r, err := h.st.GetRun(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) wantRetryRefused(id string) {
	h.t.Helper()
	before := h.run(id)
	err := h.eng.RetryRun(context.Background(), "user:admin", id)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "start a new "+string(before.Kind)+" run") {
		h.settle()
		h.t.Fatalf("retry of a compensated run: error %v, run now %s", err, h.run(id).State)
	}
	h.settle()
	if after := h.run(id); after.State != before.State || !reflect.DeepEqual(after.Steps, before.Steps) {
		h.t.Fatalf("a refused retry changed the run: %s %+v", after.State, after.Steps)
	}
}

// compensatedJoiner leaves a joiner whose account at "idp" was created and then undone, because
// "app-b" refused to create one. The cause is fixed before it returns.
func compensatedJoiner(t *testing.T, mod func(*Policy)) (*harness, *fakeSCIMServer, Run) {
	t.Helper()
	h, f := scimHarness(t)
	if mod != nil {
		mod(&h.eng.Policy)
	}
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.b.permFail[opCreateAccount] = "http_400"
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	r := h.onlyRun()
	if r.State != RunCompensated {
		t.Fatalf("state %s %+v", r.State, r.Steps)
	}
	delete(h.b.permFail, opCreateAccount)
	return h, f, h.run(r.ID)
}

func scimAccount(t *testing.T, f *fakeSCIMServer) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.users) != 1 {
		t.Fatalf("%d downstream accounts: %v", len(f.users), f.users)
	}
	for _, u := range f.users {
		return u
	}
	return nil
}

func TestACompensatedJoinerIsNotRetried(t *testing.T) {
	h, f, old := compensatedJoiner(t, nil)
	h.wantRetryRefused(old.ID)
	if scimAccount(t, f)["active"] != false {
		t.Fatal("a refused retry touched the account")
	}
}

func TestAPIRefusesToRetryACompensatedRunAndAcceptsAFreshOne(t *testing.T) {
	e := newAPIEnv(t)
	e.dir.put(person(alice, "active", "alice@example.com"))
	e.b.permFail[opCreateAccount] = "http_400"
	e.mustEvent(EventPersonCreated, created(alice, "active"))
	e.settle()
	old := e.onlyRun()
	resp, body, _ := e.do("POST", "/v1/provision/runs/"+old.ID+"/retry", patWrite, nil)
	if detail, _ := body["detail"].(string); resp.StatusCode != 409 || !strings.HasSuffix(detail, "start a new joiner run with a new Idempotency-Key") {
		t.Fatalf("retry: %d %v", resp.StatusCode, body)
	}
	resp, fresh, _ := e.do("POST", "/v1/provision/runs", patWrite, map[string]any{"kind": "joiner", "party_id": alice}, "Idempotency-Key", "again-1")
	if resp.StatusCode != 201 || fresh["id"] == old.ID {
		t.Fatalf("fresh run: %d %v", resp.StatusCode, fresh)
	}
}

func TestAFreshRunAfterCompensationEnablesTheAccount(t *testing.T) {
	h, f, old := compensatedJoiner(t, nil)
	if scimAccount(t, f)["active"] != false {
		t.Fatal("compensation did not disable the account")
	}
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	if r := h.run(fresh.ID); fresh.ID == old.ID || r.State != RunSucceeded {
		t.Fatalf("fresh run %s %+v", r.State, r.Steps)
	}
	if scimAccount(t, f)["active"] != true {
		t.Fatal("the run succeeded with the account still disabled")
	}
	if accts, _ := h.st.activeAccounts(context.Background(), alice); len(accts) != 2 {
		t.Fatalf("accounts %v", accts)
	}
}

func TestAFreshRunRecreatesAnAccountCompensationDeleted(t *testing.T) {
	h, f, _ := compensatedJoiner(t, func(p *Policy) { p.CompensateWithDelete = true })
	if len(f.users) != 0 {
		t.Fatalf("not deleted: %v", f.users)
	}
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	if r := h.run(fresh.ID); r.State != RunSucceeded || scimAccount(t, f)["active"] != true {
		t.Fatalf("fresh run %s %+v", r.State, r.Steps)
	}
}

// A connector with no lookup (a webhook) is told to enable, under its own key.
func TestEnablingADisabledAccountUsesItsOwnIdempotencyKey(t *testing.T) {
	h := newHarness(t, nil)
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.b.permFail[opCreateAccount] = "http_400"
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	delete(h.b.permFail, opCreateAccount)
	h.a.calls = nil
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	if got, want := h.a.ops(), []string{"create_account", "update_account", "add_group:all-staff"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ops %v, want %v", got, want)
	}
	if c, u := h.a.calls[0].Key, h.a.calls[1].Key; c != fresh.ID+":1" || u != fresh.ID+":1:enable" {
		t.Fatalf("keys %q %q", c, u)
	}
}

func TestAJoinerNeverEnablesTheDisabledAccountOfSomeoneOffboarding(t *testing.T) {
	h, f, _ := compensatedJoiner(t, nil)
	fresh := h.start(KindJoiner, "again-1")
	h.dir.put(person(alice, "offboarding", "alice@example.com"))
	h.settle()
	r := h.run(fresh.ID)
	if r.Steps[0].State != StepDead || r.Steps[0].ErrorCode != "offboarding" || scimAccount(t, f)["active"] != false {
		t.Fatalf("run %s %+v", r.State, r.Steps)
	}
}

// A rejected approval compensates too.
func TestARejectedAndCompensatedJoinerIsNotRetried(t *testing.T) {
	h := newHarness(t, nil)
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.addGroup("admins", alice)
	h.appr.refuse = true
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	r := h.onlyRun()
	if r.State != RunCompensated || h.a.count(opDisableAccount) != 1 {
		t.Fatalf("state %s ops %v", r.State, h.a.ops())
	}
	h.wantRetryRefused(r.ID)
}

// A failed compensation ends the run "failed", but what was undone stays undone.
func TestAPartlyCompensatedRunIsNotRetried(t *testing.T) {
	h := newHarness(t, nil)
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.b.permFail[opCreateAccount] = "http_400"
	h.a.permFail[opRemoveGroup] = "http_400"
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	r := h.onlyRun()
	if r.State != RunFailed || h.a.count(opDisableAccount) != 1 {
		t.Fatalf("state %s ops %v", r.State, h.a.ops())
	}
	h.wantRetryRefused(r.ID)
}

func TestACompensatedMoverIsNotRetriedAndAFreshRunAddsTheGroup(t *testing.T) {
	h := newHarness(t, nil)
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.linkAccounts(alice, "app-a", "app-b")
	h.b.permFail[opUpdateAccount] = "http_400"
	old := h.start(KindMover, "move-1")
	h.settle()
	if r := h.run(old.ID); r.State != RunCompensated {
		t.Fatalf("state %s %+v", r.State, r.Steps)
	}
	h.wantRetryRefused(old.ID)
	delete(h.b.permFail, opUpdateAccount)
	fresh := h.start(KindMover, "move-2")
	h.settle()
	applied, _ := h.st.appliedGroups(context.Background(), alice)
	if r := h.run(fresh.ID); r.State != RunSucceeded || !reflect.DeepEqual(applied["app-a"], []string{"all-staff"}) {
		t.Fatalf("fresh run %s applied %v", r.State, applied)
	}
}
