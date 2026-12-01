package provision

import (
	"context"
	"testing"
	"time"
)

func (h *harness) flagUrgent() {
	h.t.Helper()
	if err := h.eng.FlagUrgent(context.Background(), "user:admin", alice); err != nil {
		h.t.Fatal(err)
	}
	h.settle()
}

func (h *harness) flagged() bool {
	h.t.Helper()
	ok, err := h.st.isUrgent(context.Background(), alice)
	if err != nil {
		h.t.Fatal(err)
	}
	return ok
}

// The flag was about the termination that was called off: the next one waits for its last day.
func TestACallOffClearsTheUrgentFlag(t *testing.T) {
	for name, finished := range map[string]bool{"live leaver": false, "finished leaver": true} {
		t.Run(name, func(t *testing.T) {
			h, f := gapHarness(t, nil)
			id := joined(t, h, f)
			h.offboard()
			h.flagUrgent()
			wantDownstream(t, f, id, true, false, false)
			if finished {
				h.exec(`UPDATE runs SET state='succeeded' WHERE kind='leaver'`)
			}
			h.clk.add(time.Minute)
			h.callOff()
			if h.flagged() {
				t.Fatal("still flagged after the call-off")
			}
			h.takeBack(f, id, true)
			h.status("offboarding", "2026-06-30")
			h.mustEvent(EventPersonStatusChanged, statusChanged(alice, "active", "offboarding", "2026-06-30"))
			h.settle()
			wantDownstream(t, f, id, true, true, true)
			h.flagUrgent() // and it can be flagged again
			// the group was given back by hand, which the module has no record of
			wantDownstream(t, f, id, true, false, true)
		})
	}
}

// A call-off that is late, or that the directory cannot confirm, leaves the flag alone.
func TestAnUnconfirmedCallOffKeepsTheUrgentFlag(t *testing.T) {
	h, f := gapHarness(t, nil)
	joined(t, h, f)
	h.offboard()
	h.flagUrgent()
	h.exec(`UPDATE runs SET state='succeeded' WHERE kind='leaver'`)
	h.clk.add(time.Minute)
	late := statusChanged(alice, "offboarding", "active", leftOn)
	if err := h.event(EventPersonStatusChanged, late); err == nil {
		t.Error("acknowledged while the directory still says offboarding")
	}
	h.down(true)
	if err := h.event(EventPersonStatusChanged, late); err == nil {
		t.Error("acknowledged without a directory")
	}
	h.down(false)
	if !h.flagged() {
		t.Fatal("the flag was cleared")
	}
}

// Flagged again while the call-off is being confirmed: that flag is for what happens now.
func TestAFlagRaisedDuringACallOffStays(t *testing.T) {
	h, f := gapHarness(t, nil)
	joined(t, h, f)
	h.offboard()
	h.flagUrgent()
	h.clk.add(time.Minute)
	h.status("active", "")
	h.eng.Dir = &flagDuringGet{Directory: h.dir, h: h}
	if err := h.event(EventPersonStatusChanged, statusChanged(alice, "offboarding", "active", leftOn)); err != nil {
		t.Fatal(err)
	}
	if !h.flagged() {
		t.Fatal("the newer flag was cleared")
	}
}

// flagDuringGet answers "active", then the person starts offboarding again and is flagged before
// the answer is used.
type flagDuringGet struct {
	Directory
	h    *harness
	done bool
}

func (d *flagDuringGet) Get(ctx context.Context, party string) (Person, error) {
	p, err := d.Directory.Get(ctx, party)
	if !d.done {
		d.done = true
		d.h.status("offboarding", leftOn)
		if ferr := d.h.eng.FlagUrgent(ctx, "user:admin", party); ferr != nil {
			d.h.t.Error(ferr)
		}
	}
	return p, err
}
