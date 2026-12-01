package provision

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// disabledJoiner leaves a joiner run that failed because the account at "idp" is recorded as
// disabled (a compensated run before it). The person then starts offboarding, last day in a week.
func disabledJoiner(t *testing.T) (*harness, *fakeSCIMServer, Run, string) {
	t.Helper()
	h, f, _ := compensatedJoiner(t, nil)
	fresh := h.start(KindJoiner, "again-1")
	h.settle()
	id, _ := scimAccount(t, f)
	h.exec(`UPDATE accounts SET state='deleted' WHERE connector='app-b'`) // only "idp" is of interest from here
	p := person(alice, "offboarding", "alice@example.com")
	p.EndDate = "2026-06-17"
	h.dir.put(p)
	return h, f, h.run(fresh.ID), id
}

func (h *harness) leaver() Run {
	h.t.Helper()
	for _, r := range h.runs() {
		if r.Kind == KindLeaver {
			return h.run(r.ID)
		}
	}
	h.t.Fatal("no leaver")
	return Run{}
}

func (h *harness) enableAndLink(f *fakeSCIMServer, id string, link bool) {
	h.t.Helper()
	f.mu.Lock()
	f.users[id]["active"] = true
	f.mu.Unlock()
	if link {
		h.link(id)
	}
}

func (h *harness) link(id string) {
	h.t.Helper()
	if err := h.st.LinkAccount(context.Background(), "user:admin", alice, "idp", id); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) becomesFormer() {
	h.t.Helper()
	h.dir.put(person(alice, "former", "alice@example.com"))
	h.clk.add(8 * 24 * 60 * 60 * 1e9)
	h.settle()
}

// The leaver was scheduled while the account was recorded disabled; somebody enables it afterwards.
func TestALeaverScheduledBeforeAManualEnableStillDisables(t *testing.T) {
	for name, link := range map[string]bool{"linked": true, "not linked": false} {
		t.Run(name, func(t *testing.T) {
			h, f, joiner, id := disabledJoiner(t)
			h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", "2026-06-10"))
			h.settle()
			if r := h.leaver(); r.State != RunScheduled {
				t.Fatalf("leaver %s", r.State)
			}
			h.enableAndLink(f, id, link)
			h.becomesFormer()
			r := h.leaver()
			wantSteps(t, r, "idp", "disable_account done")
			if _, u := scimAccount(t, f); r.State != RunSucceeded || u["active"] != false {
				t.Fatalf("leaver %s, account %v", r.State, u)
			}
			for _, s := range r.Steps {
				if s.CompOp != "" {
					t.Fatalf("a leaver step can be compensated: %+v", s)
				}
			}
			if err := h.eng.RetryRun(context.Background(), "user:admin", joiner.ID); !errors.Is(err, ErrConflict) {
				t.Fatalf("retry of a joiner for a former person: %v", err)
			}
		})
	}
}

// Enabled by hand, then an urgent leaver, and only then the link.
func TestAnUrgentLeaverBetweenTheEnableAndTheLinkDisables(t *testing.T) {
	h, f, joiner, id := disabledJoiner(t)
	h.enableAndLink(f, id, false)
	if err := h.eng.FlagUrgent(context.Background(), "user:admin", alice); err != nil {
		t.Fatal(err)
	}
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", "2026-06-10"))
	h.settle()
	wantSteps(t, h.leaver(), "idp", "disable_account done")
	if _, u := scimAccount(t, f); u["active"] != false {
		t.Fatalf("account %v", u)
	}
	h.link(id)
	sent := len(f.log)
	if err := h.eng.RetryRun(context.Background(), "user:admin", joiner.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry of a joiner for someone offboarding: %v", err)
	}
	h.becomesFormer()
	if _, u := scimAccount(t, f); h.leaver().State != RunSucceeded || u["active"] != false || len(f.log) != sent {
		t.Fatalf("leaver %s, account %v, calls %v", h.leaver().State, u, f.log[sent:])
	}
}

// Disabling what is already disabled, or no longer there, is a success.
func TestALeaverSucceedsOnAnAccountAlreadyDisabledOrGone(t *testing.T) {
	for name, gone := range map[string]bool{"disabled": false, "gone": true} {
		t.Run(name, func(t *testing.T) {
			h, f, _, id := disabledJoiner(t)
			if gone {
				delete(f.users, id)
			}
			h.becomesFormer()
			h.mustEvent(EventPersonOffboarded, offboarded(alice))
			h.settle()
			r := h.leaver()
			wantSteps(t, r, "idp", "disable_account done")
			if r.State != RunSucceeded {
				t.Fatalf("leaver %s %+v", r.State, r.Steps)
			}
		})
	}
}

// Only the disable is added for a disabled account: it is not deleted (it may have been found by
// lookup), and an account recorded as deleted gets nothing.
func TestALeaverDisablesButDoesNotDeleteADisabledAccount(t *testing.T) {
	h := newHarness(t, func(p *Policy) { p.DeleteAfterDays = 1 })
	h.dir.put(person(alice, "former", "alice@example.com"))
	h.linkAccounts(alice, "app-a")
	h.exec(`UPDATE accounts SET state='disabled' WHERE party_id=?`, alice)
	h.accountGone(alice, "app-b")
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	h.clk.add(48 * 60 * 60 * 1e9)
	h.settle()
	if got := h.a.ops(); !reflect.DeepEqual(got, []string{"disable_account"}) || len(h.b.ops()) != 0 {
		t.Fatalf("ops %v %v", got, h.b.ops())
	}
	if r := h.onlyRun(); r.State != RunSucceeded {
		t.Fatalf("state %s", r.State)
	}
}
