package runtime

import (
	"context"
	"database/sql"
	"testing"

	"github.com/dodwmd/companyinacan/core/server/store"
)

// Only a manager who can sign in is waited for (specs/070-approvals-inbox).
func TestActiveAccount(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, name := range []string{"ready", "disabled"} {
		if _, err := db.CreateAdmin(ctx, name, "hash", "secret"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.InTx(ctx, func(tx *sql.Tx) error {
		_, err := db.InsertPendingAccount(ctx, tx, "invited")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE admin_users SET disabled_at=1 WHERE username='disabled'`); err != nil {
		t.Fatal(err)
	}
	// An account with no password that signs in through single sign-on is set up.
	if _, err := db.CreateSSOUser(ctx, "sso-ann", store.SSOIdentity{IssuerHash: "i", Subject: "ann"}, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE admin_users SET auth_source='local' WHERE username='sso-ann'`); err != nil {
		t.Fatal(err)
	}
	active := activeAccount(db)
	for subject, want := range map[string]bool{
		"user:ready": true, "user:sso-ann": true,
		"user:disabled": false, "user:invited": false, "user:nobody": false, "party:ready": false,
	} {
		if got, err := active(ctx, subject); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", subject, got, err, want)
		}
	}
}
