package board

import (
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// tokenMap is a stand-in for token introspection: each token names a principal.
type tokenMap map[string]Principal

func (m tokenMap) Authenticate(r *http.Request) (*Principal, error) {
	tok, _ := bearer(r)
	p, ok := m[tok]
	if !ok {
		return nil, ErrUnauthenticated
	}
	return &p, nil
}

type uiEnv struct {
	*env
	toks tokenMap
	ui   *UI
	h    http.Handler
}

func newUIEnv(t *testing.T, section string) *uiEnv {
	t.Helper()
	e := &uiEnv{env: newEnv(t), toks: tokenMap{}}
	e.ui = &UI{Svc: e.s, Auth: e.toks, Section: section, Now: e.s.now, Log: slog.New(slog.DiscardHandler)}
	e.h = e.ui.Handler()
	return e
}

func (e *uiEnv) login(a Actor) *client {
	e.t.Helper()
	tok := "ui-test-token-" + a.Subject
	e.toks[tok] = Principal{Subject: a.Subject, Roles: a.Roles, PersonID: a.PersonID}
	c := &client{t: e.t, h: e.h, cookies: map[string]string{}, token: tok}
	w := c.submit(c.form("/login", "/login"), http.StatusSeeOther, map[string]string{"token": tok})
	if w.Header().Get("Location") != "/" {
		e.t.Fatalf("login went to %q", w.Header().Get("Location"))
	}
	return c
}

// The secretary's day: a company, its address, identifiers, a document, a director in the register
// attested by an officer, and a filing deadline marked done.
func TestUIEntityDayToDay(t *testing.T) {
	e := newUIEnv(t, ModuleEntity)
	sec, off := e.login(e.sec), e.login(e.off)

	ent := sec.send("/entities", "/entities", map[string]string{"name": "Example Pty Ltd", "jurisdiction": "NSW", "entity_type": "company",
		"incorporated_on": "2020-07-01", "fiscal_year_end": "06-30", "registration_number": "ACN 123", "tax_id": "TAX-9"})
	if !strings.HasPrefix(ent, "/entities/lge_") {
		t.Fatalf("created %q", ent)
	}
	sec.send(ent, ent+"/contacts", map[string]string{"kind": "registered_office", "address": "1 Example Street\nSydney", "effective_from": "2026-01-01"})
	sec.send(ent, ent+"/documents", map[string]string{"title": "Constitution", "doc_ref": "files/abc"})
	sec.send(ent, ent+"/share-classes", map[string]string{"class_ref": "cls_ordinary"})
	page := sec.get(ent, 200)
	for _, want := range []string{"Example Pty Ltd", "1 Example Street\nSydney", "Constitution", "cls_ordinary"} {
		if !strings.Contains(page, want) {
			t.Errorf("entity page lacks %q", want)
		}
	}
	if strings.Contains(page, "ACN 123") {
		t.Error("identifiers are on the page before anybody asked for them")
	}
	if p := sec.get(ent+"/identifiers", 200); !strings.Contains(p, "ACN 123") || !strings.Contains(p, "TAX-9") {
		t.Error("identifiers page")
	}

	reg := ent + "/registers/directors"
	sec.send(reg, reg, map[string]string{"kind": "appointed", "party_ref": pD1, "office": "director", "effective_on": "2026-02-01", "detail_name": "Dana Director", "detail_address": "2 Side St\nTown"})
	if p := sec.get(reg, 200); !strings.Contains(p, "Dana Director") || !strings.Contains(p, "Not attested") {
		t.Errorf("register: %s", textOf(p))
	}
	if sec.offers(reg, reg+"/attest") {
		t.Error("the secretary is offered an attestation")
	}
	m := regexp.MustCompile(`<option value="(reg_[0-9a-f]{24})"`).FindStringSubmatch(off.get(reg, 200))
	if m == nil {
		t.Fatal("nothing to attest")
	}
	off.send(reg, reg+"/attest", map[string]string{"entry_id": m[1]})
	if p := off.get(reg, 200); strings.Contains(p, "Not attested") {
		t.Error("not attested")
	}
	if off.offers(reg, reg) {
		t.Error("an officer is offered a new entry")
	}

	// an obligation that is overdue, marked done by the officer
	sec.send(ent+"/filings", ent+"/obligations", map[string]string{"name": "Annual statement", "authority": "Registrar", "first_due_on": "2026-03-01", "recurrence": "annual", "lead_days": "30, 7"})
	all := off.get("/filings", 200)
	link := regexp.MustCompile(`href="(` + ent + `/filings/fil_[0-9a-f]{24})"`).FindStringSubmatch(all)
	if link == nil || !strings.Contains(all, "Overdue") {
		t.Fatalf("filings: %s", textOf(all))
	}
	mark := off.form(link[1], link[1])
	off.submit(mark, http.StatusBadRequest, map[string]string{"token": "not-the-token"})
	if e.count(`SELECT COUNT(*) FROM filings WHERE status != 'pending'`) != 0 {
		t.Fatal("a refused step-up marked the filing")
	}
	off.send(link[1], link[1], map[string]string{"status": "filed", "filed_on": "2026-03-09", "doc_ref": "files/receipt-1"})
	if p := off.get(ent+"/filings", 200); !strings.Contains(p, "files/receipt-1") || !strings.Contains(p, "1 Mar 2027") {
		t.Errorf("filings of the entity: %s", textOf(p))
	}
	if off.offers(link[1], link[1]) {
		t.Error("a recorded filing can be marked again")
	}
	// the same post again (a second tab) is refused
	off.submit(mark, http.StatusConflict, map[string]string{"status": "filed"})

	// status, then dissolution, which needs the step-up
	sec.submit(sec.form(ent, ent+"/status"), http.StatusSeeOther, map[string]string{"status": "dormant"})
	dissolve := sec.form(ent, ent+"/status", "dissolved")
	v, err := dissolve.fill(map[string]string{"confirm": "yes", "token": sec.token})
	e.must(err)
	v.Del("confirm")
	if w := sec.do("POST", dissolve.action, v); w.Code != http.StatusBadRequest {
		t.Errorf("unconfirmed dissolution: %d", w.Code)
	}
	sec.submit(dissolve, http.StatusSeeOther, nil)
	if p := sec.get(ent, 200); !strings.Contains(p, "Dissolved") {
		t.Error("not dissolved")
	}
}

// A board's cycle through the pages: body and members, meeting, resolution, roll-call vote, minutes
// approved by a director who did not draft them, action item closed by its assignee.
func TestUIBoardCycle(t *testing.T) {
	e := newUIEnv(t, ModuleBoard)
	sec, d1, d2, d3 := e.login(e.sec), e.login(e.d1), e.login(e.d2), e.login(e.d3)

	body := sec.send("/bodies", "/bodies", map[string]string{"name": "Board", "kind": "board", "notice_days": "7"})
	for person, role := range map[string]string{pD1: "chair", pD2: "member", pD3: "member"} {
		sec.send(body, body+"/members", map[string]string{"person_id": person, "role": role, "start_date": "2025-01-01"})
	}
	mtg := sec.send(body, body+"/meetings", map[string]string{"title": "March meeting", "starts_on": "2026-03-10", "starts_time": "10:00", "mode": "hybrid",
		"notice_given_on": "2026-02-01", "invitees": pOf + " officer\n" + pAu})
	sec.send(mtg, mtg+"/agenda", map[string]string{"title": "Budget", "kind": "discussion"})
	for _, p := range []string{pD1, pD2, pD3} {
		sec.send(mtg, mtg+"/attendance", map[string]string{"person_id": p, "status": "present"})
	}
	sec.send(mtg, mtg+"/pack", map[string]string{"title": "Budget paper", "doc_ref": "files/budget"})
	sec.send(mtg, mtg+"/pack/issue", nil)
	if p := sec.get(mtg, 200); !strings.Contains(p, "present 3, required 2") || !strings.Contains(p, "Budget paper") {
		t.Errorf("meeting: %s", textOf(p))
	}

	res := sec.send(body, body+"/resolutions", map[string]string{"title": "Approve the budget", "text": "RESOLVED:\nthe budget is approved.", "kind": "meeting", "meeting_id": strings.TrimPrefix(mtg, "/meetings/")})
	sec.send(res, res+"/propose", nil)
	d2.send(res, res+"/conflicts", map[string]string{"treatment": "disclosed", "nature": "related\nparty"})
	sec.send(res, res+"/open-vote", nil)
	if sec.offers(res, res+"/vote") {
		t.Error("the secretary is offered a vote")
	}
	vote := d1.form(res, res+"/vote")
	if _, err := vote.fill(map[string]string{"confirm": "yes", "token": d1.token}); err == nil {
		t.Error("a vote with no choice would be sent")
	}
	for _, d := range []*client{d1, d2} {
		d.send(res, res+"/vote", map[string]string{"choice": "for"})
	}
	if d1.offers(res, res+"/vote") {
		t.Error("offered a second vote")
	}
	d1.submit(vote, http.StatusConflict, map[string]string{"choice": "against"})
	d3.send(res, res+"/vote", map[string]string{"choice": "abstain"})
	if p := d3.get(res, 200); strings.Contains(p, "<h2>Votes</h2>") {
		t.Error("votes are shown while voting is open")
	}
	sec.send(res, res+"/close", nil)
	p := d1.get(res, 200)
	for _, want := range []string{"Passed", "For 2, Against 0, Abstain 1", "<h2>Votes</h2>", "RESOLVED:\nthe budget is approved."} {
		if !strings.Contains(p, want) {
			t.Errorf("resolution lacks %q: %s", want, textOf(p))
		}
	}
	if p := sec.get(body, 200); !strings.Contains(p, ">Approve the budget</a>") {
		t.Error("the body page does not name the resolution")
	}

	sec.send(mtg, mtg+"/status", map[string]string{})
	mins := sec.send(mtg, mtg+"/minutes", map[string]string{"content": "Present: three.\nResolved."})
	approve := d2.form(mins, mins+"/approve")
	sec.send(mins, mins, map[string]string{"content": "Present: three.\nResolved. Amended."})
	d2.submit(approve, http.StatusConflict, nil) // the text changed after it was read
	if sec.offers(mins, mins+"/approve") {
		t.Error("the drafter is offered the approval")
	}
	d2.send(mins, mins+"/approve", nil)
	if p := d2.get(mins, 200); !strings.Contains(p, "Approved") || !strings.Contains(p, "Amended.") || d2.offers(mins, mins+"/approve") {
		t.Errorf("minutes: %s", textOf(p))
	}

	sec.send(mtg, mtg+"/actions", map[string]string{"text": "Send the budget", "assignee_person_id": pD3, "due_on": "2026-04-01"})
	mine := d3.get("/actions", 200)
	a := regexp.MustCompile(`action="(/actions/act_[0-9a-f]{24})"`).FindStringSubmatch(mine)
	if a == nil {
		t.Fatalf("no action item: %s", textOf(mine))
	}
	d3.submit(d3.form("/actions", a[1], "done"), http.StatusSeeOther, nil)
	if p := d3.get("/actions", 200); !strings.Contains(p, "Done") || strings.Contains(p, a[1]) {
		t.Error("not done")
	}

	sec.submit(sec.form(body, body+"/members/end"), http.StatusSeeOther, map[string]string{"end_date": "2026-03-10"})
}

// A written consent signed through the pages, and a withdrawal that needs a reason once open.
func TestUIWrittenConsentAndWithdrawal(t *testing.T) {
	e := newUIEnv(t, ModuleBoard)
	e.base()
	body := "/bodies/" + e.body.ID
	sec := e.login(e.sec)
	res := sec.send(body, body+"/resolutions", map[string]string{"title": "Open an account", "text": "RESOLVED.", "kind": "consent", "consent_deadline": "2026-04-01"})
	sec.send(res, res+"/propose", nil)
	sec.send(res, res+"/open-vote", nil)
	d1 := e.login(e.d1)
	f := d1.form(res, res+"/vote")
	if slices.ContainsFunc(f.controls, func(c *control) bool { return c.value == "abstain" }) {
		t.Error("a written consent offers abstain")
	}
	d1.send(res, res+"/vote", map[string]string{"choice": "for", "signature_ref": "sig/1"})
	d2 := e.login(e.d2)
	d2.send(res, res+"/vote", map[string]string{"choice": "against", "signature_ref": "sig/2"})
	if p := sec.get(res, 200); !strings.Contains(p, "somebody declined") {
		t.Errorf("consent: %s", textOf(p))
	}

	other := sec.send(body, body+"/resolutions", map[string]string{"title": "Another", "text": "RESOLVED.", "kind": "consent", "consent_deadline": "2026-04-01"})
	sec.send(other, other+"/amend", map[string]string{"title": "Another, amended", "text": "RESOLVED again."})
	sec.send(other, other+"/propose", nil)
	sec.send(other, other+"/open-vote", nil)
	sec.send(other, other+"/withdraw", map[string]string{"reason": "superseded"})
	if p := sec.get(other, 200); !strings.Contains(p, "Withdrawn") || !strings.Contains(p, "superseded") {
		t.Errorf("withdrawn: %s", textOf(p))
	}
}

// The secret ballot keeps the property of the API: nothing audited is written between or right
// after casts that would record their order, and no page says who chose what.
func TestUISecretBallot(t *testing.T) {
	e := newUIEnv(t, ModuleBoard)
	e.base()
	mt := e.meeting(pD1, pD2, pD3)
	body, mtg := "/bodies/"+e.body.ID, mt.ID
	sec := e.login(e.sec)
	res := sec.send(body, body+"/resolutions", map[string]string{"title": "Pick", "text": "RESOLVED.", "kind": "meeting", "meeting_id": mtg, "secret_ballot": "yes"})
	sec.send(res, res+"/propose", nil)
	sec.send(res, res+"/open-vote", nil)
	for _, a := range []Actor{e.d1, e.d2, e.d3} {
		c := e.login(a)
		f := c.form(res, res+"/vote")
		before := e.count(`SELECT COUNT(*) FROM audit_log`)
		w := c.submit(f, http.StatusOK, map[string]string{"choice": "for"}) // answered in place, no redirect
		if !strings.Contains(w.Body.String(), "secret ballot") {
			t.Error("no confirmation")
		}
		if n := e.count(`SELECT COUNT(*) FROM audit_log`) - before; n != 0 {
			t.Errorf("casting wrote %d audit rows", n)
		}
	}
	sec.send(res, res+"/close", nil)
	for _, a := range []Actor{e.sec, e.d1} {
		p := e.login(a).get(res, 200)
		if strings.Contains(p, "<h2>Votes</h2>") || !strings.Contains(p, "For 3") {
			t.Errorf("%s: %s", a.Subject, textOf(p))
		}
	}
}

func TestUIAuthorisation(t *testing.T) {
	e := newUIEnv(t, "")
	e.base()
	mt := e.meeting(pD1, pD2, pD3)
	res := e.proposed(mt, e.sec)
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "Hidden Ltd", RegNumber: "SECRET-REG"}))
	body, mp, rp, ep := "/bodies/"+e.body.ID, "/meetings/"+mt.ID, "/resolutions/"+res.ID, "/entities/"+ent.ID
	mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, "SECRET-DRAFT"))

	// nobody without a session
	anon := &client{t: t, h: e.h, cookies: map[string]string{}}
	for _, p := range []string{"/", "/bodies", body, mp, rp, "/minutes/" + mins.ID, "/entities", ep, ep + "/identifiers", "/filings", "/actions"} {
		if w := anon.do("GET", p, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Errorf("anonymous %s: %d", p, w.Code)
		}
		if w := anon.do("POST", p, url.Values{}); w.Code == http.StatusOK {
			t.Errorf("anonymous post %s: %d", p, w.Code)
		}
	}
	// service accounts are no people
	for _, a := range []Actor{e.adm, e.integ} {
		e.toks["svc-"+a.Subject] = Principal{Subject: a.Subject, Roles: a.Roles}
		c := &client{t: t, h: e.h, cookies: map[string]string{}}
		c.submit(c.form("/login", "/login"), http.StatusUnauthorized, map[string]string{"token": "svc-" + a.Subject})
	}

	// an employee sees nothing: invisible records are 404
	emp := e.login(e.emp)
	for _, p := range []string{body, mp, rp, "/minutes/" + mins.ID, ep, ep + "/identifiers", ep + "/registers/members", ep + "/filings"} {
		emp.get(p, 404)
	}
	for _, p := range []string{"/bodies", "/entities", "/filings"} {
		if page := emp.get(p, 200); strings.Contains(page, "Hidden Ltd") || strings.Contains(page, "Board of Directors") {
			t.Errorf("%s names a record the employee cannot see", p)
		}
	}
	// the observer sees the body but neither resolutions nor the draft
	obs := e.login(e.obs)
	if p := obs.get(body, 200); strings.Contains(p, res.ID) || obs.offers(body, body+"/members") {
		t.Error("observer body page")
	}
	obs.get("/minutes/"+mins.ID, 404)
	obs.get(rp, 404)
	if strings.Contains(obs.get(mp, 200), "SECRET") {
		t.Error("observer meeting page")
	}

	// A forged post with a valid session and CSRF token is still refused by the Service.
	dir := e.login(e.d2)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(dir.get("/", 200))[1]
	before := e.count(`SELECT (SELECT COUNT(*) FROM body_members) + (SELECT COUNT(*) FROM legal_entities) + (SELECT COUNT(*) FROM bodies) + (SELECT COUNT(*) FROM filing_obligations) + (SELECT COUNT(*) FROM meetings)`)
	for p, f := range map[string]url.Values{
		"/bodies":             {"name": {"Mine"}, "kind": {"board"}},
		body + "/members":     {"person_id": {pEm}, "role": {"member"}},
		body + "/meetings":    {"title": {"x"}, "starts_on": {"2026-05-01"}},
		mp + "/minutes":       {"content": {"x"}},
		mp + "/attendance":    {"person_id": {pD4}, "status": {"present"}},
		"/entities":           {"name": {"Mine"}},
		ep + "/status":        {"status": {"dormant"}},
		ep + "/contacts":      {"kind": {"postal"}, "address": {"x"}, "effective_from": {"2026-01-01"}},
		ep + "/obligations":   {"name": {"x"}, "first_due_on": {"2026-05-01"}, "recurrence": {"once"}},
		rp + "/open-vote":     {},
		rp + "/amend":         {"title": {"x"}, "text": {"y"}},
		"/minutes/" + mins.ID: {"content": {"x"}},
		rp + "/propose":       {},
		mp + "/pack/issue":    {},
		body + "/members/end": {"member_id": {"mbr_000000000000000000000000"}, "confirm": {"yes"}},
		ep + "/documents":     {"title": {"x"}, "doc_ref": {"y"}},
		ep + "/share-classes": {"class_ref": {"y"}},
		mp + "/status":        {"status": {"cancelled"}, "confirm": {"yes"}},
	} {
		f.Set("csrf", csrf)
		if w := dir.do("POST", p, f); w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
			t.Errorf("director post %s: %d %s", p, w.Code, textOf(w.Body.String()))
		}
	}
	if got := e.count(`SELECT (SELECT COUNT(*) FROM body_members) + (SELECT COUNT(*) FROM legal_entities) + (SELECT COUNT(*) FROM bodies) + (SELECT COUNT(*) FROM filing_obligations) + (SELECT COUNT(*) FROM meetings)`); got != before {
		t.Errorf("a refused post wrote something: %d records, was %d", got, before)
	}
}

// Every post of the contract needs the CSRF token and comes from the UI's own pages.
func TestUIEveryPostNeedsCSRF(t *testing.T) {
	e := newUIEnv(t, "")
	sec := e.login(e.sec)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(sec.get("/", 200))[1]
	n := 0
	for _, r := range UIRoutes("") {
		method, path, _ := strings.Cut(r, " ")
		if method != http.MethodPost || strings.HasPrefix(path, "/login") {
			continue
		}
		n++
		path = strings.NewReplacer("{id}", "x", "{sub}", "y", "{register}", "members").Replace(path)
		for name, f := range map[string]url.Values{"no token": {}, "wrong token": {"csrf": {"nope"}}} {
			if w := sec.do("POST", path, f); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "not sent from this site") {
				t.Errorf("%s with %s: %d", path, name, w.Code)
			}
		}
		if w := sec.do("POST", path, url.Values{"csrf": {csrf}}, "Sec-Fetch-Site", "cross-site"); w.Code != http.StatusForbidden {
			t.Errorf("%s cross-site: %d", path, w.Code)
		}
	}
	if n < 30 {
		t.Fatalf("only %d posts", n)
	}
}

// Each instance serves its own module's pages and no others.
func TestUISections(t *testing.T) {
	for section, c := range map[string]struct{ serves, not string }{ModuleBoard: {"/bodies", "/entities"}, ModuleEntity: {"/entities", "/bodies"}} {
		e := newUIEnv(t, section)
		sec := e.login(e.sec)
		sec.get(c.serves, 200)
		sec.get(c.not, 404)
		if home := sec.get("/", 200); strings.Contains(home, `href="`+c.not+`"`) {
			t.Errorf("%s links to %s", section, c.not)
		}
	}
}

func TestUITokenLoginCanBeSwitchedOff(t *testing.T) {
	e := newUIEnv(t, ModuleBoard)
	e.ui.NoTokenLogin = true
	c := &client{t: t, h: e.h, cookies: map[string]string{}}
	if forms := parseForms(c.get("/login", 200)); len(forms) != 0 {
		t.Error("the token form is offered")
	}
	if w := c.do("POST", "/login", url.Values{"token": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("post: %d", w.Code)
	}
	c.get("/login/ticket?t=x", 404) // no can-core, no launch tickets
}

func TestUIConfig(t *testing.T) {
	c, err := ParseConfig([]byte("keyring_file: /k\nui: {enabled: true, module: entity, trust_proxy: true, token_login: false}\n"))
	if err != nil || !c.UI.Enabled || c.UI.tokenLogin() {
		t.Fatal(c, err)
	}
	if c, err := ParseConfig([]byte("keyring_file: /k\n")); err != nil || c.UI.Enabled {
		t.Error("the UI is on by default")
	}
	for _, bad := range []string{"ui: {module: people}", "ui: {idle_minutes: -1}", "ui: {nope: true}"} {
		if _, err := ParseConfig([]byte("keyring_file: /k\n" + bad + "\n")); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if u := newWebUI(c, nil, nil, nil, ModuleBoard, slog.Default()); u.Section != ModuleBoard {
		t.Error("the module id of can-core does not win")
	}
	if _, err := os.Stat("ui/static/board.css"); err != nil {
		t.Error(err)
	}
}
