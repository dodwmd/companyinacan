package provision

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// gapHarness is scimHarness with the group "Staff" as a default group of "idp". Assertions are on
// what the downstream SCIM server holds, not on what the module recorded.
func gapHarness(t *testing.T, mod func(*Policy)) (*harness, *fakeSCIMServer) {
	t.Helper()
	h, f := scimHarness(t)
	h.eng.Policy.Conn = map[string]ConnConfig{"idp": {Name: "idp", DefaultGroups: []string{"Staff"}}}
	if mod != nil {
		mod(&h.eng.Policy)
	}
	return h, f
}

func (h *harness) status(status, end string) {
	p := person(alice, status, "alice@example.com")
	p.EndDate = end
	h.dir.put(p)
}

func downstream(f *fakeSCIMServer, id string) (exists, active, member bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[id]
	return ok, ok && u["active"] == true, f.groups["g1"][id]
}

func wantDownstream(t *testing.T, f *fakeSCIMServer, id string, exists, active, member bool) {
	t.Helper()
	if e, a, m := downstream(f, id); e != exists || a != active || m != member {
		t.Fatalf("downstream account: exists=%v active=%v member=%v, want %v %v %v", e, a, m, exists, active, member)
	}
}

// joined gives alice an account at "idp" and app-b.
func joined(t *testing.T, h *harness, f *fakeSCIMServer) string {
	t.Helper()
	h.status("active", "")
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.settle()
	id, _ := scimAccount(t, f)
	wantDownstream(t, f, id, true, true, true)
	return id
}

func (h *harness) offboard() {
	h.status("offboarding", leftOn)
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	h.settle()
}

func (h *harness) callOff() {
	h.status("active", "")
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "offboarding", "active", leftOn))
	h.settle()
}

// takeBack is what a person does by hand to give somebody who stayed their access back.
func (h *harness) takeBack(f *fakeSCIMServer, id string, link bool) {
	h.enableAndLink(f, id, link)
	f.mu.Lock()
	f.groups["g1"][id] = true
	f.mu.Unlock()
}

// An earlier leaver that is still live (waiting to delete, or for the kill switch) or finished must
// not swallow the next one.
func TestASecondOffboardingDisablesAgain(t *testing.T) {
	for name, c := range map[string]struct {
		deleteDays        int
		noCore, lostEvent bool
		link              bool
	}{
		"waiting to delete":                {deleteDays: 30, link: true},
		"waiting for the kill switch":      {link: true},
		"finished":                         {noCore: true, link: true},
		"enabled but never linked":         {deleteDays: 30},
		"call-off event lost":              {deleteDays: 30, link: true, lostEvent: true},
		"call-off event lost, no deletion": {link: true, lostEvent: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = c.deleteDays })
			if c.noCore {
				h.eng.Core = nil
			}
			id := joined(t, h, f)
			h.offboard()
			wantDownstream(t, f, id, true, false, false)
			if c.lostEvent {
				h.status("active", "")
			} else {
				h.callOff()
			}
			h.takeBack(f, id, c.link)
			h.offboard()
			// disabled again; the group was added back by hand, so the module does not remove it
			wantDownstream(t, f, id, true, false, true)
		})
	}
}

// The directory reports the second offboarding before the call-off arrives.
func TestALateCallOffDoesNotCancelTheNewLeaver(t *testing.T) {
	h, f := gapHarness(t, nil)
	id := joined(t, h, f)
	h.status("offboarding", "2026-06-17")
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	h.settle()
	if err := h.event(EventPersonStatusChanged, statusChanged(alice, "offboarding", "active", leftOn)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a call-off the directory does not confirm: %v", err)
	}
	h.clk.add(8 * 24 * time.Hour)
	h.settle()
	wantDownstream(t, f, id, true, false, false)
}

// Access given back by hand and linked is removed by any later leaver trigger.
func TestALaterLeaverTriggerCoversAccessLinkedSince(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.offboard()
	h.takeBack(f, id, true)
	h.status("former", leftOn)
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	wantDownstream(t, f, id, true, false, true)
}

// The deletion a leaver still owes survives another offboarding event.
func TestAnotherOffboardingKeepsTheDeletion(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.offboard()
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	h.settle()
	h.status("former", leftOn)
	h.clk.add(31 * 24 * time.Hour)
	h.settle()
	wantDownstream(t, f, id, false, false, false)
}

func TestAPendingDeleteSparesSomebodyWhoStayed(t *testing.T) {
	for name, event := range map[string]bool{"called off": true, "event lost": false} {
		t.Run(name, func(t *testing.T) {
			h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
			h.eng.Core = nil // so the run reaches its wait for the deletion date
			id := joined(t, h, f)
			h.offboard()
			if event {
				h.callOff()
			} else {
				h.status("active", "")
			}
			h.takeBack(f, id, true)
			h.clk.add(31 * 24 * time.Hour)
			h.settle()
			wantDownstream(t, f, id, true, true, true)
		})
	}
}

// A returning employee gets a new record, whose joiner adopts the account by its login.
func TestAPendingDeleteSparesAnAccountAnotherRecordHolds(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.status("former", leftOn)
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	h.dir.put(person(bob, "active", "alice@example.com"))
	h.takeBack(f, id, false)
	h.mustEvent(EventPersonCreated, created(bob, "active"))
	h.settle()
	h.clk.add(31 * 24 * time.Hour)
	h.settle()
	wantDownstream(t, f, id, true, true, true)
}

// A mover retried after the leaver must not switch the account on again.
func TestAMoverNeverEnablesAfterALeaver(t *testing.T) {
	for _, status := range []string{"offboarding", "former"} {
		t.Run(status, func(t *testing.T) {
			h, f := gapHarness(t, nil)
			id := joined(t, h, f)
			f.status = 503
			h.start(KindMover, "move-1")
			h.tick()
			f.status = 0
			h.status(status, leftOn)
			if err := h.eng.FlagUrgent(context.Background(), "user:admin", alice); err != nil {
				t.Fatal(err)
			}
			h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", status, leftOn))
			h.tick()
			wantDownstream(t, f, id, true, false, false)
			h.clk.add(time.Hour)
			h.settle()
			wantDownstream(t, f, id, true, false, false)
		})
	}
}

// An update never says anything about "active": an account disabled by hand stays disabled.
func TestAMoverDoesNotEnableAnAccount(t *testing.T) {
	h, f := gapHarness(t, nil)
	id := joined(t, h, f)
	f.users[id]["active"] = false
	h.start(KindMover, "move-1")
	h.settle()
	wantDownstream(t, f, id, true, false, true)
}

func TestAMoverPlannedBeforeOffboardingGrantsNothing(t *testing.T) {
	h, f := gapHarness(t, nil)
	h.status("active", "")
	id := "u9"
	f.users[id] = map[string]any{"userName": "alice@example.com", "active": true}
	h.link(id)
	mover := h.start(KindMover, "move-1")
	h.status("offboarding", "2026-06-17")
	h.settle()
	wantDownstream(t, f, id, true, true, false)
	r := h.run(mover.ID)
	wantSteps(t, r, "idp", "update_account dead person_offboarding", "add_group dead person_offboarding")
	if r.State != RunFailed {
		t.Fatalf("state %s", r.State)
	}
}

func TestCompensationDoesNotReAddAGroupForSomebodyLeaving(t *testing.T) {
	for _, status := range []string{"offboarding", "former"} {
		t.Run(status, func(t *testing.T) {
			h, f := gapHarness(t, func(p *Policy) { p.Conn = map[string]ConnConfig{"idp": {Name: "idp"}} })
			h.status("active", "")
			f.users["u9"] = map[string]any{"userName": "alice@example.com", "active": true}
			h.link("u9")
			h.exec(`INSERT INTO applied_groups(party_id,connector,grp) VALUES (?,?,?)`, alice, "idp", "Staff")
			h.linkAccounts(alice, "app-b")
			h.b.permFail[opUpdateAccount] = "http_400"
			h.eng.Policy.MaxStepsPerTick = 1
			mover := h.start(KindMover, "move-1")
			for range 3 { // update idp, remove the group, app-b refuses
				h.tick()
			}
			if r := h.run(mover.ID); r.State != RunCompensating {
				t.Fatalf("state %s %+v", r.State, r.Steps)
			}
			h.status(status, leftOn)
			h.settle()
			wantDownstream(t, f, "u9", true, true, false)
			if applied, _ := h.st.appliedGroups(context.Background(), alice); len(applied) != 0 {
				t.Fatalf("applied %v", applied)
			}
		})
	}
}

// The joiner stops granting; it undoes nothing, the leaver decides when access ends.
func TestALiveJoinerStopsGrantingAtOffboarding(t *testing.T) {
	h, f := gapHarness(t, nil)
	h.eng.Policy.MaxStepsPerTick = 1
	h.status("active", "")
	h.mustEvent(EventPersonCreated, created(alice, "active"))
	h.tick() // the account at idp
	id, _ := scimAccount(t, f)
	h.status("offboarding", "2026-06-17")
	h.settle()
	wantDownstream(t, f, id, true, true, false)
	if got := h.b.ops(); len(got) != 0 {
		t.Fatalf("app-b was called: %v", got)
	}
	if r := h.onlyRun(); r.State != RunFailed || !reflect.DeepEqual(r.Steps[0].State, StepDone) {
		t.Fatalf("joiner %s %+v", r.State, r.Steps)
	}
}

// A leaver that only records a plan does not stand in for a real one.
func TestAPlanOnlyLeaverDoesNotAbsorbARealOne(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.status("former", leftOn)
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: "plan-1", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	h.mustEvent(EventPersonOffboarded, offboarded(alice))
	h.settle()
	wantDownstream(t, f, id, true, false, false)
}

// Flagging urgent also extends a live leaver that no longer covers the access.
func TestUrgentCoversAccessLinkedSince(t *testing.T) {
	h, f := gapHarness(t, nil)
	id := joined(t, h, f)
	h.offboard()
	h.takeBack(f, id, true)
	if err := h.eng.FlagUrgent(context.Background(), "user:admin", alice); err != nil {
		t.Fatal(err)
	}
	h.settle()
	wantDownstream(t, f, id, true, false, true)
}

// The offboarding event arrives after an administrator already dated the leaver.
func TestTheOffboardingEventKeepsAComingDate(t *testing.T) {
	h, f := gapHarness(t, nil)
	id := joined(t, h, f)
	h.status("offboarding", "")
	if _, _, err := h.eng.Start(context.Background(), StartRequest{Kind: KindLeaver, PartyID: alice, Trigger: "api", Key: "dated-1", EffectiveDate: "2026-06-12"}); err != nil {
		t.Fatal(err)
	}
	h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", leftOn))
	h.settle()
	wantDownstream(t, f, id, true, true, true)
	h.clk.add(3 * 24 * time.Hour)
	h.settle()
	wantDownstream(t, f, id, true, false, false)
}

func TestAnUpdateCarriesNoActiveFlag(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()
	c := &WebhookConnector{ConnName: "hooks", URL: srv.URL, Secret: "s", HTTP: NewOutboundClient(true, 5*time.Second)}
	if err := c.UpdateAccount(context.Background(), "k", "ext1", ident("alice@example.com")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"display_name"`) || strings.Contains(body, `"active"`) {
		t.Fatalf("payload %s", body)
	}
}
