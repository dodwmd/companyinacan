package wiring

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/people"
	"github.com/dodwmd/companyinacan/core/work"
	"github.com/dodwmd/companyinacan/core/worklink"
)

const (
	workAdmin  = "work-admin-token-0123456789abcdefghijkl"
	workPeople = "work-people-token-0123456789abcdefghijk"
)

func startWork(t *testing.T, project string) http.Handler {
	t.Helper()
	cfg := work.DefaultConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "work.db")
	cfg.ActionItems.Project = project
	app, err := work.NewApp(cfg, work.Secrets{AdminToken: workAdmin, PeopleToken: workPeople}, work.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app.Handler()
}

// specs/072-oneonone-action-issues: the real people service, its real client and the real
// tracker.
func TestOneOnOneActionBecomesAWorkIssue(t *testing.T) {
	ctx := context.Background()
	tracker := startWork(t, "TEAM")
	srv := httptest.NewServer(tracker)
	t.Cleanup(srv.Close)
	kr, err := people.ParseKeyring("k1 000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := people.Open(filepath.Join(t.TempDir(), "people.db"), people.Options{Keyring: kr, Work: &worklink.Client{BaseURL: srv.URL, Token: workPeople}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	hr := people.Actor{Subject: "svc-hr", Roles: []string{people.RoleHR, people.RoleAdmin}}
	person := func(name, manager string, roles ...string) people.Actor {
		t.Helper()
		p, err := svc.CreatePerson(ctx, hr, people.PersonInput{Kind: "employee", Status: people.StActive, GivenName: name, FamilyName: "Example",
			WorkEmail: strings.ToLower(name) + "@example.com", SSOSubject: "user:" + strings.ToLower(name), StartDate: "2025-01-06"})
		if err != nil {
			t.Fatal(err)
		}
		if manager != "" {
			if _, err := svc.SetManager(ctx, hr, p.ID, manager); err != nil {
				t.Fatal(err)
			}
		}
		return people.Actor{Subject: p.SSOSubject, Roles: roles, PersonID: p.ID, HasPerson: true, Status: people.StActive}
	}
	boss := person("Boss", "", people.RoleEmployee, people.RoleManager)
	rep := person("Rep", boss.PersonID, people.RoleEmployee)
	series, err := svc.CreateSeries(ctx, boss, rep.PersonID, "weekly")
	if err != nil {
		t.Fatal(err)
	}
	meeting := func(in time.Duration) string {
		t.Helper()
		m, err := svc.ScheduleMeeting(ctx, boss, series.ID, time.Now().Add(in))
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	first, second := meeting(time.Hour), meeting(8*24*time.Hour)
	if err := svc.SetNotes(ctx, boss, first, "private: performance concern", true); err != nil {
		t.Fatal(err)
	}
	action, err := svc.AddAction(ctx, boss, first, "talk to the doctor about the leave", rep.PersonID, "2026-12-15")
	if err != nil {
		t.Fatal(err)
	}
	in := people.ActionIssueInput{Title: "Write the handover plan", Priority: "P1"}

	// The project is not there yet: said so, and nothing is made.
	if _, _, err := svc.CreateActionIssue(ctx, rep, action.ID, in); !errors.Is(err, people.ErrConflict) || !strings.Contains(err.Error(), "does not exist or is archived") {
		t.Fatalf("%v", err)
	}
	mustCall(t, tracker, 201, workAdmin, "POST", "/v1/projects", map[string]any{"key": "TEAM", "name": "Team"})
	made, created, err := svc.CreateActionIssue(ctx, rep, action.ID, in)
	if err != nil || !created || made.WorkIssueID != "TEAM-1" {
		t.Fatalf("%+v %v %v", made, created, err)
	}

	issue := mustCall(t, tracker, 200, workAdmin, "GET", "/v1/issues/TEAM-1", nil)
	if issue["title"] != "Write the handover plan" || issue["assignee"] != "user:rep" || issue["priority"] != "P1" || issue["due_date"] != "2026-12-15" || issue["reporter"] != "can:people" {
		t.Fatalf("%v", issue)
	}
	// Everything a reader of the tracker can see about it.
	for _, path := range []string{"/v1/issues/TEAM-1", "/v1/issues/TEAM-1/activity", "/v1/issues/TEAM-1/comments", "/v1/audit", "/v1/issues"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+workAdmin)
		tracker.ServeHTTP(w, r)
		for _, leak := range []string{"concern", "doctor", first, series.ID, action.ID, boss.PersonID, rep.PersonID, "user:boss"} {
			if strings.Contains(w.Body.String(), leak) {
				t.Errorf("%s shows %q", path, leak)
			}
		}
	}

	follow := func() []people.ActionItem {
		t.Helper()
		m, err := svc.GetMeeting(ctx, boss, second)
		if err != nil {
			t.Fatal(err)
		}
		return m.FollowUps
	}
	if f := follow(); len(f) != 1 || f[0].Work.State != people.WorkLinked || f[0].Work.Category != "todo" {
		t.Fatalf("%+v", f)
	}
	for _, to := range []string{"in_progress", "in_review", "done"} {
		mustCall(t, tracker, 200, workAdmin, "POST", "/v1/issues/TEAM-1/transitions", map[string]any{"to": to})
	}
	if f := follow(); len(f) != 0 {
		t.Fatalf("done in the tracker but carried over: %+v", f)
	}

	// The tracker goes away: the 1:1 still opens.
	srv.Close()
	m, err := svc.GetMeeting(ctx, rep, first)
	if err != nil || len(m.Actions) != 1 || m.Actions[0].Work.State != people.WorkUnavailable || m.Actions[0].Status != "done" {
		t.Fatalf("%+v %v", m, err)
	}
}
