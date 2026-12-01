package pat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// A token that could vote, approve or attest is only issued right after its issuer proved who they
// are (specs/077-board-directory-link).
func TestVotingAndAttestingTokensNeedARecentSignIn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	perms := map[string][]string{
		"board":  {"board.read", "board.vote", "board.approve"},
		"entity": {"entity.read", "entity.attest"},
	}
	for id, p := range perms {
		m := config.Module{ID: id, Version: "1.0.0", Permissions: p}
		if err := e.db.UpsertModule(ctx, store.Module{ID: id, Version: "1.0.0", Namespace: "mod-" + id, ServiceAccount: id, State: store.StateEnabled, Manifest: m}, nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, one := range p[1:] {
			req := IssueRequest{Name: "x", Module: id, Permissions: []string{p[0], one}, TTL: time.Hour}
			if _, err := e.s.Issue(ctx, "user:alice", req); !errors.Is(err, ErrStepUp) {
				t.Errorf("%s without a recent sign-in: %v", one, err)
			}
			req.RecentAuth = true
			if _, err := e.s.Issue(ctx, "user:alice", req); err != nil {
				t.Errorf("%s with one: %v", one, err)
			}
		}
		if _, err := e.s.Issue(ctx, "user:alice", IssueRequest{Name: "y", Module: id, Permissions: p[:1], TTL: time.Hour}); err != nil {
			t.Errorf("%s read only: %v", id, err)
		}
	}
}
