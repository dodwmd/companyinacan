package people

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

// Equipment register (specs/083-assets). All names, ids and values are fake.

func (e *env) item(category, name, tag string) *Asset {
	e.t.Helper()
	x, err := e.s.CreateAsset(e.ctx, e.hr, AssetInput{Category: category, Name: name, Tag: tag})
	e.must(err)
	return x
}

func TestAssetAuthorisation(t *testing.T) {
	e := newEnv(t)
	boss, bossA := e.person("Boss", "", RoleEmployee, RoleManager)
	ann, annA := e.person("Ann", boss.ID, RoleEmployee)
	_, benA := e.person("Ben", boss.ID, RoleEmployee)
	_, hanaA := e.person("Hana", "", RoleEmployee, RoleHR)
	_, adaA := e.person("Ada", "", RoleEmployee, RoleAdmin)
	x := e.item("laptop", "Example laptop", "IT-1")
	got, err := e.s.AssignAsset(e.ctx, hanaA, x.ID, ann.ID, "")
	e.must(err)

	// Managing: hr, admin and nobody else. A manager of the holder is nobody.
	onLeaveHR, offHR := hanaA, hanaA
	onLeaveHR.Status, offHR.Status = StLeave, StOffboarding
	for name, who := range map[string]Actor{
		"holder": annA, "peer": benA, "manager": bossA, "nobody": {}, "hr on leave": onLeaveHR, "hr serving notice": offHR,
		"restricted hr without people.write": {Subject: "t", Roles: []string{RoleHR}, Restricted: true, Perms: []string{"people.read"}},
	} {
		if e.s.CanManageAssets(who) {
			t.Errorf("%s may manage", name)
		}
		if _, err := e.s.CreateAsset(e.ctx, who, AssetInput{Category: "phone", Name: "x"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s create = %v", name, err)
		}
		if _, _, err := e.s.ListAssets(e.ctx, who, 0, 0); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s list = %v", name, err)
		}
		if _, err := e.s.AssetLeavers(e.ctx, who); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s leavers = %v", name, err)
		}
		// a single item does not exist for them, whether or not it does
		for _, err := range []error{
			second(e.s.GetAsset(e.ctx, who, x.ID)),
			second(e.s.AssignAsset(e.ctx, who, x.ID, ann.ID, "")),
			second(e.s.ReturnAsset(e.ctx, who, x.ID, got.AssignmentID, "")),
			second(e.s.RetireAsset(e.ctx, who, x.ID, got.AssignmentID, "")),
		} {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: single item = %v, want not found", name, err)
			}
		}
	}
	if e.aud.find("return", "asset:"+x.ID, "denied") == nil {
		t.Error("a refused return is not audited")
	}
	for name, who := range map[string]Actor{"hr": hanaA, "admin": adaA, "service account": e.hr} {
		if _, err := e.s.GetAsset(e.ctx, who, x.ID); err != nil {
			t.Errorf("%s get = %v", name, err)
		}
	}

	// A person's items: themself, hr and admin; not the manager, not a colleague.
	mine, err := e.s.AssetsOfPerson(e.ctx, annA, ann.ID)
	e.must(err)
	if len(mine.Held) != 1 || mine.Held[0].Name != "Example laptop" {
		t.Fatalf("own items = %+v", mine)
	}
	if _, err := e.s.AssetsOfPerson(e.ctx, hanaA, ann.ID); err != nil {
		t.Errorf("hr = %v", err)
	}
	for name, who := range map[string]Actor{"peer": benA, "manager": bossA} {
		if _, err := e.s.AssetsOfPerson(e.ctx, who, ann.ID); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	// A former person has no access at all, not even to their own items.
	gone := annA
	gone.Status = StFormer
	if _, err := e.s.AssetsOfPerson(e.ctx, gone, ann.ID); err == nil {
		t.Error("a former person read their items")
	}
}

func second[T any](_ T, err error) error { return err }

func TestAssetAssignmentHistory(t *testing.T) {
	e := newEnv(t)
	ann, annA := e.person("Ann", "", RoleEmployee)
	ben, _ := e.person("Ben", "", RoleEmployee)
	x := e.item("laptop", "Example laptop", "IT-1")
	if _, err := e.s.CreateAsset(e.ctx, e.hr, AssetInput{Category: "laptop", Name: "other", Tag: "IT-1"}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate tag = %v", err)
	}
	e.item("licence", "seat", "") // empty tags do not collide
	e.item("licence", "seat", "")
	for _, in := range []AssetInput{{Category: "car", Name: "x"}, {Category: "phone"}, {Category: "phone", Name: "a\nb"}} {
		var inv *InvalidError
		if _, err := e.s.CreateAsset(e.ctx, e.hr, in); !errors.As(err, &inv) {
			t.Errorf("%+v = %v, want invalid", in, err)
		}
	}

	first, err := e.s.AssignAsset(e.ctx, e.hr, x.ID, ann.ID, "2026-03-01")
	e.must(err)
	if _, err := e.s.AssignAsset(e.ctx, e.hr, x.ID, ben.ID, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("assigned twice = %v", err)
	}
	var inv *InvalidError
	for name, date := range map[string]string{"future": "2026-03-11", "before the assignment": "2026-02-28", "not a date": "soon"} {
		if _, err := e.s.ReturnAsset(e.ctx, e.hr, x.ID, first.AssignmentID, date); !errors.As(err, &inv) {
			t.Errorf("return dated %s = %v", name, err)
		}
	}
	_, err = e.s.ReturnAsset(e.ctx, e.hr, x.ID, first.AssignmentID, "2026-03-05")
	e.must(err)
	if _, err := e.s.AssignAsset(e.ctx, e.hr, x.ID, ben.ID, "2026-03-04"); !errors.As(err, &inv) {
		t.Errorf("overlapping assignment = %v", err)
	}
	second2, err := e.s.AssignAsset(e.ctx, e.hr, x.ID, ben.ID, "")
	e.must(err)
	// A stale page naming the first assignment cannot end the second.
	if _, err := e.s.ReturnAsset(e.ctx, e.hr, x.ID, first.AssignmentID, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("stale return = %v", err)
	}
	if _, err := e.s.RetireAsset(e.ctx, e.hr, x.ID, "", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("retiring a held item = %v", err)
	}
	if _, err := e.s.RetireAsset(e.ctx, e.hr, x.ID, first.AssignmentID, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("retiring with a stale assignment = %v", err)
	}
	_, err = e.s.RetireAsset(e.ctx, e.hr, x.ID, second2.AssignmentID, "")
	e.must(err)
	for _, err := range []error{second(e.s.AssignAsset(e.ctx, e.hr, x.ID, ann.ID, "")), second(e.s.RetireAsset(e.ctx, e.hr, x.ID, "", ""))} {
		if !errors.Is(err, ErrConflict) {
			t.Errorf("a retired item = %v", err)
		}
	}

	full, err := e.s.GetAsset(e.ctx, e.hr, x.ID)
	e.must(err)
	h := full.History
	if full.State != AssetRetired || full.HolderID != "" || len(h) != 2 ||
		h[0].PersonID != ann.ID || h[0].ReturnedOn != "2026-03-05" || h[0].Outcome != OutcomeReturned ||
		h[1].PersonID != ben.ID || h[1].ReturnedOn != "2026-03-10" || h[1].Outcome != OutcomeNotReturned {
		t.Fatalf("item = %+v", full)
	}
	// A closed row cannot be rewritten, even by code with the database.
	if _, err := e.s.db.Exec(`UPDATE asset_assignments SET returned_on = '2026-03-09' WHERE id = ?`, first.AssignmentID); err == nil {
		t.Error("a closed assignment was changed")
	}
	mine, err := e.s.AssetsOfPerson(e.ctx, annA, ann.ID)
	e.must(err)
	if len(mine.Held) != 0 || len(mine.Past) != 1 || mine.Past[0].Outcome != OutcomeReturned {
		t.Errorf("ann = %+v", mine)
	}
	for _, action := range []string{"create", "assign", "return", "retire"} {
		if e.aud.find(action, "asset:"+x.ID, "ok") == nil {
			t.Errorf("%s is not audited", action)
		}
	}

	// Who an item may go to.
	cand, err := e.s.CreatePerson(e.ctx, e.hr, PersonInput{Kind: "employee", Status: StCandidate, GivenName: "Cand", FamilyName: "Example"})
	e.must(err)
	y := e.item("phone", "Example phone", "")
	if _, err := e.s.AssignAsset(e.ctx, e.hr, y.ID, cand.ID, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("to a candidate = %v", err)
	}
	_, err = e.s.ChangeStatus(e.ctx, e.hr, ben.ID, StOffboarding, "", "")
	e.must(err)
	_, err = e.s.ChangeStatus(e.ctx, e.hr, ben.ID, StFormer, "", "")
	e.must(err)
	if _, err := e.s.AssignAsset(e.ctx, e.hr, y.ID, ben.ID, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("to a former person = %v", err)
	}
	if _, err := e.s.AssignAsset(e.ctx, e.hr, y.ID, "pers_000000000000000000000000", ""); !errors.As(err, &inv) {
		t.Errorf("to nobody = %v", err)
	}

	page, next, err := e.s.ListAssets(e.ctx, e.hr, 0, 3)
	e.must(err)
	rest, end, err := e.s.ListAssets(e.ctx, e.hr, next, 3)
	e.must(err)
	if len(page) != 3 || next == 0 || len(rest) != 1 || end != 0 || rest[0].ID != y.ID {
		t.Errorf("paging: %d then %d (%d, %d)", len(page), len(rest), next, end)
	}
}

func TestAssetLeaverView(t *testing.T) {
	e := newEnv(t)
	boss, bossA := e.person("Boss", "", RoleEmployee, RoleManager)
	ann, annA := e.person("Ann", boss.ID, RoleEmployee)
	ben, _ := e.person("Ben", boss.ID, RoleEmployee)
	cy, _ := e.person("Cy", boss.ID, RoleEmployee)
	laptop, phone := e.item("laptop", "Example laptop", ""), e.item("phone", "Example phone", "")
	lr, err := e.s.AssignAsset(e.ctx, e.hr, laptop.ID, ann.ID, "")
	e.must(err)
	_, err = e.s.AssignAsset(e.ctx, e.hr, phone.ID, ben.ID, "")
	e.must(err)

	rep, err := e.s.AssetLeavers(e.ctx, e.hr)
	e.must(err)
	if len(rep.Leavers) != 0 {
		t.Fatalf("nobody is leaving: %+v", rep.Leavers)
	}
	// Ann is offboarding and holds the laptop; Cy is offboarding and holds nothing; Ben has left with
	// the phone.
	for _, p := range []*Person{ann, cy, ben} {
		_, err = e.s.ChangeStatus(e.ctx, e.hr, p.ID, StOffboarding, "", "")
		e.must(err)
	}
	_, err = e.s.ChangeStatus(e.ctx, e.hr, ben.ID, StFormer, "", "")
	e.must(err)
	rep, err = e.s.AssetLeavers(e.ctx, e.hr)
	e.must(err)
	byID := map[string]Leaver{}
	for _, l := range rep.Leavers {
		byID[l.PersonID] = l
	}
	a, b, c := byID[ann.ID], byID[ben.ID], byID[cy.ID]
	if len(rep.Leavers) != 3 || rep.Leavers[0].PersonID != ben.ID {
		t.Fatalf("leavers = %+v", rep.Leavers)
	}
	if a.Status != StOffboarding || len(a.Held) != 1 || a.Held[0].AssetID != laptop.ID || len(a.Tasks) != len(defaultOffboarding.Items) {
		t.Errorf("ann = %+v", a)
	}
	if b.Status != StFormer || b.EndDate == "" || len(b.Held) != 1 || b.Held[0].AssetID != phone.ID || len(b.Tasks) == 0 {
		t.Errorf("ben = %+v", b)
	}
	if len(c.Held) != 0 || len(c.Tasks) == 0 {
		t.Errorf("cy = %+v", c)
	}
	// Leaving changes no assignment, and neither does ticking the equipment task.
	var task string
	for _, tk := range a.Tasks {
		if strings.HasPrefix(tk.Title, "Collect equipment") {
			task = tk.ID
		}
	}
	_, err = e.s.CompleteTask(e.ctx, e.hr, task)
	e.must(err)
	mine, err := e.s.AssetsOfPerson(e.ctx, annA, ann.ID)
	e.must(err)
	if len(mine.Held) != 1 {
		t.Errorf("a person serving notice sees what they hold: %+v", mine)
	}
	// The manager sees the checklist but not the equipment.
	if _, err := e.s.AssetLeavers(e.ctx, bossA); !errors.Is(err, ErrForbidden) {
		t.Errorf("manager = %v", err)
	}
	// A replacement during notice is allowed; once the former person's item is back they drop off.
	_, err = e.s.ReturnAsset(e.ctx, e.hr, laptop.ID, lr.AssignmentID, "")
	e.must(err)
	_, err = e.s.AssignAsset(e.ctx, e.hr, laptop.ID, cy.ID, "")
	e.must(err)
	_, err = e.s.ReturnAsset(e.ctx, e.hr, phone.ID, b.Held[0].AssignmentID, "")
	e.must(err)
	rep, err = e.s.AssetLeavers(e.ctx, e.hr)
	e.must(err)
	if len(rep.Leavers) != 2 {
		t.Errorf("after the return = %+v", rep.Leavers)
	}
}

func TestAssetErasureAndRetention(t *testing.T) {
	e := newEnv(t)
	hana, hanaA := e.person("Hana", "", RoleEmployee, RoleHR)
	ann, _ := e.person("Ann", "", RoleEmployee)
	kept, lost := e.item("laptop", "Example laptop", ""), e.item("phone", "Example phone", "")
	k, err := e.s.AssignAsset(e.ctx, hanaA, kept.ID, ann.ID, "")
	e.must(err)
	_, err = e.s.ReturnAsset(e.ctx, hanaA, kept.ID, k.AssignmentID, "")
	e.must(err)
	l, err := e.s.AssignAsset(e.ctx, hanaA, lost.ID, ann.ID, "")
	e.must(err)
	leave := func(id string) {
		_, err := e.s.ChangeStatus(e.ctx, e.hr, id, StOffboarding, "", "")
		e.must(err)
		_, err = e.s.ChangeStatus(e.ctx, e.hr, id, StFormer, "", "")
		e.must(err)
	}
	leave(ann.ID)
	res, err := e.s.RequestErasure(e.ctx, e.hr, ann.ID)
	e.must(err)
	if !strings.Contains(strings.Join(res.Classes, " "), ClassAssets) {
		t.Fatalf("classes = %v", res.Classes)
	}
	count := func(q string, args ...any) int {
		var n int
		e.must(e.s.db.QueryRow(q, args...).Scan(&n))
		return n
	}
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE person_id = ?`, ann.ID); n != 0 {
		t.Errorf("%d assignments still name the erased person", n)
	}
	if n := count(`SELECT COUNT(*) FROM erasures WHERE subject = ? AND class = ?`, ann.ID, ClassAssets); n != 1 {
		t.Errorf("tombstones = %d", n)
	}
	// The history stays, and the item never returned is still out, to nobody named.
	x, err := e.s.GetAsset(e.ctx, e.hr, lost.ID)
	e.must(err)
	if x.State != AssetAssigned || x.HolderID != "" || len(x.History) != 1 || x.History[0].PersonID != "" {
		t.Errorf("item = %+v", x)
	}
	rep, err := e.s.AssetLeavers(e.ctx, e.hr)
	e.must(err)
	if len(rep.Leavers) != 0 || len(rep.Unlinked) != 1 || rep.Unlinked[0].ID != lost.ID {
		t.Errorf("report = %+v", rep)
	}
	_, err = e.s.ReturnAsset(e.ctx, hanaA, lost.ID, l.AssignmentID, "")
	e.must(err)

	// Whoever recorded things is anonymised when they are erased; replaying the purge is harmless.
	leave(hana.ID)
	_, err = e.s.RequestErasure(e.ctx, e.hr, hana.ID)
	e.must(err)
	e.must(e.s.PurgeSubject(e.ctx, hana.ID, ClassAssets))
	e.must(e.s.PurgeSubject(e.ctx, hana.ID, ClassBasic))
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE assigned_by = ? OR returned_by = ?`, hana.ID, hana.ID); n != 0 {
		t.Errorf("%d rows still name who recorded them", n)
	}
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE assigned_by = 'erased'`); n != 2 {
		t.Errorf("anonymised rows = %d", n)
	}

	// Retention unlinks after the period, and not under a legal hold.
	held, _ := e.person("Held", "", RoleEmployee)
	old, _ := e.person("Old", "", RoleEmployee)
	a, b := e.item("monitor", "m1", ""), e.item("monitor", "m2", "")
	for asset, who := range map[string]string{a.ID: held.ID, b.ID: old.ID} {
		_, err = e.s.AssignAsset(e.ctx, e.hr, asset, who, "")
		e.must(err)
		leave(who)
	}
	e.must(e.s.SetLegalHold(e.ctx, e.hr, held.ID, true, "dispute"))
	_, err = e.s.RunRetention(e.ctx)
	e.must(err)
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE person_id = ?`, old.ID); n != 1 {
		t.Errorf("purged before the period: %d", n)
	}
	*e.clock = e.clock.AddDate(2, 0, 1)
	_, err = e.s.RunRetention(e.ctx)
	e.must(err)
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE person_id = ?`, old.ID); n != 0 {
		t.Errorf("not purged after the period: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM asset_assignments WHERE person_id = ?`, held.ID); n != 1 {
		t.Errorf("legal hold ignored: %d", n)
	}
}

func TestAssetAPI(t *testing.T) {
	e := newAPIEnv(t)
	ann, annA := e.person("Ann", "", RoleEmployee)
	hr, emp := e.token("hr", e.hr), e.token("ann", annA)
	code, body, raw := e.do(hr, "POST", "/v1/assets", map[string]any{"category": "laptop", "name": "Example laptop"})
	if code != 201 {
		t.Fatalf("create = %d %s", code, raw)
	}
	id, _ := body["id"].(string)
	code, body, raw = e.do(hr, "POST", "/v1/assets/"+id+"/assign", map[string]any{"person_id": ann.ID})
	if code != 200 {
		t.Fatalf("assign = %d %s", code, raw)
	}
	asg, _ := body["assignment_id"].(string)
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{emp, "GET", "/v1/assets", 403}, {emp, "GET", "/v1/assets/leavers", 403}, {emp, "GET", "/v1/assets/" + id, 404},
		{emp, "GET", "/v1/people/" + ann.ID + "/assets", 200}, {hr, "GET", "/v1/assets/leavers", 200},
		{hr, "GET", "/v1/assets/" + id, 200}, {hr, "GET", "/v1/assets", 200},
	} {
		if code, _, raw := e.do(c.tok, c.method, c.path, nil); code != c.want {
			t.Errorf("%s %s = %d, want %d: %s", c.method, c.path, code, c.want, raw)
		}
	}
	if code, _, raw := e.do(emp, "POST", "/v1/assets/"+id+"/return", map[string]any{"assignment_id": asg}); code != 404 {
		t.Errorf("employee return = %d %s", code, raw)
	}
	if code, _, raw := e.do(hr, "POST", "/v1/assets/"+id+"/return", map[string]any{"assignment_id": asg}); code != 200 {
		t.Errorf("return = %d %s", code, raw)
	}
	if code, _, raw := e.do(hr, "POST", "/v1/assets/"+id+"/retire", map[string]any{}); code != 200 {
		t.Errorf("retire = %d %s", code, raw)
	}
}

func TestUIAssets(t *testing.T) {
	u := newUIEnv(t)
	ann, annA := u.person("Ann", "", RoleEmployee)
	_, benA := u.person("Ben", "", RoleEmployee)
	_, hanaA := u.person("Hana", "", RoleEmployee, RoleHR)
	hc, ac, bc := u.login(t, hanaA), u.login(t, annA), u.login(t, benA)

	w := hc.post("/assets", url.Values{"category": {"laptop"}, "name": {"Example <laptop>"}, "tag": {"IT-9"}})
	loc := w.Header().Get("Location")
	if w.Code != 303 || !strings.HasPrefix(loc, "/assets/ast_") {
		t.Fatalf("create = %d %q", w.Code, loc)
	}
	path, _, _ := strings.Cut(loc, "?")
	if w := hc.post(path+"/assign", url.Values{"person_id": {ann.ID}}); w.Code != 303 {
		t.Fatalf("assign = %d %s", w.Code, w.Body)
	}
	mustHave(t, ac.get("/assets"), "Example &lt;laptop&gt;", "IT-9")
	mustNot(t, ac.get("/assets"), "Register", `action="/assets"`)
	mustNot(t, bc.get("/assets"), "IT-9")
	for _, c := range []*client{ac, bc} {
		if w := c.get(path); w.Code != 404 {
			t.Errorf("item page = %d", w.Code)
		}
		if w := c.get("/assets/leavers"); w.Code != 403 {
			t.Errorf("leavers = %d", w.Code)
		}
		if w := c.post("/assets", url.Values{"category": {"phone"}, "name": {"x"}}); w.Code != 403 {
			t.Errorf("create = %d", w.Code)
		}
		if w := c.post(path+"/retire", url.Values{}); w.Code != 404 {
			t.Errorf("retire = %d", w.Code)
		}
	}
	mustNot(t, bc.get("/people/"+ann.ID), "Equipment held")
	_, err := u.s.ChangeStatus(u.ctx, u.hr, ann.ID, StOffboarding, "", "")
	u.must(err)
	mustHave(t, hc.get("/people/"+ann.ID), "Equipment held", "IT-9", `href="/assets/leavers"`)
	mustHave(t, hc.get("/assets/leavers"), "Ann Example", "IT-9", "Offboarding checklist", "Collect equipment, keys and cards")

	// Retiring an assigned item needs the confirmation.
	x, err := u.s.GetAsset(u.ctx, u.hr, strings.TrimPrefix(path, "/assets/"))
	u.must(err)
	if w := hc.post(path+"/retire", url.Values{"assignment_id": {x.AssignmentID}, "not_returned": {""}}); w.Code != 409 {
		t.Errorf("unconfirmed retire = %d", w.Code)
	}
	if w := hc.post(path+"/retire", url.Values{"assignment_id": {x.AssignmentID}, "not_returned": {"yes"}}); w.Code != 303 {
		t.Errorf("confirmed retire = %d %s", w.Code, w.Body)
	}
	mustHave(t, hc.get(path), "Not returned", "Retired on")
}
