package provision

import (
	"context"
	"testing"
	"time"
)

func (h *harness) leaverOf(party string) Run {
	h.t.Helper()
	for _, r := range h.runs() {
		if r.Kind == KindLeaver && r.PartyID == party {
			return h.run(r.ID)
		}
	}
	h.t.Fatalf("no leaver for %s", party)
	return Run{}
}

func (h *harness) leaves(party string) {
	h.t.Helper()
	h.dir.put(person(party, "former", "alice@example.com"))
	h.mustEvent(EventPersonOffboarded, offboarded(party))
	h.settle()
}

// A returning employee's new record adopts the old account. The old record's pending deletion must
// not take it; the new record's own deletion must still happen.
func TestOnlyTheNewestHolderDeletesAnAccount(t *testing.T) {
	for name, c := range map[string]struct {
		first, second      int // days to deletion of the leaver of alice and of bob
		aliceLeavesTooLate bool
	}{
		"old deletion due first":           {first: 30, second: 60},
		"new deletion due first":           {first: 60, second: 30},
		"old record updated after the new": {first: 30, second: 60, aliceLeavesTooLate: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = c.first })
			id := joined(t, h, f)
			if !c.aliceLeavesTooLate {
				h.leaves(alice)
				h.takeBack(f, id, false)
			}
			h.clk.add(time.Hour)
			h.dir.put(person(bob, "active", "alice@example.com"))
			h.mustEvent(EventPersonCreated, created(bob, "active"))
			h.settle()
			h.clk.add(time.Hour)
			if c.aliceLeavesTooLate {
				h.leaves(alice)
			}
			h.eng.Policy.DeleteAfterDays = c.second
			h.leaves(bob)
			h.clk.add(31 * day)
			h.settle()
			exists, _, _ := downstream(f, id)
			if exists != (c.second == 60) {
				t.Fatalf("after the first date: exists=%v", exists)
			}
			h.clk.add(30 * day)
			h.settle()
			if exists, _, _ := downstream(f, id); exists {
				t.Fatalf("the newest holder's deletion did not run: %+v", h.leaverOf(bob).Steps)
			}
			wantSteps(t, h.leaverOf(bob), "idp", "remove_group done", "disable_account done", "delete_account done")
			old := h.leaverOf(alice)
			if s := old.Steps[len(old.Steps)-1]; s.Op != opDeleteAccount || s.Connector != "app-b" {
				t.Fatalf("unexpected order %+v", old.Steps)
			}
			for _, s := range old.Steps {
				if s.Op == opDeleteAccount && s.Connector == "idp" && (s.State != StepDead || s.ErrorCode != codeMismatch) {
					t.Fatalf("the old record's deletion: %+v", s)
				}
			}
		})
	}
}

func TestADeletionSparesAnAccountAnOlderRecordStillUses(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.DeleteAfterDays = 30 })
	id := joined(t, h, f)
	h.clk.add(time.Hour)
	h.dir.put(person(bob, "active", "alice@example.com"))
	h.mustEvent(EventPersonCreated, created(bob, "active"))
	h.settle()
	h.leaves(bob)
	h.clk.add(31 * day)
	h.settle()
	if exists, _, _ := downstream(f, id); !exists {
		t.Fatal("deleted an account that is active for another record")
	}
}

// Accounts recorded before held_since existed are dated by the step that created them.
func TestTheHeldSinceMigrationDatesRecordedAccounts(t *testing.T) {
	h, f := gapHarness(t, nil)
	joined(t, h, f)
	h.linkAccounts(bob, "app-b")
	h.clk.add(day)
	h.exec(`UPDATE accounts SET updated_at=updated_at+86400, held_since=0`)
	sql, err := migrationFS.ReadFile("migrations/004_held_since.sql")
	if err != nil {
		t.Fatal(err)
	}
	h.exec(`ALTER TABLE accounts DROP COLUMN held_since`)
	h.exec(string(sql))
	var fromStep, fromUpdate int
	row := h.st.db.QueryRowContext(context.Background(), `SELECT
		(SELECT count(*) FROM accounts WHERE party_id=? AND held_since=updated_at-86400),
		(SELECT count(*) FROM accounts WHERE party_id=? AND held_since=updated_at)`, alice, bob)
	if err := row.Scan(&fromStep, &fromUpdate); err != nil || fromStep != 2 || fromUpdate != 1 {
		t.Fatalf("dated from the step %d, from the last update %d, %v", fromStep, fromUpdate, err)
	}
}

// A mover that finds the person gone grants nothing but still takes away what it was to remove.
func TestAMoverForSomebodyGoneStillRemovesGroups(t *testing.T) {
	h, f := gapHarness(t, func(p *Policy) { p.Conn = map[string]ConnConfig{"idp": {Name: "idp"}} })
	h.status("active", "")
	f.users["u9"] = map[string]any{"userName": "alice@example.com", "active": true}
	f.groups["g1"]["u9"] = true
	h.link("u9")
	h.exec(`INSERT INTO applied_groups(party_id,connector,grp) VALUES (?,?,?)`, alice, "idp", "Staff")
	mover := h.start(KindMover, "move-1")
	h.status("former", leftOn)
	h.settle()
	wantDownstream(t, f, "u9", true, true, false)
	wantSteps(t, h.run(mover.ID), "idp", "update_account dead not_employed", "remove_group done")
}
