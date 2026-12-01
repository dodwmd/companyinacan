package approvals

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/rbac"
)

// The decided event names everyone who approved, however many the policy needs.
func TestTheDecidedEventNamesEveryApprover(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	var steps []config.ApprovalStep
	for i := range 6 {
		steps = append(steps, config.ApprovalStep{Name: fmt.Sprintf("s%d", i), Quorum: 10, Approvers: []config.Approver{{Role: "finance"}}})
	}
	x.policy(config.ApprovalPolicy{Steps: steps})
	var people []string
	for i := range 60 {
		who := fmt.Sprintf("user:v%02d", i)
		people = append(people, who)
		if err := x.rb.Grant(ctx, rbac.CLIActor, who, "expenses:finance", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := x.e.Delegate(ctx, fmt.Sprintf("user:o%02d", i), who, x.now, x.now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	r := x.create("many", 1)
	for _, who := range people {
		if err := x.decide(r.ID, who, "approve"); err != nil {
			t.Fatalf("%s: %v", who, err)
		}
	}
	var ev struct {
		Approvers []string `json:"approvers"`
	}
	got := x.decidedEvents()
	if len(got) != 1 {
		t.Fatalf("%d events", len(got))
	}
	if err := json.Unmarshal([]byte(got[0]), &ev); err != nil || len(ev.Approvers) != 60 {
		t.Fatalf("%d approvers, %v", len(ev.Approvers), err)
	}
}

// A delegator's vote does not hide a request from a delegate who may still vote in their own right,
// and does from one who could only have voted for that delegator.
func TestWaitingShowsWhatOnesOwnRightStillAllows(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	x.policy(config.ApprovalPolicy{Steps: []config.ApprovalStep{{Name: "f", Quorum: 2, Approvers: []config.Approver{{Role: "finance"}}}}})
	for _, d := range [][2]string{{"user:fin1", "user:fin2"}, {"user:fin1", "user:helper"}} {
		if _, err := x.e.Delegate(ctx, d[0], d[1], x.now, x.now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	r := x.create("own", 1)
	if err := x.decide(r.ID, "user:fin1", "approve"); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]int{"user:fin2": 1, "user:helper": 0, "user:fin1": 0} {
		got, err := x.e.Waiting(ctx, who, 50)
		if err != nil || len(got) != want {
			t.Errorf("%s: %d waiting, want %d (%v)", who, len(got), want, err)
		}
	}
	if err := x.decide(r.ID, "user:fin2", "approve"); err != nil {
		t.Fatalf("what is listed must be votable: %v", err)
	}
}

// A requester who delegated to an approver does not hide their request from that approver's own
// list, and a delegator who may not decide offers nothing.
func TestWaitingJudgesEachDelegatorByItself(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	x.policy(config.ApprovalPolicy{Steps: []config.ApprovalStep{{Name: "f", Approvers: []config.Approver{{Role: "finance"}}}}})
	r := x.create("w1", 1) // requested by user:emp
	for _, d := range [][2]string{{"user:emp", "user:fin1"}, {"user:emp", "user:nobody"}} {
		if _, err := x.e.Delegate(ctx, d[0], d[1], x.now, x.now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	has := func(who string) bool {
		l, err := x.e.Waiting(ctx, who, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range l {
			if got.ID == r.ID {
				return true
			}
		}
		return false
	}
	if !has("user:fin1") {
		t.Error("the requester's delegation hid the request from an approver")
	}
	if has("user:nobody") {
		t.Error("offered through the requester")
	}
}
