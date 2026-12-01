package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/rbac"
)

// A module may know an account in another case (a directory's sso_subject): the exclusion holds all
// the same when the request is staffed, offered, notified and voted on, directly or by delegation.
func TestExclusionIgnoresCase(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	open := func(key string, exclude ...string) (Request, error) {
		r, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: key, DefaultChain: []string{"finance"}, Exclude: exclude})
		return r, err
	}
	if _, err := open("c0", "user:FIN1", "user:Fin2", "user:fin3"); !errors.Is(err, ErrNoApprover) {
		t.Fatalf("staffed by excluded people: %v", err)
	}
	r, err := open("c1", "user:FIN1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Delegate(ctx, "user:fin1", "user:helper", x.now, x.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"user:fin1", "user:helper"} {
		if l, err := x.e.Waiting(ctx, who, 50); err != nil || len(l) != 0 {
			t.Errorf("offered to %s: %v %v", who, l, err)
		}
		if err := x.decide(r.ID, who, "approve"); !errors.Is(err, ErrSelfApproval) {
			t.Errorf("%s decided: %v", who, err)
		}
	}
	if x.notes.to("user:fin1", "approval.requested") != 0 {
		t.Error("the excluded account was asked")
	}
}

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
