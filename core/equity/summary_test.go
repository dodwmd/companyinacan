package equity

import (
	"context"
	"testing"
	"time"
)

func TestSummaryCountsPendingGrantsAndVestingDue(t *testing.T) {
	e := newEnv(t).base()
	build := summaryBuilder(e.s)
	hr := []string{"equity.read", "equity.write", "equity.sensitive-read", "equity.self-read"}
	figures := func(perms ...string) map[string]int64 {
		t.Helper()
		got, err := build(e.ctx, "user:harriet", perms)
		e.must(err)
		out := map[string]int64{}
		for _, f := range got {
			out[f.Key] = f.Count
		}
		return out
	}
	if got := figures(hr...); got["grants.pending_approval"] != 0 || got["vesting.upcoming"] != 0 || len(got) != 2 {
		t.Fatalf("empty: %v", got)
	}
	e.active(e.eveStk.ID, q(4800)) // vests from 2027-01-15 (12 month cliff), monthly to 2030-01-15
	id := e.draft(e.hr, e.founder.ID, q(100))
	m(e.s.SubmitGrant(e.ctx, e.hr, id))
	for date, vesting := range map[string]int64{
		"2026-03-10": 0, // the cliff is months away
		"2026-12-15": 0, // 31 days before it
		"2026-12-16": 1, // 30 days before it
		"2027-01-15": 1, // today counts
		"2029-12-16": 1,
		"2030-01-16": 0, // fully vested
	} {
		e.advance(date)
		if got := figures(hr...); got["grants.pending_approval"] != 1 || got["vesting.upcoming"] != vesting {
			t.Errorf("%s: %v, want 1 pending and %d vesting", date, got, vesting)
		}
	}
	// A holder, a person with only the board's permissions (as with their personal access token)
	// and no permission at all get nothing.
	for _, perms := range [][]string{{"equity.self-read"}, {"equity.read", "equity.approve", "equity.sensitive-read", "equity.admin"}, nil} {
		if got := figures(perms...); len(got) != 0 {
			t.Errorf("%v: %v", perms, got)
		}
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE resource = 'grants/summary-counts'`) == 0 {
		t.Error("the read is not audited")
	}
	e.s.audit = failingAuditor{}
	if _, err := build(e.ctx, "user:harriet", hr); err == nil {
		t.Error("figures without an audit record")
	}
}

// Only a board member with a directory person can approve, so only they are asked to
// (specs/073-attention-list); where the directory cannot say, the grant stays listed.
func TestSummarySaysWhetherTheGrantsAreThePersonsToApprove(t *testing.T) {
	board := []string{"equity.board", "equity.read", "equity.approve", "equity.sensitive-read", "equity.admin"}
	blocked := func(s *Service, subject string) bool {
		t.Helper()
		got, err := summaryBuilder(s)(context.Background(), subject, board)
		if err != nil || len(got) != 2 || got[0].Key != "grants.pending_approval" {
			t.Fatalf("%+v %v", got, err)
		}
		return got[0].Actionable != nil && !*got[0].Actionable
	}
	if !blocked(newEnv(t).s, "user:bea") {
		t.Error("without a directory no can-core sign-in may approve")
	}
	dir := &fakeDir{subjects: map[string]string{"user:bea": "pers_0000000000000000000000be"}}
	e := newEnv(t, func(o *Options) { o.Directory = dir })
	if blocked(e.s, "user:bea") {
		t.Error("a linked board member may approve")
	}
	if !blocked(e.s, "user:nobody") {
		t.Error("an account the directory links to nobody may not")
	}
	dir.down = true
	if blocked(e.s, "user:unseen") {
		t.Error("an unreachable directory hides the waiting grants")
	}
}

// stuckDir answers only when the caller gives up.
type stuckDir struct{ fakeDir }

func (*stuckDir) PersonForSubject(ctx context.Context, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// can-core gives a whole summary 2 seconds: a slow directory takes only a small part of them.
func TestSummaryDoesNotWaitLongForTheDirectory(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Directory = &stuckDir{} })
	start := time.Now()
	got, err := summaryBuilder(e.s)(context.Background(), "user:bea", []string{"equity.board", "equity.read", "equity.approve", "equity.sensitive-read", "equity.admin"})
	if took := time.Since(start); err != nil || len(got) != 2 || got[0].Actionable != nil || took > 800*time.Millisecond {
		t.Errorf("%+v %v after %s", got, err, took)
	}
}
