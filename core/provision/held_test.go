package provision

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/approvals"
)

// privilegedStep is the step adding the person to the privileged group.
func privilegedStep(t *testing.T, h *harness) Step {
	t.Helper()
	for _, s := range h.onlyRun().Steps {
		if s.Op == opAddGroup && s.Arg == "admins" && s.Connector == "app-a" {
			return s
		}
	}
	t.Fatal("no privileged step")
	return Step{}
}

// pass moves past any backoff and lets the worker run.
func pass(h *harness) {
	h.clk.add(2 * time.Minute)
	h.settle()
}

// restart replaces the engine, keeping the store and the way to can-core.
func restart(h *harness) {
	client := h.eng.Approvals
	h.eng = h.newEngine()
	h.eng.Approvals = client
}

func startJoiner(t *testing.T, h *harness, initiator string) {
	t.Helper()
	h.dir.put(person(alice, "onboarding", "alice@example.com"))
	h.addGroup("admins", alice)
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindJoiner, PartyID: alice, Trigger: "api", Key: "j1", Initiator: initiator}); err != nil {
		t.Fatal(err)
	}
	h.settle()
}

// startMover starts a mover that grants the privileged group and removes one the person had.
func startMover(t *testing.T, h *harness, initiator string) {
	t.Helper()
	h.dir.put(person(alice, "active", "alice@example.com"))
	h.linkAccounts(alice, "app-a")
	h.accountGone(alice, "app-b")
	h.exec(`INSERT INTO applied_groups(party_id,connector,grp) VALUES (?,?,?)`, alice, "app-a", "old-team")
	h.addGroup("admins", alice)
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindMover, PartyID: alice, Trigger: "api", Key: "m1", Initiator: initiator}); err != nil {
		t.Fatal(err)
	}
	h.settle()
}

func approve(t *testing.T, h *harness, c *core, who string) {
	t.Helper()
	id := privilegedStep(t, h).ApprovalID
	if id == "" {
		t.Fatalf("no request: %+v", privilegedStep(t, h))
	}
	if _, err := c.eng.Decide(context.Background(), id, who, "approve", ""); err != nil {
		t.Fatal(err)
	}
	c.deliver()
	h.settle()
}

// A one-admin company, that admin starting the run: nobody can be asked, so the step waits and says
// why. Nothing fails or is undone, also across a restart, and the run completes once there is a
// second admin.
func TestAJoinerNobodyCanApproveWaitsAndThenCompletes(t *testing.T) {
	h := newHarness(t, nil)
	c := newCore(t, h, "user:ops")
	startJoiner(t, h, "user:ops")
	check := func(waits int) {
		t.Helper()
		st, run := privilegedStep(t, h), h.onlyRun()
		if run.State != RunRunning || st.State != StepPending || st.ErrorCode != "no_approver" || st.NextAt == "" || st.waits < waits {
			t.Fatalf("run %s, step %+v", run.State, st)
		}
		if h.a.count("create_account") != 1 || h.a.count("disable_account") != 0 || h.a.count("add_group:admins") != 0 {
			t.Fatalf("ops %v", h.a.ops())
		}
	}
	check(0)
	restart(h)
	h.settle()
	check(0)
	pass(h)
	check(2)
	if n := strings.Count(strings.Join(h.auditActions(), " "), "approval.waiting"); n != 1 {
		t.Fatalf("audited %d times", n)
	}
	c.grant("user:boss")
	restart(h)
	pass(h)
	if st := privilegedStep(t, h); st.State != StepAwaiting || st.ErrorCode != "" || st.NextAt != "" {
		t.Fatalf("step %+v", st)
	}
	approve(t, h, c, "user:boss")
	if run := h.onlyRun(); run.State != RunSucceeded || h.a.count("add_group:admins") != 1 || h.a.count("disable_account") != 0 {
		t.Fatalf("run %s, ops %v", run.State, h.a.ops())
	}
	if accts, _ := h.st.activeAccounts(context.Background(), alice); len(accts) != 2 {
		t.Fatalf("accounts %v", accts)
	}
}

// A mover's removals are not dropped: they run once the grant is approved.
func TestAMoverNobodyCanApproveKeepsItsRemovals(t *testing.T) {
	h := newHarness(t, nil)
	c := newCore(t, h, "user:ops")
	startMover(t, h, "user:ops")
	if st := privilegedStep(t, h); st.State != StepPending || st.ErrorCode != "no_approver" || h.onlyRun().State != RunRunning {
		t.Fatalf("run %s, step %+v", h.onlyRun().State, st)
	}
	for _, s := range h.onlyRun().Steps {
		if s.Op == opRemoveGroup && s.State != StepPending {
			t.Fatalf("removal %+v", s)
		}
	}
	c.grant("user:boss")
	pass(h)
	approve(t, h, c, "user:boss")
	if run := h.onlyRun(); run.State != RunSucceeded || h.a.count("remove_group:old-team") != 1 || h.a.count("add_group:admins") != 1 {
		t.Fatalf("run %s, ops %v", run.State, h.a.ops())
	}
}

func TestAWaitingRunCanBeCancelled(t *testing.T) {
	h := newHarness(t, nil)
	c := newCore(t, h, "user:ops")
	startJoiner(t, h, "user:ops")
	if err := h.eng.CancelRun(context.Background(), "user:ops", h.onlyRun().ID); err != nil {
		t.Fatal(err)
	}
	c.grant("user:boss")
	restart(h)
	pass(h)
	if st := privilegedStep(t, h); h.onlyRun().State != RunCancelled || st.ApprovalID != "" || h.a.count("add_group:admins") != 0 {
		t.Fatalf("run %s, step %+v", h.onlyRun().State, st)
	}
}

// Someone who is leaving by the time an approver exists is granted nothing.
func TestNothingIsAskedForAPersonWhoLeftWhileTheStepWaited(t *testing.T) {
	h := newHarness(t, nil)
	c := newCore(t, h, "user:ops")
	startJoiner(t, h, "user:ops")
	h.dir.put(person(alice, "offboarding", "alice@example.com"))
	c.grant("user:boss")
	pass(h)
	if st := privilegedStep(t, h); st.ApprovalID != "" || st.ErrorCode != "not_employed" {
		t.Fatalf("step %+v", st)
	}
}

// A later stage that only excluded people could decide ends the request as no_approver: the step
// waits and asks again, whether the module learns it from the event or from a poll.
func TestALaterStageWithNobodyWaitsToo(t *testing.T) {
	for _, byEvent := range []bool{true, false} {
		h := newHarness(t, nil)
		c := newCore(t, h, "user:boss")
		second := func(who string) {
			t.Helper()
			if err := c.eng.SyncPolicies(context.Background(), map[string]config.ApprovalPolicy{"privileged-access": {Steps: []config.ApprovalStep{
				{Name: "first", Approvers: []config.Approver{{Role: "admin"}}},
				{Name: "second", Approvers: []config.Approver{{User: who}}},
			}}}); err != nil {
				t.Fatal(err)
			}
		}
		second("user:ops")
		startJoiner(t, h, "user:ops")
		first := privilegedStep(t, h).ApprovalID
		if _, err := c.eng.Decide(context.Background(), first, "user:boss", "approve", ""); err != nil {
			t.Fatal(err)
		}
		if byEvent {
			c.deliver()
		} else {
			h.clk.add(31 * time.Second)
			h.settle()
		}
		if st := privilegedStep(t, h); st.State != StepPending || st.ErrorCode != "no_approver" || h.a.count("disable_account") != 0 {
			t.Fatalf("by event %v: step %+v", byEvent, st)
		}
		second("user:other")
		pass(h)
		if st := privilegedStep(t, h); st.State != StepAwaiting || st.ApprovalID == "" || st.ApprovalID == first {
			t.Fatalf("by event %v: step %+v", byEvent, st)
		}
	}
}

// The directory may spell the account in another case: can-core refuses at the vote all the same.
func TestTheSubjectIsExcludedWhateverTheCase(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	c := newCore(t, h, aliceAccount, "user:boss")
	p := person(alice, "former", "alice@example.com")
	p.SSOSubject = "user:SSO-AAAA"
	h.dir.put(p)
	h.linkAccounts(alice, "app-a")
	h.accountGone(alice, "app-b")
	h.addGroup("admins", alice)
	h.mustEvent(EventPersonOffboarded, map[string]any{"party_id": alice, "kind": "employee", "effective_date": "2026-06-10"})
	h.settle()
	h.clk.add(48 * time.Hour)
	h.settle()
	id := deletionStep(t, h).ApprovalID
	c.delegate(aliceAccount, "user:friend")
	for _, who := range []string{aliceAccount, "user:friend"} {
		if _, err := c.eng.Decide(ctx, id, who, "approve", ""); !errors.Is(err, approvals.ErrSelfApproval) {
			t.Errorf("%s decided: %v", who, err)
		}
	}
}

// Whoever retries a run does not approve it either.
func TestWhoeverRetriedIsExcluded(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	c := newCore(t, h, "user:two", "user:boss")
	leaverDeletion(t, h, "user:ops")
	if _, err := c.eng.Decide(ctx, deletionStep(t, h).ApprovalID, "user:boss", "reject", ""); err != nil {
		t.Fatal(err)
	}
	c.deliver()
	h.settle()
	if err := h.eng.RetryRun(ctx, "user:two", h.onlyRun().ID); err != nil {
		t.Fatal(err)
	}
	h.settle()
	id := deletionStep(t, h).ApprovalID
	if _, err := c.eng.Decide(ctx, id, "user:two", "approve", ""); !errors.Is(err, approvals.ErrSelfApproval) {
		t.Fatalf("the retrier decided: %v", err)
	}
	// and the module refuses a decision naming them, should one arrive
	if !h.eng.approverIsInvolved(ctx, h.onlyRun(), []string{"user:friend"}, []string{"user:two"}) {
		t.Fatal("the retrier is not involved")
	}
	got, err := h.st.retriers(ctx, h.onlyRun().ID)
	if err != nil || !slices.Equal(got, []string{"user:two"}) {
		t.Fatalf("%v %v", got, err)
	}
}
