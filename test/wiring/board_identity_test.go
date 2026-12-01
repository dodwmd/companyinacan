package wiring

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/board"
	"github.com/dodwmd/companyinacan/core/people"
)

// The directory client of board and entity against the real people API, with the read-only lookup
// credential can-core copies to them (specs/077-board-directory-link).
func TestBoardResolvesCallersThroughThePeopleDirectory(t *testing.T) {
	ctx := context.Background()
	kr, err := people.ParseKeyring("k1 " + strings.Repeat("ab", 32) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := people.Open(filepath.Join(t.TempDir(), "p.db"), people.Options{Keyring: kr})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	hr := people.Actor{Subject: "svc-can-core", Roles: []string{people.RoleHR, people.RoleAdmin}}
	ann, err := svc.CreatePerson(ctx, hr, people.PersonInput{Kind: "employee", Status: "active", GivenName: "Ann", FamilyName: "A", SSOSubject: "user:ann"})
	if err != nil {
		t.Fatal(err)
	}
	tokens := &people.StaticTokens{}
	lookup := strings.Repeat("l00kup", 6)
	people.AddLookupToken(tokens, lookup)
	srv := httptest.NewServer((&people.API{Svc: svc, Auth: tokens, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()

	d := &board.HTTPDirectory{BaseURL: srv.URL, Token: lookup}
	for subject, want := range map[string]string{"user:ann": ann.ID, "user:Ann": "", "user:ANN": "", "user:nobody": ""} {
		if got, err := d.PersonForSubject(ctx, subject); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", subject, got, err, want)
		}
	}
	if ok, err := d.PersonExists(ctx, ann.ID); err != nil || !ok {
		t.Errorf("exists = %v, %v", ok, err)
	}
	if ok, err := d.PersonExists(ctx, "pers_0000000000000000000000ff"); err != nil || ok {
		t.Errorf("made-up id exists = %v, %v", ok, err)
	}
	// an erased person is nobody's, and is no person to give a seat to
	for _, to := range []people.Status{people.StOffboarding, people.StFormer} {
		if _, err := svc.ChangeStatus(ctx, hr, ann.ID, to, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.RequestErasure(ctx, hr, ann.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := d.PersonForSubject(ctx, "user:ann"); err != nil || got != "" {
		t.Errorf("erased: %q, %v", got, err)
	}
	if ok, err := d.PersonExists(ctx, ann.ID); err != nil || ok {
		t.Errorf("erased person exists = %v, %v", ok, err)
	}
	wrong := &board.HTTPDirectory{BaseURL: srv.URL, Token: "wrong-token-000000000000000000"}
	if got, err := wrong.PersonForSubject(ctx, "user:ann"); err == nil {
		t.Errorf("a refused credential answered %q", got)
	}
}
