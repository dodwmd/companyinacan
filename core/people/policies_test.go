package people

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// Company policies (specs/084-policies). All names and texts are fake.

func (e *env) publish(title, body string) *PolicyVersion {
	e.t.Helper()
	v, err := e.s.CreatePolicy(e.ctx, e.hr, PolicyInput{Title: title, Body: body, Everyone: true})
	e.must(err)
	return v
}

func (e *env) next(v *PolicyVersion, body string) *PolicyVersion {
	e.t.Helper()
	n, err := e.s.PublishPolicyVersion(e.ctx, e.hr, v.PolicyID, PolicyInput{Title: v.Title, Body: body, Everyone: true, BaseVersion: v.Version})
	e.must(err)
	return n
}

func (e *env) report(versionID string) *PolicyReport {
	e.t.Helper()
	r, err := e.s.PolicyCompletion(e.ctx, e.hr, versionID)
	e.must(err)
	return r
}

func (e *env) scalar(q string, args ...any) int {
	e.t.Helper()
	var n int
	e.must(e.s.db.QueryRow(q, args...).Scan(&n))
	return n
}

// account links a person to a can-core style account, which reminders need.
func (e *env) account(given string) (*Person, Actor) {
	e.t.Helper()
	p, err := e.s.CreatePerson(e.ctx, e.hr, PersonInput{Kind: "employee", Status: StActive, GivenName: given, FamilyName: "Example", SSOSubject: "user:" + strings.ToLower(given)})
	e.must(err)
	return p, Actor{Subject: p.SSOSubject, Roles: []string{RoleEmployee}, PersonID: p.ID, HasPerson: true, Status: StActive}
}

func (e *env) events(typ string) []Event {
	e.t.Helper()
	all, err := e.s.AllEvents(e.ctx)
	e.must(err)
	return slices.DeleteFunc(all, func(ev Event) bool { return ev.Type != typ })
}

func TestPolicyAcknowledgement(t *testing.T) {
	e := newEnv(t)
	ann, annA := e.person("Ann", "", RoleEmployee)
	v := e.publish("Handbook", "Be kind.\r\nLock your screen.")
	if v.Version != 1 || !v.Current || v.Body != "Be kind.\nLock your screen." || v.SHA256 != PolicyHash("Handbook", v.Body) || v.DueDays != 14 {
		t.Fatalf("version = %+v", v)
	}
	mine, err := e.s.MyPolicies(e.ctx, annA)
	e.must(err)
	if len(mine) != 1 || mine[0].Status != AckPending || mine[0].DueDate != "2026-03-24" {
		t.Fatalf("mine = %+v", mine)
	}
	if _, err := e.s.AcknowledgePolicy(e.ctx, annA, v.ID, strings.Repeat("0", 64)); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong hash: %v", err)
	}
	ack, err := e.s.AcknowledgePolicy(e.ctx, annA, v.ID, v.SHA256)
	e.must(err)
	if ack.PersonID != ann.ID || ack.SHA256 != v.SHA256 || ack.AcknowledgedAt != "2026-03-10T09:00:00Z" {
		t.Fatalf("ack = %+v", ack)
	}
	*e.clock = e.clock.Add(time.Hour)
	again, err := e.s.AcknowledgePolicy(e.ctx, annA, v.ID, v.SHA256)
	e.must(err)
	if *again != *ack || e.scalar(`SELECT COUNT(*) FROM policy_acks`) != 1 {
		t.Fatalf("repeat = %+v", again)
	}
	r := e.report(v.ID)
	if r.Required != 1 || r.Acknowledged != 1 || r.Overdue != 0 || !r.ContentIntact || r.Version.Body != "" || r.People[0].SHA256 != v.SHA256 {
		t.Fatalf("report = %+v", r)
	}
	// The publication and the acknowledgement are in the audit trail with the content hash.
	for _, w := range []struct{ action, actor string }{{"publish", "svc:svc-hr"}, {"acknowledge", ann.ID}} {
		ev := e.aud.find(w.action, "policy-version:"+v.ID, "ok")
		if ev == nil || ev.Actor != w.actor || !slices.Equal(ev.Fields, []string{"sha256:" + v.SHA256}) {
			t.Errorf("%s audit = %+v", w.action, ev)
		}
	}
	if e.aud.find("read", "policy-report:"+v.ID, "ok") == nil {
		t.Error("reading the evidence is not audited")
	}
}

func TestPolicyAuthorisation(t *testing.T) {
	e := newEnv(t)
	boss, bossA := e.person("Boss", "", RoleEmployee, RoleManager)
	_, annA := e.person("Ann", boss.ID, RoleEmployee)
	ben, benA := e.person("Ben", boss.ID, RoleEmployee)
	team, err := e.s.CreateOrgUnit(e.ctx, e.hr, "teams", OrgInput{Name: "Core"})
	e.must(err)
	_, err = e.s.UpdatePerson(e.ctx, e.hr, ben.ID, PersonPatch{TeamID: &team.ID})
	e.must(err)
	v, err := e.s.CreatePolicy(e.ctx, e.hr, PolicyInput{Title: "On call", Body: "Answer the phone.", TeamIDs: []string{team.ID}})
	e.must(err)

	// Only hr and admin publish, archive and see who acknowledged: not employees, not managers.
	for name, a := range map[string]Actor{"employee": annA, "manager": bossA, "audience": benA} {
		in := PolicyInput{Title: "x", Body: "y", Everyone: true}
		_, err := e.s.CreatePolicy(e.ctx, a, in)
		wantForbidden(t, name+" create", err)
		in.BaseVersion = 1
		_, err = e.s.PublishPolicyVersion(e.ctx, a, v.PolicyID, in)
		wantForbidden(t, name+" publish", err)
		wantForbidden(t, name+" archive", e.s.ArchivePolicy(e.ctx, a, v.PolicyID))
		_, err = e.s.ListPolicies(e.ctx, a)
		wantForbidden(t, name+" list", err)
		_, err = e.s.PolicyVersions(e.ctx, a, v.PolicyID)
		wantForbidden(t, name+" versions", err)
		_, err = e.s.PolicyCompletion(e.ctx, a, v.ID)
		wantForbidden(t, name+" report", err)
		_, err = e.s.OverduePolicies(e.ctx, a)
		wantForbidden(t, name+" overdue", err)
		if e.s.CanManagePolicies(a) {
			t.Errorf("%s can manage", name)
		}
	}

	// Outside the audience the version does not exist, to read or to acknowledge.
	for name, a := range map[string]Actor{"employee": annA, "manager": bossA} {
		if _, err := e.s.GetPolicyVersion(e.ctx, a, v.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s read: %v", name, err)
		}
		if _, err := e.s.AcknowledgePolicy(e.ctx, a, v.ID, v.SHA256); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s ack: %v", name, err)
		}
		if l, err := e.s.MyPolicies(e.ctx, a); err != nil || len(l) != 0 {
			t.Errorf("%s mine: %v %v", name, l, err)
		}
	}
	if got, err := e.s.GetPolicyVersion(e.ctx, benA, v.ID); err != nil || got.MyStatus != AckPending {
		t.Fatalf("audience read: %+v %v", got, err)
	}
	if got, err := e.s.GetPolicyVersion(e.ctx, e.hr, v.ID); err != nil || got.MyStatus != "" {
		t.Fatalf("hr read: %+v %v", got, err)
	}

	// Nobody acknowledges for somebody else: a service account has no person, and an hr person
	// outside the audience has nothing to acknowledge.
	_, err = e.s.AcknowledgePolicy(e.ctx, e.hr, v.ID, v.SHA256)
	wantForbidden(t, "service account", err)
	_, hrA := e.person("Hana", "", RoleEmployee, RoleHR)
	if _, err := e.s.AcknowledgePolicy(e.ctx, hrA, v.ID, v.SHA256); !errors.Is(err, ErrNotFound) {
		t.Errorf("hr for others: %v", err)
	}

	// A restricted token needs the matching permission on top of the role.
	limited := benA
	limited.Restricted, limited.Perms = true, []string{"people.read", "people.policies.read"}
	_, err = e.s.AcknowledgePolicy(e.ctx, limited, v.ID, v.SHA256)
	wantForbidden(t, "token without ack", err)
	limited.Perms = []string{"people.read"}
	if _, err := e.s.GetPolicyVersion(e.ctx, limited, v.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("token without read: %v", err)
	}
	restrictedHR := hrA
	restrictedHR.Restricted, restrictedHR.Perms = true, []string{"people.read", "people.write", "people.policies.read"}
	_, err = e.s.ListPolicies(e.ctx, restrictedHR)
	wantForbidden(t, "hr token without policies.admin", err)

	// Somebody who has left keeps no access.
	gone := benA
	gone.Status = StFormer
	_, err = e.s.AcknowledgePolicy(e.ctx, gone, v.ID, v.SHA256)
	wantForbidden(t, "former", err)
	if e.scalar(`SELECT COUNT(*) FROM policy_acks`) != 0 {
		t.Fatal("a refused acknowledgement was recorded")
	}
}

func wantForbidden(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("%s: err = %v, want forbidden", what, err)
	}
}

func TestPolicyNewVersionAsksAgain(t *testing.T) {
	e := newEnv(t)
	_, annA := e.person("Ann", "", RoleEmployee)
	_, benA := e.person("Ben", "", RoleEmployee)
	v1 := e.publish("Handbook", "One.")
	_, err := e.s.AcknowledgePolicy(e.ctx, annA, v1.ID, v1.SHA256)
	e.must(err)

	// base_version stops a second publication from the same starting point.
	v2 := e.next(v1, "Two.")
	_, err = e.s.PublishPolicyVersion(e.ctx, e.hr, v1.PolicyID, PolicyInput{Title: "Handbook", Body: "Other.", Everyone: true, BaseVersion: 1})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if v2.Version != 2 || v2.SHA256 == v1.SHA256 {
		t.Fatalf("v2 = %+v", v2)
	}
	for name, a := range map[string]Actor{"acknowledged v1": annA, "not v1": benA} {
		mine, err := e.s.MyPolicies(e.ctx, a)
		e.must(err)
		if mine[0].VersionID != v2.ID || mine[0].Status != AckPending {
			t.Fatalf("%s: %+v", name, mine)
		}
	}
	// Ben had the old page open: his acknowledgement of it is refused and points at the new one.
	if _, err := e.s.AcknowledgePolicy(e.ctx, benA, v1.ID, v1.SHA256); !errors.Is(err, ErrConflict) {
		t.Fatalf("superseded: %v", err)
	}
	if _, err := e.s.GetPolicyVersion(e.ctx, benA, v1.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("old unacknowledged version: %v", err)
	}
	// Ann keeps access to the text she acknowledged, and the old evidence stays.
	old, err := e.s.GetPolicyVersion(e.ctx, annA, v1.ID)
	e.must(err)
	if old.Body != "One." || old.Current || old.MyStatus != AckAcknowledged {
		t.Fatalf("old = %+v", old)
	}
	r1 := e.report(v1.ID)
	if r1.Required != 0 || len(r1.People) != 1 || r1.People[0].Required || r1.People[0].SHA256 != v1.SHA256 {
		t.Fatalf("old report = %+v", r1)
	}
	if r2 := e.report(v2.ID); r2.Required != 2 || r2.Acknowledged != 0 {
		t.Fatalf("new report = %+v", r2)
	}
	vs, err := e.s.PolicyVersions(e.ctx, e.hr, v1.PolicyID)
	e.must(err)
	if len(vs) != 2 || vs[0].Version != 2 || vs[1].Current {
		t.Fatalf("versions = %+v", vs)
	}

	// Archiving stops asking; the evidence stays and no further version can be published.
	e.must(e.s.ArchivePolicy(e.ctx, e.hr, v1.PolicyID))
	e.must(e.s.ArchivePolicy(e.ctx, e.hr, v1.PolicyID)) // idempotent
	if mine, err := e.s.MyPolicies(e.ctx, benA); err != nil || len(mine) != 0 {
		t.Fatalf("archived: %+v %v", mine, err)
	}
	if _, err := e.s.AcknowledgePolicy(e.ctx, benA, v2.ID, v2.SHA256); !errors.Is(err, ErrNotFound) {
		t.Errorf("ack of archived: %v", err)
	}
	if _, err := e.s.PublishPolicyVersion(e.ctx, e.hr, v1.PolicyID, PolicyInput{Title: "x", Body: "y", Everyone: true, BaseVersion: 2}); !errors.Is(err, ErrConflict) {
		t.Errorf("publish after archive: %v", err)
	}
	if e.scalar(`SELECT COUNT(*) FROM policy_acks`) != 1 {
		t.Error("evidence lost")
	}
}

func TestPolicyAudienceFollowsTheDirectory(t *testing.T) {
	e := newEnv(t)
	dep, err := e.s.CreateOrgUnit(e.ctx, e.hr, "departments", OrgInput{Name: "Engineering"})
	e.must(err)
	team, err := e.s.CreateOrgUnit(e.ctx, e.hr, "teams", OrgInput{Name: "Core", DepartmentID: dep.ID})
	e.must(err)
	ann, annA := e.person("Ann", "", RoleEmployee) // through her team
	ben, _ := e.person("Ben", "", RoleEmployee)    // recorded in the department
	_, catA := e.person("Cat", "", RoleEmployee)   // outside
	_, err = e.s.UpdatePerson(e.ctx, e.hr, ann.ID, PersonPatch{TeamID: &team.ID})
	e.must(err)
	_, err = e.s.UpdatePerson(e.ctx, e.hr, ben.ID, PersonPatch{DepartmentID: &dep.ID})
	e.must(err)
	zero := 0
	v, err := e.s.CreatePolicy(e.ctx, e.hr, PolicyInput{Title: "Code", Body: "Review it.", DepartmentIDs: []string{dep.ID, dep.ID}, DueDays: &zero})
	e.must(err)
	if r := e.report(v.ID); r.Required != 2 {
		t.Fatalf("required = %+v", r)
	}
	// A joiner of the team is asked, with their own due date.
	*e.clock = e.clock.AddDate(0, 0, 5)
	dee, _ := e.person("Dee", "", RoleEmployee)
	_, err = e.s.UpdatePerson(e.ctx, e.hr, dee.ID, PersonPatch{TeamID: &team.ID})
	e.must(err)
	r := e.report(v.ID)
	if r.Required != 3 || r.Overdue != 2 {
		t.Fatalf("after join = %+v", r)
	}
	late, err := e.s.OverduePolicies(e.ctx, e.hr)
	e.must(err)
	if len(late) != 2 || late[0].DueDate != "2026-03-10" {
		t.Fatalf("overdue = %+v", late)
	}
	l, err := e.s.ListPolicies(e.ctx, e.hr)
	e.must(err)
	if len(l) != 1 || l[0].Required != 3 || l[0].Acknowledged != 0 || l[0].Overdue != 2 {
		t.Fatalf("list = %+v", l)
	}
	// Someone who moves out is no longer asked; someone who leaves neither.
	none := ""
	_, err = e.s.UpdatePerson(e.ctx, e.hr, ann.ID, PersonPatch{TeamID: &none})
	e.must(err)
	for _, st := range []Status{StOffboarding, StFormer} {
		_, err = e.s.ChangeStatus(e.ctx, e.hr, ben.ID, st, "", "")
		e.must(err)
	}
	if r := e.report(v.ID); r.Required != 1 || r.People[0].PersonID != dee.ID {
		t.Fatalf("after leaving = %+v", r)
	}
	if mine, err := e.s.MyPolicies(e.ctx, annA); err != nil || len(mine) != 0 {
		t.Fatalf("moved out: %+v %v", mine, err)
	}
	if mine, err := e.s.MyPolicies(e.ctx, catA); err != nil || len(mine) != 0 {
		t.Fatalf("outside: %+v %v", mine, err)
	}
}

func TestPolicyInputIsChecked(t *testing.T) {
	e := newEnv(t)
	team, err := e.s.CreateOrgUnit(e.ctx, e.hr, "teams", OrgInput{Name: "Core"})
	e.must(err)
	big, bad := 366, -1
	for name, in := range map[string]PolicyInput{
		"no title":     {Body: "b", Everyone: true},
		"two lines":    {Title: "a\nb", Body: "b", Everyone: true},
		"no body":      {Title: "t", Everyone: true},
		"huge body":    {Title: "t", Body: strings.Repeat("a", maxPolicyBody+1), Everyone: true},
		"control":      {Title: "t", Body: "a\x00b", Everyone: true},
		"no audience":  {Title: "t", Body: "b"},
		"both":         {Title: "t", Body: "b", Everyone: true, TeamIDs: []string{team.ID}},
		"unknown team": {Title: "t", Body: "b", TeamIDs: []string{"team_nope"}},
		"due too far":  {Title: "t", Body: "b", Everyone: true, DueDays: &big},
		"due negative": {Title: "t", Body: "b", Everyone: true, DueDays: &bad},
	} {
		var inv *InvalidError
		if _, err := e.s.CreatePolicy(e.ctx, e.hr, in); !errors.As(err, &inv) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := e.scalar(`SELECT COUNT(*) FROM policies`) + e.scalar(`SELECT COUNT(*) FROM policy_versions`); n != 0 {
		t.Fatalf("%d rows left by refused input", n)
	}
}

func TestPolicyEvidenceIsImmutable(t *testing.T) {
	e := newEnv(t)
	_, annA := e.person("Ann", "", RoleEmployee)
	team, err := e.s.CreateOrgUnit(e.ctx, e.hr, "teams", OrgInput{Name: "Core"})
	e.must(err)
	_, err = e.s.CreatePolicy(e.ctx, e.hr, PolicyInput{Title: "Team", Body: "b", TeamIDs: []string{team.ID}})
	e.must(err)
	v := e.publish("Handbook", "One.")
	_, err = e.s.AcknowledgePolicy(e.ctx, annA, v.ID, v.SHA256)
	e.must(err)
	for _, q := range []string{
		`UPDATE policy_acks SET acked_at = 1`,
		`UPDATE policy_acks SET sha256 = 'x'`,
		`UPDATE policy_acks SET person_id = person_id`,
		`DELETE FROM policy_acks`,
		`INSERT OR REPLACE INTO policy_acks (id, version_id, person_id, sha256, due_on, acked_at) SELECT 'pack_new', version_id, person_id, 'x', due_on, 1 FROM policy_acks`,
		`UPDATE policy_versions SET body = 'Two.'`,
		`UPDATE policy_versions SET sha256 = 'x'`,
		`UPDATE policy_versions SET published_by = 'somebody else'`,
		`DELETE FROM policy_versions`,
		`INSERT OR REPLACE INTO policy_versions (id, policy_id, version, title, body, sha256, everyone, due_days, published_by, published_at) SELECT id, policy_id, version, title, 'Two.', sha256, everyone, due_days, published_by, published_at FROM policy_versions`,
		`UPDATE policy_audiences SET unit_id = 'x'`,
		`DELETE FROM policy_audiences`,
	} {
		if _, err := e.s.db.Exec(q); err == nil {
			t.Errorf("allowed: %s", q)
		}
	}
	r := e.report(v.ID)
	if !r.ContentIntact || r.People[0].SHA256 != v.SHA256 || r.People[0].AcknowledgedAt != "2026-03-10T09:00:00Z" {
		t.Fatalf("report = %+v", r)
	}
	// An edit that gets past the database (an administrator dropping the trigger) shows.
	for _, q := range []string{`DROP TRIGGER policy_versions_no_update`, `UPDATE policy_versions SET body = 'Two.'`} {
		_, err := e.s.db.Exec(q)
		e.must(err)
	}
	if r := e.report(v.ID); r.ContentIntact {
		t.Fatal("altered text not noticed")
	}
}

func TestPolicyReminders(t *testing.T) {
	e := newEnv(t)
	ann, annA := e.account("Ann")
	_, benA := e.account("Ben")
	e.person("Noaccount", "", RoleEmployee) // asked, but has no account to tell
	v := e.publish("Handbook", "One.")
	req := e.events(EventPolicyAckRequested)
	if len(req) != 2 || req[0].Data["account"] != "user:ann" || req[0].Data["person_id"] != ann.ID || req[0].Data["version_id"] != v.ID || len(req[0].Data) != 4 {
		t.Fatalf("requested = %+v", req)
	}
	_, err := e.s.AcknowledgePolicy(e.ctx, annA, v.ID, v.SHA256)
	e.must(err)
	for _, want := range []int{0, 1, 0} { // not yet late, late (Ben and the person without account), told once
		n, err := e.s.SweepPolicies(e.ctx)
		e.must(err)
		if (want == 0) != (n == 0) {
			t.Fatalf("sweep = %d, want %d", n, want)
		}
		*e.clock = e.clock.AddDate(0, 0, 15)
	}
	late := e.events(EventPolicyAckOverdue)
	if len(late) != 1 || late[0].Data["account"] != benA.Subject {
		t.Fatalf("overdue = %+v", late)
	}
	if got := len(e.events(EventPolicyAckRequested)); got != 2 {
		t.Fatalf("asked again without a new version: %d", got)
	}
	e.next(v, "Two.")
	if got := len(e.events(EventPolicyAckRequested)); got != 4 {
		t.Fatalf("new version: %d notices", got)
	}
}

func TestPolicyErasureAndRetention(t *testing.T) {
	e := newEnv(t)
	ann, annA := e.account("Ann")
	_, benA := e.account("Ben")
	hana, hanaA := e.person("Hana", "", RoleEmployee, RoleHR)
	v, err := e.s.CreatePolicy(e.ctx, hanaA, PolicyInput{Title: "Handbook", Body: "One.", Everyone: true})
	e.must(err)
	for _, a := range []Actor{annA, benA} {
		_, err = e.s.AcknowledgePolicy(e.ctx, a, v.ID, v.SHA256)
		e.must(err)
	}
	leave := func(id string) {
		for _, st := range []Status{StOffboarding, StFormer} {
			_, err := e.s.ChangeStatus(e.ctx, e.hr, id, st, "", "")
			e.must(err)
		}
	}
	// A legal hold keeps the evidence.
	leave(ann.ID)
	e.must(e.s.SetLegalHold(e.ctx, e.hr, ann.ID, true, "dispute"))
	if _, err := e.s.RequestErasure(e.ctx, e.hr, ann.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("erasure under hold: %v", err)
	}
	*e.clock = e.clock.AddDate(8, 0, 0)
	_, err = e.s.RunRetention(e.ctx)
	e.must(err)
	mine := func() int { return e.scalar(`SELECT COUNT(*) FROM policy_acks WHERE person_id = ?`, ann.ID) }
	if mine() != 1 {
		t.Fatal("held evidence was purged")
	}
	e.must(e.s.SetLegalHold(e.ctx, e.hr, ann.ID, false, ""))
	er, err := e.s.RequestErasure(e.ctx, e.hr, ann.ID)
	e.must(err)
	if !slices.Contains(er.Classes, ClassPolicyAcks) {
		t.Fatalf("classes = %v", er.Classes)
	}
	if mine() != 0 || e.scalar(`SELECT COUNT(*) FROM policy_assignments WHERE person_id = ?`, ann.ID) != 0 {
		t.Fatal("not erased")
	}
	if n := e.scalar(`SELECT COUNT(*) FROM outbox WHERE instr(payload, 'user:ann') > 0`); n != 0 {
		t.Fatalf("%d queued notices still name the account", n)
	}
	if n := e.scalar(`SELECT COUNT(*) FROM erasures WHERE subject = ? AND class = ?`, ann.ID, ClassPolicyAcks); n != 1 {
		t.Fatal("no tombstone for the restore ledger")
	}
	// Others' evidence and the documents stay, and the guard is closed again.
	if e.scalar(`SELECT COUNT(*) FROM policy_acks`) != 1 || e.scalar(`SELECT COUNT(*) FROM policy_versions`) != 1 || e.scalar(`SELECT open FROM ack_guard`) != 0 {
		t.Fatal("erasure went too far or left the guard open")
	}
	if _, err := e.s.db.Exec(`DELETE FROM policy_acks`); err == nil {
		t.Fatal("evidence deletable after an erasure")
	}
	// The replay after a restore is idempotent.
	e.must(e.s.PurgeSubject(e.ctx, ann.ID, ClassPolicyAcks))
	e.must(e.s.PurgeSubject(e.ctx, ann.ID, ClassPolicyAcks))

	// The publisher's id goes with their directory record; the version is otherwise untouched.
	leave(hana.ID)
	_, err = e.s.RequestErasure(e.ctx, e.hr, hana.ID)
	e.must(err)
	if e.scalar(`SELECT COUNT(*) FROM policy_versions WHERE published_by = 'erased'`) != 1 || e.scalar(`SELECT COUNT(*) FROM policies WHERE created_by = 'erased'`) != 1 {
		t.Fatal("publisher not erased")
	}

	// Retention counts from the day the person left.
	ben := benA.PersonID
	leave(ben)
	_, err = e.s.RunRetention(e.ctx)
	e.must(err)
	if e.scalar(`SELECT COUNT(*) FROM policy_acks WHERE person_id = ?`, ben) != 1 {
		t.Fatal("purged before the period")
	}
	*e.clock = e.clock.AddDate(7, 0, 5)
	rep, err := e.s.RunRetention(e.ctx)
	e.must(err)
	if rep.Purged[ClassPolicyAcks] == 0 || e.scalar(`SELECT COUNT(*) FROM policy_acks`) != 0 {
		t.Fatalf("retention = %+v", rep)
	}
}

func TestPolicyPages(t *testing.T) {
	u := newUIEnv(t)
	_, annA := u.person("Ann", "", RoleEmployee)
	_, hrA := u.person("Hana", "", RoleEmployee, RoleHR)
	hr := u.login(t, hrA)
	body := "<script>alert(1)</script>\r\n" + strings.Repeat("A long sentence of the handbook.\r\n", 1500) // beyond the usual 64 KiB form limit
	hr.get("/policies/manage")
	w := hr.post("/policies/manage", url.Values{"title": {"Handbook"}, "body": {body + strings.Repeat("%", 9000)}, "everyone": {"yes"}, "due_days": {"7"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("publish = %d %s", w.Code, w.Body.String())
	}
	l, err := u.s.ListPolicies(u.ctx, u.hr)
	u.must(err)
	vid, pid := l[0].VersionID, l[0].PolicyID

	ann := u.login(t, annA)
	mustHave(t, ann.get("/"), "Policies to acknowledge", "/policies/versions/"+vid)
	page := ann.get("/policies/versions/" + vid)
	mustHave(t, page, "&lt;script&gt;", "Acknowledge", `name="sha256"`)
	mustNot(t, page, "<script", "/report")
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("CSP = %q", csp)
	}
	for _, path := range []string{"/policies/manage", "/policies/manage/" + pid, "/policies/overdue", "/policies/versions/" + vid + "/report"} {
		if w := ann.get(path); w.Code != http.StatusForbidden {
			t.Errorf("GET %s as employee = %d", path, w.Code)
		}
	}
	for _, path := range []string{"/policies/manage", "/policies/manage/" + pid, "/policies/manage/" + pid + "/archive"} {
		if w := ann.post(path, url.Values{"title": {"x"}, "body": {"y"}, "everyone": {"yes"}, "base_version": {"1"}}); w.Code != http.StatusForbidden {
			t.Errorf("POST %s as employee = %d", path, w.Code)
		}
	}
	v, err := u.s.GetPolicyVersion(u.ctx, annA, vid)
	u.must(err)
	ack := "/policies/versions/" + vid + "/acknowledge"
	if w := ann.post(ack, url.Values{"sha256": {v.SHA256}}); w.Code != http.StatusBadRequest {
		t.Fatalf("without the tick = %d", w.Code)
	}
	if w := ann.do("POST", ack, url.Values{"sha256": {v.SHA256}, "confirm": {"yes"}}); w.Code != http.StatusForbidden {
		t.Fatalf("without csrf = %d", w.Code)
	}
	if w := ann.post(ack, url.Values{"sha256": {v.SHA256}, "confirm": {"yes"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("ack = %d %s", w.Code, w.Body.String())
	}
	mustHave(t, ann.get("/policies"), "Nothing is waiting for you.", "Handbook")
	mustHave(t, hr.get("/policies/versions/"+vid+"/report"), "1 of 2", "Ann Example", v.SHA256, "matches the hash")
	// The form of the next version carries the current text, so publishing it unchanged keeps the hash.
	mustHave(t, hr.get("/policies/manage/"+pid), `name="base_version" value="1"`, "&lt;script&gt;")
	if w := hr.post("/policies/manage/"+pid, url.Values{"title": {"Handbook"}, "body": {"Two."}, "everyone": {"yes"}, "base_version": {"1"}, "due_days": {"7"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("v2 = %d %s", w.Code, w.Body.String())
	}
	if w := hr.post("/policies/manage/"+pid+"/archive", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("archive = %d", w.Code)
	}
}

func TestPolicyAPI(t *testing.T) {
	u := newUIEnv(t)
	_, annA := u.person("Ann", "", RoleEmployee)
	st := &StaticTokens{}
	st.Add("hr-token-0123456789abcdefghij", Principal{Subject: "svc", Roles: []string{RoleHR, RoleAdmin}})
	st.Add("ann-token-0123456789abcdefghij", Principal{Subject: annA.Subject, Roles: annA.Roles})
	api := &API{Svc: u.s, Auth: st, Log: u.ui.Log}
	h := api.Handler()
	call := func(token, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token+"-token-0123456789abcdefghij")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	long := strings.Repeat(`line\n`, 11000) // the JSON is beyond the usual 64 KiB
	in := `{"title":"Handbook","body":"` + long + `","everyone":true}`
	if w := call("ann", "POST", "/v1/policies", in); w.Code != http.StatusForbidden {
		t.Fatalf("employee create = %d", w.Code)
	}
	if w := call("hr", "POST", "/v1/policies", in); w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
	l, err := u.s.ListPolicies(u.ctx, u.hr)
	u.must(err)
	vid := l[0].VersionID
	v, err := u.s.GetPolicyVersion(u.ctx, u.hr, vid)
	u.must(err)
	mustHave(t, call("ann", "GET", "/v1/policies/mine", ""), vid, `"pending"`)
	if w := call("ann", "GET", "/v1/policy-versions/"+vid+"/report", ""); w.Code != http.StatusForbidden {
		t.Fatalf("employee report = %d", w.Code)
	}
	mustHave(t, call("ann", "POST", "/v1/policy-versions/"+vid+"/acknowledge", `{"sha256":"`+v.SHA256+`"}`), v.SHA256)
	mustHave(t, call("hr", "GET", "/v1/policy-versions/"+vid+"/report", ""), `"acknowledged":1`, `"content_intact":true`)
	if w := call("hr", "GET", "/v1/policies/overdue", ""); w.Code != http.StatusOK {
		t.Fatalf("overdue = %d", w.Code)
	}
}
