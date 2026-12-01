package outhook

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/server/store"
	"github.com/dodwmd/companyinacan/core/server/webhook"
)

// A new secret is sealed with the same key; replacing the key is what makes a copy of it useless.
func TestReplaceKey(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	w, _ := f.create("crm")
	off, _ := f.create("old")
	if err := f.svc.SetEnabled(ctx, owner, off.ID, false); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(f.key) // what an old backup holds
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ReplaceKey(ctx, Actor{Name: "root"}); !errors.Is(err, ErrStepUp) {
		t.Fatalf("stale sign-in: %v", err)
	}
	f.publish() // waiting when the key is replaced
	if err := f.svc.ReplaceKey(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if now, err := os.ReadFile(f.key); err != nil || string(now) == string(copied) {
		t.Fatalf("the key was not replaced: %v", err)
	}
	if h := f.hook(w.ID); h.State != store.WebhookDisabled || h.DisabledReason != store.ReasonSecret {
		t.Errorf("%s %s", h.State, h.DisabledReason)
	}
	if h := f.hook(off.ID); h.DisabledReason != store.ReasonOperator {
		t.Errorf("a webhook already off: %s", h.DisabledReason)
	}
	if f.deliveries(store.StatusPending) != 0 {
		t.Error("something is still waiting")
	}
	secret, err := f.svc.Rotate(ctx, owner, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldKey, err := hex.DecodeString(strings.TrimSpace(string(copied)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&sealer{key: oldKey}).open(f.hook(w.ID).SecretSealed, w.ID); !errors.Is(err, errSealed) {
		t.Errorf("the copied key opens the new secret: %v", err)
	}
	f.restart() // the new key is the one on disk
	if err := f.svc.SetEnabled(ctx, owner, w.ID, true); err != nil {
		t.Fatal(err)
	}
	f.publish()
	f.svc.RunOnce(ctx)
	reqs := f.rc.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	h := reqs[0].header
	if h.Get(webhook.HeaderSignature) != webhook.Sign(secret, f.clock.Now(), reqs[0].body) {
		t.Error("not signed with the new secret")
	}
	if !strings.Contains(f.auditText(), "webhook.replace_key") {
		t.Error("not audited")
	}
}

func TestReplaceKeyThatCannotBeWrittenChangesNothing(t *testing.T) {
	f := newFixture(t)
	w, _ := f.create("crm")
	// the temporary the key is written through cannot be made
	if err := os.MkdirAll(filepath.Join(f.key+".tmp", "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ReplaceKey(context.Background(), owner); err == nil {
		t.Fatal("no error")
	}
	if h := f.hook(w.ID); h.State != store.WebhookEnabled {
		t.Errorf("switched off: %s", h.DisabledReason)
	}
	if strings.Contains(f.auditText(), "webhook.replace_key") {
		t.Error("audited as done")
	}
}
