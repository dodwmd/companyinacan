package people

import (
	"errors"
	"strings"
	"testing"
)

// specs/079-hire-leave: a leaver always gets a checklist.

func offboardingTemplates(e *env) []Template {
	e.t.Helper()
	ts, err := e.s.ListTemplates(e.ctx, e.hr)
	e.must(err)
	var out []Template
	for _, t := range ts {
		if t.Kind == "offboarding" {
			out = append(out, t)
		}
	}
	return out
}

func TestOffboardingStartsADefaultChecklist(t *testing.T) {
	e := newEnv(t)
	boss, _ := e.person("Boss", "")
	p, self := e.person("Ada", boss.ID)
	q, _ := e.person("Grace", boss.ID)
	for _, id := range []string{p.ID, q.ID} {
		_, err := e.s.ChangeStatus(e.ctx, e.hr, id, StOffboarding, "", "")
		e.must(err)
	}
	if n := len(offboardingTemplates(e)); n != 1 {
		t.Fatalf("%d offboarding templates", n)
	}
	cls, err := e.s.ListChecklists(e.ctx, e.hr, p.ID)
	e.must(err)
	if len(cls) != 1 || cls[0].Kind != "offboarding" || len(cls[0].Tasks) != len(defaultOffboarding.Items) {
		t.Fatalf("%+v", cls)
	}
	for _, task := range cls[0].Tasks {
		// No machine action: ticking a task must not start provisioning or anything else, and no
		// task is the leaver's own.
		if task.Action != "" || task.AssigneeRole == "self" || task.AssigneeID == p.ID {
			t.Errorf("%+v", task)
		}
		if strings.Contains(task.Title, "Ada") {
			t.Errorf("a title names the person: %q", task.Title)
		}
	}
	// The leaver cannot tick HR's tasks.
	if _, err := e.s.CompleteTask(e.ctx, self, cls[0].Tasks[1].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("leaver completing an hr task: %v", err)
	}
	// Called off and started again: still one checklist.
	_, err = e.s.ChangeStatus(e.ctx, e.hr, p.ID, StActive, "", "")
	e.must(err)
	_, err = e.s.ChangeStatus(e.ctx, e.hr, p.ID, StOffboarding, "", "")
	e.must(err)
	if cls, _ = e.s.ListChecklists(e.ctx, e.hr, p.ID); len(cls) != 1 {
		t.Fatalf("%d checklists", len(cls))
	}
}

func TestACompanyWithItsOwnOffboardingTemplateGetsNoDefault(t *testing.T) {
	for _, auto := range []string{"", string(StOffboarding)} {
		e := newEnv(t)
		_, err := e.s.CreateTemplate(e.ctx, e.hr, TemplateInput{Name: "Ours", Kind: "offboarding", AutoStatus: auto,
			Items: []TemplateItem{{Title: "Say goodbye", AssigneeRole: "hr"}}})
		e.must(err)
		p, _ := e.person("Ada", "")
		_, err = e.s.ChangeStatus(e.ctx, e.hr, p.ID, StOffboarding, "", "")
		e.must(err)
		if ts := offboardingTemplates(e); len(ts) != 1 || ts[0].Name != "Ours" {
			t.Fatalf("auto %q: %+v", auto, ts)
		}
	}
}

// Templates cannot be removed, so the defaults give way to a company's own made afterwards.
func TestOwnOffboardingTemplateCreatedAfterTheDefaultReplacesIt(t *testing.T) {
	for _, auto := range []string{"", string(StOffboarding)} {
		e := newEnv(t)
		leave := func(name string) (string, []Checklist) {
			p, _ := e.person(name, "")
			_, err := e.s.ChangeStatus(e.ctx, e.hr, p.ID, StOffboarding, "", "")
			e.must(err)
			cls, err := e.s.ListChecklists(e.ctx, e.hr, p.ID)
			e.must(err)
			return p.ID, cls
		}
		_, first := leave("Ada")
		if len(first) != 1 || first[0].TemplateID != defaultOffboardingID {
			t.Fatalf("auto %q: %+v", auto, first)
		}
		own, err := e.s.CreateTemplate(e.ctx, e.hr, TemplateInput{Name: "Ours", Kind: "offboarding", AutoStatus: auto,
			Items: []TemplateItem{{Title: "Say goodbye", AssigneeRole: "hr"}}})
		e.must(err)
		_, later := leave("Grace")
		switch {
		case auto == "" && len(later) != 0:
			t.Fatalf("a manual template of the company's: %+v", later)
		case auto != "" && (len(later) != 1 || later[0].TemplateID != own.ID):
			t.Fatalf("auto %q: %+v", auto, later)
		}
	}
}

func TestOwnOnboardingTemplateCreatedAfterTheDefaultReplacesIt(t *testing.T) {
	e := newEnv(t)
	h := e.s.CanEventHandler()
	e.must(h(e.ctx, hiredEvent("evt_a", "cand_aaaaaaaaaaaa")))
	own, err := e.s.CreateTemplate(e.ctx, e.hr, TemplateInput{Name: "Ours", Kind: "onboarding", AutoStatus: string(StOnboarding),
		Items: []TemplateItem{{Title: "Say hello", AssigneeRole: "hr"}}})
	e.must(err)
	e.must(h(e.ctx, hiredEvent("evt_b", "cand_bbbbbbbbbbbb")))
	people, _, err := e.s.ListPeople(e.ctx, e.hr, PersonFilter{})
	e.must(err)
	if len(people) != 2 {
		t.Fatalf("%d people", len(people))
	}
	cls, err := e.s.ListChecklists(e.ctx, e.hr, people[1].ID)
	e.must(err)
	if len(cls) != 1 || cls[0].TemplateID != own.ID {
		t.Fatalf("%+v", cls)
	}
}

func TestAPendingOffboardingChecksNothingOutUntilItsDate(t *testing.T) {
	e := newEnv(t)
	p, _ := e.person("Ada", "")
	_, err := e.s.ChangeStatus(e.ctx, e.hr, p.ID, StOffboarding, "2099-01-01", "")
	e.must(err)
	if cls, _ := e.s.ListChecklists(e.ctx, e.hr, p.ID); len(cls) != 0 || len(offboardingTemplates(e)) != 0 {
		t.Fatalf("a future change already made a checklist: %+v", cls)
	}
}
