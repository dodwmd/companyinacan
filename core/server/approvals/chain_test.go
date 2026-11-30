package approvals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A default chain entry `a|b` is a step for a with b as its fallback, and a manager named by the
// directory provider stands for manager_of_requester (specs/070-approvals-inbox).
func TestDefaultChainFallbackAndNamedManager(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	open := func(key, requester, manager string, chain ...string) (Detail, error) {
		r, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: requester, IdempotencyKey: key, DefaultChain: chain, Manager: manager})
		if err != nil {
			return Detail{}, err
		}
		return x.e.Get(ctx, r.ID)
	}
	d, err := open("k1", "user:emp", "", "finance|owner")
	if err != nil || len(d.Steps) != 1 || len(d.Steps[0].Roles) != 1 || d.Steps[0].Roles[0] != exp+":finance" {
		t.Fatalf("the primary role: %+v %v", d.Steps, err)
	}
	// Nobody holds the role "nobody": the owners are asked.
	if err := x.rb.Grant(ctx, "can-core:cli", "user:boss", "owner", ""); err != nil {
		t.Fatal(err)
	}
	d, err = open("k2", "user:emp", "", "nobody|owner")
	if err != nil || len(d.Steps[0].Roles) != 1 || d.Steps[0].Roles[0] != "owner" {
		t.Fatalf("the fallback: %+v %v", d.Steps, err)
	}
	if _, err := open("k3", "user:boss", "", "nobody|owner"); !errors.Is(err, ErrNoApprover) {
		t.Fatalf("the only owner cannot be their own approver: %v", err)
	}
	d, err = open("k4", "user:emp", "user:mgr", "manager|finance")
	if err != nil || len(d.Steps[0].Users) != 1 || d.Steps[0].Users[0] != "user:mgr" || len(d.Steps[0].Roles) != 0 {
		t.Fatalf("the named manager: %+v %v", d.Steps, err)
	}
	// A manager who is the requester does not count.
	d, err = open("k5", "user:emp", "user:emp", "manager|finance")
	if err != nil || len(d.Steps[0].Roles) != 1 || d.Steps[0].Roles[0] != exp+":finance" {
		t.Fatalf("own manager: %+v %v", d.Steps, err)
	}
	if _, err := open("k6", "user:emp", "not a subject", "manager"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad manager: %v", err)
	}
	// The same key with another manager is another request.
	if _, err := open("k4", "user:emp", "user:other", "manager|finance"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("idempotency: %v", err)
	}
}

// Who made or owns a record cannot decide it, is not offered it, and a delegation does not get round
// that either way; whom a delegate approved for is named in the event.
func TestExcludedSubjectsAndDelegation(t *testing.T) {
	x := newEnv(t)
	ctx := context.Background()
	open := func(key string, exclude ...string) Request {
		r, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: key, DefaultChain: []string{"finance"}, Exclude: exclude})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	waiting := func(who, id string) bool {
		l, err := x.e.Waiting(ctx, who, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range l {
			if r.ID == id {
				return true
			}
		}
		return false
	}
	r := open("x1", "user:fin1")
	if waiting("user:fin1", r.ID) || !waiting("user:fin2", r.ID) {
		t.Fatal("offered to the excluded, or not to the others")
	}
	if x.notes.to("user:fin1", "approval.requested") != 0 || x.notes.to("user:fin2", "approval.requested") != 1 {
		t.Fatalf("notified the excluded, or not the others: %+v", x.notes.notices)
	}
	if err := x.decide(r.ID, "user:fin1", "approve"); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("excluded decided: %v", err)
	}
	// fin1 delegates to someone without the role: the delegation gives nothing here.
	if _, err := x.e.Delegate(ctx, "user:fin1", "user:helper", x.now, x.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if waiting("user:helper", r.ID) {
		t.Fatal("offered through the excluded delegator")
	}
	if err := x.decide(r.ID, "user:helper", "approve"); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("delegate of the excluded decided: %v", err)
	}
	// Without the exclusion the delegate may, and the event says for whom.
	r2 := open("x2")
	if !waiting("user:helper", r2.ID) {
		t.Fatal("the delegate is not offered an ordinary request")
	}
	if err := x.decide(r2.ID, "user:helper", "approve"); err != nil {
		t.Fatal(err)
	}
	if got, err := readVoters(ctx, x.db, r2.ID); err != nil || len(got.onBehalf) != 1 || got.onBehalf[0] != "user:fin1" {
		t.Fatalf("on behalf of %v %v", got.onBehalf, err)
	}
	if ev := x.decidedEvents(); !strings.Contains(strings.Join(ev, " "), `"on_behalf_of":["user:fin1"]`) {
		t.Fatalf("events %v", ev)
	}
	// Excluding everyone who could leaves nobody: refused.
	if _, _, err := x.e.Create(ctx, CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: "x3", DefaultChain: []string{"finance"},
		Exclude: []string{"user:fin1", "user:fin2", "user:fin3"}}); !errors.Is(err, ErrNoApprover) {
		t.Fatalf("%v", err)
	}
}

// The exclusion also staffs the later stages: one that only excluded people could decide is refused.
func TestExcludedSubjectsInALaterStage(t *testing.T) {
	x := newEnv(t)
	r, _, err := x.e.Create(context.Background(), CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:emp", IdempotencyKey: "l1",
		DefaultChain: []string{"legal", "finance"}, Exclude: []string{"user:fin1", "user:fin2", "user:fin3"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := x.decide(r.ID, "user:lawyer", "approve"); err != nil {
		t.Fatal(err)
	}
	if got := x.status(r.ID); got != "rejected" {
		t.Fatalf("%s", got)
	}
}

// A named manager who cannot sign in is not waited for.
func TestAnInactiveManagerFallsBack(t *testing.T) {
	x := newEnv(t)
	x.e.d.Active = func(_ context.Context, s string) (bool, error) { return s != "user:gone", nil }
	r, _, err := x.e.Create(context.Background(), CreateRequest{ModuleID: exp, Type: "expense", Requester: "user:stranger", IdempotencyKey: "g1", DefaultChain: []string{"manager|finance"}, Manager: "user:gone"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := x.e.Get(context.Background(), r.ID)
	if err != nil || len(d.Steps[0].Users) != 0 || len(d.Steps[0].Roles) != 1 {
		t.Fatalf("%+v %v", d.Steps, err)
	}
}
