package approvals

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
)

// Approvers are named in the order they voted, so a module can tell whose vote decided.
func TestDecidedEventNamesApproversInVotingOrder(t *testing.T) {
	x := newEnv(t)
	x.policy(config.ApprovalPolicy{Steps: []config.ApprovalStep{{Name: "fin", Quorum: 2, Approvers: []config.Approver{{Role: "finance"}}}}})
	r := x.create("order", 100)
	for _, who := range []string{"user:fin2", "user:fin1"} {
		if err := x.decide(r.ID, who, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	if ev := x.decidedEvents(); len(ev) != 1 || !strings.Contains(ev[0], `"approvers":["user:fin2","user:fin1"]`) {
		t.Fatalf("decided events = %v", ev)
	}
}

// A decided event never leaves without the complete list of who approved and for whom: when that
// cannot be read, the vote is not recorded and nothing is published.
func TestAFailedVoterQueryFailsTheDecision(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	r, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: "v1", DefaultChain: []string{"finance"}})
	if err != nil {
		t.Fatal(err)
	}
	// Make the on_behalf_of query fail once the vote is written: reading that column of a vote
	// overflows an integer, which SQLite reports as an error.
	for _, q := range []string{
		`ALTER TABLE approval_decisions RENAME TO decisions_raw`,
		`CREATE VIEW approval_decisions AS SELECT id, request_id, step_idx, actor,
			CASE WHEN kind='approve' THEN abs(-9223372036854775807 - 1) ELSE on_behalf_of END AS on_behalf_of, kind, comment, at FROM decisions_raw`,
		`CREATE TRIGGER decisions_insert INSTEAD OF INSERT ON approval_decisions BEGIN
			INSERT INTO decisions_raw(request_id, step_idx, actor, on_behalf_of, kind, comment, at)
			VALUES (NEW.request_id, NEW.step_idx, NEW.actor, COALESCE(NEW.on_behalf_of,''), NEW.kind, COALESCE(NEW.comment,''), NEW.at); END`,
	} {
		if _, err := x.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := x.decide(r.ID, "user:fin1", "approve"); err == nil {
		t.Fatal("approved although who approved could not be read")
	}
	if got, ev := x.status(r.ID), x.decidedEvents(); got != "pending" || len(ev) != 0 {
		t.Fatalf("status %s, events %v", got, ev)
	}
}

// What a delegate may not act on does not use up the limit and hide older requests they can act on.
func TestWaitingForADelegateAppliesTheLimitAfterFiltering(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	if _, err := x.e.Delegate(ctx, "user:fin1", "user:helper", x.now, x.now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var want []string
	open := func(key string, exclude ...string) {
		t.Helper()
		r, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: key, DefaultChain: []string{"finance"}, Exclude: exclude})
		if err != nil {
			t.Fatal(err)
		}
		if len(exclude) == 0 {
			want = append(want, r.ID)
		}
	}
	// Three the delegate may act on, then, newer, five only the delegator's exclusion hides. Two
	// share a second, to page through ties.
	open("a")
	open("b")
	x.now = x.now.Add(time.Minute)
	open("c")
	for _, k := range []string{"d", "e", "f", "g", "h"} {
		x.now = x.now.Add(time.Minute)
		open(k, "user:fin1")
	}
	for limit, n := range map[int]int{1: 1, 2: 2, 3: 3, 50: 3} {
		got, err := x.e.Waiting(ctx, "user:helper", limit)
		if err != nil || len(got) != n {
			t.Fatalf("limit %d: %d requests, %v", limit, len(got), err)
		}
		if got[0].ID != want[2] {
			t.Fatalf("limit %d: newest actionable first, got %s", limit, got[0].ID)
		}
		seen := map[string]bool{}
		for _, r := range got {
			if seen[r.ID] || (r.ID != want[0] && r.ID != want[1] && r.ID != want[2]) {
				t.Fatalf("limit %d: unexpected %s", limit, r.ID)
			}
			seen[r.ID] = true
		}
	}
}
