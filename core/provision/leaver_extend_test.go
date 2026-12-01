package provision

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
)

const day = 24 * time.Hour

// datedLeaver asks for a leaver as an administrator does through the API.
func (h *harness) datedLeaver(key, date string) {
	h.t.Helper()
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: key, Initiator: "user:admin", EffectiveDate: date}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) down(v bool) {
	h.dir.mu.Lock()
	defer h.dir.mu.Unlock()
	h.dir.down = v
}

// A later date in the directory does not move a removal an earlier request dated, for what is
// already planned or for what is added.
func TestALaterDateNeverPostponesADatedRemoval(t *testing.T) {
	for name, relinked := range map[string]bool{"planned": false, "added": true} {
		t.Run(name, func(t *testing.T) {
			h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
			id := joined(t, h, f)
			if relinked { // not on record when the first leaver is planned
				h.exec(`DELETE FROM accounts WHERE connector='idp'`)
				h.exec(`DELETE FROM applied_groups WHERE connector='idp'`)
				h.exec(`INSERT INTO accounts(party_id,connector,external_id,state,updated_at) VALUES (?,'idp','gone','deleted',1)`, alice)
			}
			h.status("offboarding", "")
			h.datedLeaver("dated-1", "2026-06-12")
			if relinked {
				h.link(id)
			}
			h.status("offboarding", "2026-06-30")
			h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
			h.settle()
			h.clk.add(3 * day) // 06-13
			h.settle()
			if _, active, _ := downstream(f, id); active {
				t.Fatalf("still active on 06-13: %+v", h.leaver().Steps)
			}
			for _, s := range h.leaver().Steps {
				if s.Op == opDeleteAccount && s.NotBefore > "2026-08" {
					t.Fatalf("delete moved to %s", s.NotBefore)
				}
			}
		})
	}
}

// The offboarded event releases what is planned whatever the directory can or cannot say.
func TestTheOffboardedEventReleasesWithoutTheDirectory(t *testing.T) {
	for _, mode := range []string{"down", "stale", "down, with access to add"} {
		t.Run(mode, func(t *testing.T) {
			h, f := gapHarness(t, nil)
			id := joined(t, h, f)
			h.status("offboarding", "2026-06-30")
			h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
			h.settle()
			switch mode {
			case "stale":
				h.status("active", "")
			case "down":
				h.down(true)
			default: // a connector added since the run was planned, with an account linked
				idp, _ := h.eng.Conns.Get("idp")
				cs, err := NewConnectorSet(idp, h.b, h.a)
				if err != nil {
					t.Fatal(err)
				}
				h.eng.Conns = cs
				h.linkAccounts(alice, "app-a")
				h.down(true)
			}
			err := h.event(EventPersonOffboarded, offboarded(alice))
			if (err != nil) != (mode == "down, with access to add") {
				t.Fatalf("event: %v", err) // only what still has to be added asks for redelivery
			}
			h.settle()
			wantDownstream(t, f, id, true, false, false)
		})
	}
}

// A deletion is not held up because the directory no longer has the record.
func TestADeleteRunsForARecordTheDirectoryNoLongerHas(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	h.eng.Core = nil
	id := joined(t, h, f)
	h.status("former", leftOn)
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	h.dir.mu.Lock()
	delete(h.dir.people, alice)
	h.dir.mu.Unlock()
	h.clk.add(2 * day)
	h.settle()
	wantDownstream(t, f, id, false, false, false)
}

// A call-off refused because the directory was behind takes effect when delivered again.
func TestACallOffIsRedeliveredUntilTheDirectoryAgrees(t *testing.T) {
	h, f := gapHarness(t, nil)
	joined(t, h, f)
	h.status("offboarding", "2026-06-30")
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	data, _ := json.Marshal(statusChanged(alice, "offboarding", "active", leftOn))
	ev := modclient.Event{ID: "evt_ca11ed0ff000000000000000", Type: EventPersonStatusChanged, Data: data}
	if err := h.eng.HandleEvent(context.Background(), ev); err == nil {
		t.Fatal("acknowledged while the directory says offboarding")
	}
	h.status("active", "")
	if err := h.eng.HandleEvent(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if r := h.leaver(); r.State != RunCancelled {
		t.Fatalf("leaver %s", r.State)
	}
}

// Steps that are added run while earlier steps of the run wait, and whoever asked for the first
// ones still may not approve the deletion.
func TestAddedStepsDoNotWaitBehindTheRun(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.status("offboarding", leftOn)
	h.datedLeaver("first", "")
	h.settle() // disabled; the kill switch now waits for "former", the deletion for its date
	h.takeBack(f, id, true)
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	h.settle()
	wantDownstream(t, f, id, true, false, true)
	if r := h.leaver(); len(h.runs()) != 2 || r.Initiator != "user:admin" { // the joiner and one leaver
		t.Fatalf("initiator %q", r.Initiator)
	}
}

func TestADeletionAwaitingApprovalDoesNotHoldBackAddedSteps(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) {
		p.DeleteAfterDays = 1
		p.Conn["idp"] = ConnConfig{Name: "idp", DefaultGroups: []string{"Staff"}, Privileged: true}
	})
	h.eng.Core = nil
	h.status("active", "")
	f.users["u9"] = map[string]any{"userName": "alice@example.com", "active": true}
	h.link("u9")
	h.status("former", leftOn)
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	h.clk.add(2 * day)
	h.settle()
	if r := h.onlyRun(); r.State != RunAwaiting {
		t.Fatalf("leaver %s %+v", r.State, r.Steps)
	}
	h.takeBack(f, "u9", true)
	h.datedLeaver("again", "")
	h.settle()
	wantDownstream(t, f, "u9", true, false, true)
}

// A run that gained steps after they were read is not closed over them.
func TestARunWithAddedStepsIsNotFinished(t *testing.T) {
	h, f := gapHarness(t, nil)
	joined(t, h, f)
	h.status("former", leftOn)
	h.datedLeaver("first", "")
	r := h.leaver()
	if err := h.eng.finish(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	if got := h.run(r.ID).State; terminalRun(got) {
		t.Fatalf("state %s", got)
	}
}

func TestConcurrentLeaverTriggersAddNothingTwice(t *testing.T) {
	h, f := gapHarness(t, nil)
	id := joined(t, h, f)
	h.status("offboarding", leftOn)
	h.datedLeaver("first", "")
	h.settle()
	h.takeBack(f, id, true)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: fmt.Sprintf("again-%d", i)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	open := map[removal]int{}
	if len(h.runs()) != 2 {
		t.Fatalf("%d runs", len(h.runs()))
	}
	for _, s := range h.leaver().Steps {
		if s.State == StepPending {
			if k := removalOf(s.Op, s.Connector, s.Arg); open[k] > 0 {
				t.Fatalf("twice: %+v", k)
			} else {
				open[k]++
			}
		}
	}
	h.settle()
	wantDownstream(t, f, id, true, false, true)
}

// Whatever order leaver triggers arrive in, a removal that was planned stays planned, in a run that
// is not cancelled, and never moves later.
func TestLeaverTriggersOnlyEverBringRemovalForward(t *testing.T) {
	offboarding := func(h *harness, end string) {
		h.status("offboarding", end)
		_ = h.event(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	}
	actions := map[string]func(*harness){
		"offboarding, no date": func(h *harness) { offboarding(h, "") },
		"offboarding, late":    func(h *harness) { offboarding(h, "2026-06-30") },
		"dated by an admin": func(h *harness) {
			h.status("offboarding", "")
			_, _, _ = h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: fmt.Sprintf("k%d", len(h.auditActions())), EffectiveDate: "2026-06-12"})
		},
		"offboarded": func(h *harness) {
			h.status("former", "2026-06-15")
			_ = h.event(EventPersonOffboarded, map[string]any{"party_id": alice, "kind": "employee", "effective_date": "2026-06-15"})
		},
		"urgent": func(h *harness) {
			h.status("offboarding", "2026-06-30")
			_ = h.eng.FlagUrgent(context.Background(), "user:admin", alice)
		},
		"access linked, directory down": func(h *harness) {
			h.linkAccounts(alice, "app-b")
			h.down(true)
			_ = h.event(EventPersonOffboarded, offboarded(alice))
			h.down(false)
		},
		"access linked, no date": func(h *harness) {
			h.linkAccounts(alice, "app-b")
			offboarding(h, "")
		},
		"time passes": func(h *harness) { h.clk.add(day); h.settle() },
	}
	var names []string
	for n := range actions {
		names = append(names, n)
	}
	type at struct {
		run string
		ord int
	}
	snapshot := func(h *harness) (map[at]Step, map[string]string) {
		steps, states := map[at]Step{}, map[string]string{}
		for _, r := range h.runs() {
			states[r.ID] = r.State
			for _, s := range r.Steps {
				steps[at{r.ID, s.Ord}] = s
			}
		}
		return steps, states
	}
	// every pair, after an offboarding that is already under way (kept to pairs: -race is slow here)
	for _, a := range names {
		for _, b := range names {
			h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
			h.linkAccounts(alice, "app-a")
			seq := []string{"offboarding, late", a, b}
			for i, n := range seq {
				before, _ := snapshot(h)
				actions[n](h)
				after, states := snapshot(h)
				for k, old := range before {
					now := after[k]
					if old.State != StepPending && old.State != StepAwaiting {
						continue
					}
					if states[k.run] == RunCancelled || now.Op != old.Op || now.notBefore > old.notBefore {
						t.Fatalf("%s: %s %s was %s from %q, now %s from %q (run %s)", strings.Join(seq[:i+1], " / "), old.Op, old.Connector,
							old.State, old.NotBefore, now.State, now.NotBefore, states[k.run])
					}
				}
			}
			// and in the end everything on record is gone
			h.status("former", "2026-06-15")
			h.mustEvent(EventPersonOffboarded, offboarded(alice))
			h.clk.add(day)
			h.settle()
			if accts, _ := h.st.activeAccounts(context.Background(), alice); len(accts) != 0 {
				t.Fatalf("%s: still active %v", strings.Join(seq, " / "), accts)
			}
		}
	}
}
