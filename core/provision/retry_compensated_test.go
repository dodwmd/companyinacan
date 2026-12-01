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

func (h *harness) retry(id string) {
	h.t.Helper()
	if err := h.eng.RetryRun(context.Background(), "user:admin", id); err != nil {
		h.t.Fatal(err)
	}
	h.settle()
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

// wantSteps checks the state and code of the steps of one connector, in order.
func wantSteps(t *testing.T, r Run, connector string, want ...string) {
	t.Helper()
	var got []string
	for _, s := range r.Steps {
		if s.Connector == connector {
			got = append(got, strings.TrimSuffix(s.Op+" "+s.State+" "+s.ErrorCode, " "))
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s steps %q, want %q", connector, got, want)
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

func scimAccount(t *testing.T, f *fakeSCIMServer) (string, map[string]any) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.users) != 1 {
		t.Fatalf("%d downstream accounts: %v", len(f.users), f.users)
	}
	for id, u := range f.users {
		return id, u
	}
	return "", nil
}

func TestACompensatedJoinerIsNotRetried(t *testing.T) {
	h, f, old := compensatedJoiner(t, nil)
	h.wantRetryRefused(old.ID)
	if _, u := scimAccount(t, f); u["active"] != false {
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

// A new run does not enable what compensation disabled, and does not say it succeeded.
func TestAFreshRunAfterCompensationAsksForTheAccountToBeEnabled(t *testing.T) {
	h, f, _ := compensatedJoiner(t, nil)
	sent := len(f.log)
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	r := h.run(fresh.ID)
	if r.State != RunFailed {
		t.Fatalf("state %s %+v", r.State, r.Steps)
	}
	wantSteps(t, r, "idp", "create_account dead enable_account_manually")
	wantSteps(t, r, "app-b", "create_account done")
	id, u := scimAccount(t, f)
	if len(f.log) != sent || u["active"] != false {
		t.Fatalf("the connector was called: %v, account %v", f.log[sent:], u)
	}
	if dl, _ := h.st.DeadLetters(context.Background(), 10); len(dl) != 2 {
		t.Fatalf("dead letters %d", len(dl))
	}
	// retrying before anything was done by hand changes nothing
	h.retry(fresh.ID)
	if r = h.run(fresh.ID); r.State != RunFailed || len(f.log) != sent {
		t.Fatalf("state %s calls %v", r.State, f.log[sent:])
	}
	// a person enables the account, links it and retries
	u["active"] = true
	if err := h.st.LinkAccount(context.Background(), "user:admin", alice, "idp", id); err != nil {
		t.Fatal(err)
	}
	h.retry(fresh.ID)
	if r = h.run(fresh.ID); r.State != RunSucceeded {
		t.Fatalf("state %s %+v", r.State, r.Steps)
	}
	if _, u = scimAccount(t, f); u["active"] != true {
		t.Fatal("not active")
	}
}

// Nothing is sent for a disabled account (a webhook receiver might reactivate on create, and a
// group is a grant), and the accounts that can be created are left in place.
func TestADisabledAccountGetsNoCreateOrGroupAndOthersAreNotCompensated(t *testing.T) {
	h := newHarness(t, nil)
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.b.permFail[opCreateAccount] = "http_400"
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	delete(h.b.permFail, opCreateAccount)
	h.a.calls, h.b.calls = nil, nil
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	r := h.run(fresh.ID)
	if r.State != RunFailed {
		t.Fatalf("state %s %+v", r.State, r.Steps)
	}
	wantSteps(t, r, "app-a", "create_account dead enable_account_manually", "add_group dead enable_account_manually")
	if got := h.a.ops(); len(got) != 0 {
		t.Fatalf("app-a was called: %v", got)
	}
	if got := h.b.ops(); !reflect.DeepEqual(got, []string{"create_account"}) {
		t.Fatalf("app-b ops %v", got)
	}
	if accts, _ := h.st.activeAccounts(context.Background(), alice); len(accts) != 1 || accts["app-b"] == "" {
		t.Fatalf("accounts %v", accts)
	}
	if err := h.st.LinkAccount(context.Background(), "user:admin", alice, "app-a", "ext-app-a-aaaa"); err != nil {
		t.Fatal(err)
	}
	h.retry(fresh.ID)
	if got, want := h.a.ops(), []string{"create_account", "add_group:all-staff"}; h.run(fresh.ID).State != RunSucceeded || !reflect.DeepEqual(got, want) {
		t.Fatalf("state %s ops %v", h.run(fresh.ID).State, got)
	}
}

func TestAFreshRunRecreatesAnAccountCompensationDeleted(t *testing.T) {
	h, f, _ := compensatedJoiner(t, func(p *Policy) { p.CompensateWithDelete = true })
	if len(f.users) != 0 {
		t.Fatalf("not deleted: %v", f.users)
	}
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	r := h.run(fresh.ID)
	if _, u := scimAccount(t, f); r.State != RunSucceeded || u["active"] != true {
		t.Fatalf("fresh run %s %+v", r.State, r.Steps)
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
