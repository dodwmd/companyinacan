package reconcile

import (
	"context"
	"strings"
	"testing"
)

// specs/072-oneonone-action-issues: people is connected to work only once company.yaml names a
// project for the issues, the plan says what crosses, and everything else degrades to no
// connection rather than an error.
func TestPeopleConnectsToWorkOnlyWithAProject(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	people, work := shipped(t, "people"), shipped(t, "work")
	apply := func(d Desired) {
		t.Helper()
		if _, err := g.r.Apply(ctx, d, Options{}); err != nil {
			t.Fatal(err)
		}
		if again, _ := g.r.Plan(ctx, d); len(again) != 0 {
			t.Fatalf("not settled: %+v", again)
		}
	}
	connected := func() string {
		t.Helper()
		s, ok := g.fk.EnabledSpec("people")
		if !ok {
			t.Fatal("people is not running")
		}
		return providers(s.Links)
	}
	project := func(d Desired) Desired {
		w := d.Company.Modules["work"]
		w.Settings = map[string]any{"action_items_project": "TEAM"}
		d.Company.Modules["work"] = w
		return d
	}

	apply(desired(nil, nil, people))
	apply(desired(nil, nil, people, work))
	if got := connected(); got != "" {
		t.Fatalf("connected without a project to %q", got)
	}

	// A new connection of a running module waits for approval, and the plan says what crosses.
	on := project(desired(nil, nil, people, work))
	g.r.RequireApproval = true
	plan, err := g.r.Plan(ctx, on)
	if err != nil {
		t.Fatal(err)
	}
	_, held := SplitHeld(plan)
	if len(held) != 1 || held[0].Module != "people" || !strings.Contains(strings.Join(held[0].Widens, "; "), "connects to work: 1:1 action items") {
		t.Fatalf("%+v", plan)
	}
	g.r.RequireApproval = false
	apply(on)
	if got := connected(); got != "work" {
		t.Fatalf("links %q", got)
	}

	// A first install with both is connected at once, the tracker first.
	h := newRig(t)
	if _, err := h.r.Apply(ctx, project(desired(nil, nil, people, work)), Options{}); err != nil {
		t.Fatal(err)
	}
	s, _ := h.fk.EnabledSpec("people")
	if providers(s.Links) != "work" || s.Links[0].Service != "work" || s.Links[0].Port != 8080 {
		t.Fatalf("links %+v", s.Links)
	}

	// The tracker disabled: people stays, without the connection.
	off := project(desired(nil, map[string]bool{"work": false}, people, work))
	if _, err := h.r.Apply(ctx, off, Options{}); err != nil {
		t.Fatal(err)
	}
	if s, ok := h.fk.EnabledSpec("people"); !ok || len(s.Links) != 0 {
		t.Fatalf("%v %+v", ok, s.Links)
	}
}
