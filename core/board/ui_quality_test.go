package board

import (
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
	"github.com/dodwmd/companyinacan/core/uikit/session"
	"github.com/dodwmd/companyinacan/core/uikit/session/conformance"
	"go.yaml.in/yaml/v3"
)

// manifestRoles are the roles of modules/<module>/module.yaml: what can-core gives their holders.
func manifestRoles(t *testing.T, module string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile("../../modules/" + module + "/module.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var mf struct {
		Roles map[string][]string `yaml:"roles"`
	}
	if err := yaml.Unmarshal(b, &mf); err != nil || len(mf.Roles) == 0 {
		t.Fatal(err)
	}
	return mf.Roles
}

// What each role of the manifests becomes when it arrives as can-core permissions.
func TestCanRolesNeverWiden(t *testing.T) {
	for module, want := range map[string]map[string][]string{
		ModuleBoard: {
			"director": {"director"}, "secretary": {"secretary"},
			"audit-viewer": nil, "officer": nil, "admin": nil, "observer": nil, "employee": nil, "integration": nil,
		},
		ModuleEntity: {"secretary": {"secretary"}, "admin": nil, "officer": nil, "director": nil, "audit-viewer": nil},
	} {
		perms := manifestRoles(t, module)
		if len(perms) != len(want) {
			t.Errorf("%s: the manifest has %d roles, the test knows %d", module, len(perms), len(want))
		}
		for role, roles := range want {
			if got := rolesFromPermissions(module, perms[role]); !slices.Equal(got, roles) {
				t.Errorf("%s:%s gives %v, want %v", module, role, got, roles)
			}
		}
		// every recognised role is recognised by a permission that no other role of the module declares
		for _, cr := range canRoles[module] {
			own := slices.ContainsFunc(cr.need, func(p string) bool {
				for other, held := range perms {
					if other != cr.role && slices.Contains(held, p) {
						return false
					}
				}
				return true
			})
			if !own {
				t.Errorf("%s:%s is recognised by permissions other roles also carry", module, cr.role)
			}
		}
	}
	secretary := manifestRoles(t, ModuleBoard)["secretary"]
	if got := rolesFromPermissions(ModuleEntity, secretary); len(got) != 0 {
		t.Error(got)
	}
	if p, ok := personalPrincipal(ModuleBoard, "svc-can-core", secretary); ok {
		t.Error("a service subject became a person", p)
	}
}

// reach is everything the policy would allow a caller with these roles and no person id, over every
// combination of facts.
func reach(roles []string) []bool {
	a := Actor{Subject: "user:x", Roles: roles}
	var out []bool
	for n := range 1 << 12 {
		bit := func(i int) bool { return n&(1<<i) != 0 }
		f := Fact{Member: bit(0), Chair: bit(1), Attended: bit(2), Invited: bit(3), ObserverOf: bit(4), Recused: bit(5),
			Conflicted: bit(6), Subject: bit(7), Proposer: bit(8), Drafter: bit(9), Self: bit(10), Final: bit(11)}
		for _, secret := range []bool{false, true} {
			f.Secret = secret
			for _, act := range AllActions {
				out = append(out, Decide(a, act, f))
			}
			for _, field := range SensitiveFields {
				out = append(out, FieldAccess(a, false, field, f), FieldAccess(a, true, field, f))
			}
		}
	}
	return out
}

func subsets(perms []string) [][]string {
	var out [][]string
	for n := range 1 << len(perms) {
		var s []string
		for i, p := range perms {
			if n&(1<<i) != 0 {
				s = append(s, p)
			}
		}
		out = append(out, s)
	}
	return out
}

// The property: taking permissions away never adds access. For every subset of each role's
// permissions the access is within the role's, and for every set of the module's permissions,
// dropping any one of them gives nothing new.
func TestNarrowingPermissionsNeverWidensAccess(t *testing.T) {
	cache := map[string][]bool{}
	access := func(module string, perms []string) []bool {
		roles := rolesFromPermissions(module, perms)
		k := strings.Join(roles, ",")
		if cache[k] == nil {
			cache[k] = reach(roles)
		}
		return cache[k]
	}
	within := func(a, b []bool) bool {
		for i := range a {
			if a[i] && !b[i] {
				return false
			}
		}
		return true
	}
	for _, module := range []string{ModuleBoard, ModuleEntity} {
		var all []string
		for role, perms := range manifestRoles(t, module) {
			full := access(module, perms)
			for _, s := range subsets(perms) {
				if !within(access(module, s), full) {
					t.Errorf("%s:%s narrowed to %v reaches more than the role", module, role, s)
				}
			}
			for _, p := range perms {
				if !slices.Contains(all, p) {
					all = append(all, p)
				}
			}
		}
		slices.Sort(all)
		for _, s := range subsets(all) {
			with := access(module, s)
			for i := range s {
				less := slices.Delete(slices.Clone(s), i, i+1)
				if !within(access(module, less), with) {
					t.Fatalf("%s: dropping %s from %v adds access", module, s[i], s)
				}
			}
		}
	}
}

// A director who narrows their own token, or whose role an operator has revoked permissions from,
// gets no further than before: nothing of any record is shown, and the page says why.
func TestUINarrowedAndRevokedDirectors(t *testing.T) {
	for module, c := range map[string]struct{ narrowed []string }{
		ModuleBoard:  {narrowed: []string{"board.read", "board.sensitive-read"}},
		ModuleEntity: {narrowed: []string{"entity.read", "entity.sensitive-read"}},
	} {
		t.Run(module, func(t *testing.T) {
			core := fakecore.New(t, module)
			can := core.Client(t)
			now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
			core.Now = func() time.Time { return now }
			e := newEnv(t).base()
			ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "RESTRICTED Pty", RegNumber: "RESTRICTED-1"}))
			res := e.proposed(e.meeting(pD1, pD2, pD3), e.sec)
			ui := &UI{Svc: e.s, Section: module, Auth: &CanAuth{In: &modclient.Introspector{API: can, Now: core.Now}, Module: module}, Sessions: can,
				Now: core.Now, Log: slog.New(slog.DiscardHandler)}
			h := ui.Handler()
			paths := []string{"/bodies", "/bodies/" + e.body.ID, "/resolutions/" + res.ID}
			if module == ModuleEntity {
				paths = []string{"/entities", "/entities/" + ent.ID, "/entities/" + ent.ID + "/identifiers"}
			}
			director := manifestRoles(t, module)["director"]
			nothing := func(b *client, when string) {
				t.Helper()
				for _, p := range paths {
					w := b.do("GET", p, nil)
					for _, secret := range []string{"RESTRICTED", "RESOLVED", "Board of Directors"} {
						if strings.Contains(w.Body.String(), secret) {
							t.Errorf("%s: %s shows %q", when, p, secret)
						}
					}
				}
			}
			// narrowed tokens: the director's permissions minus any one, and the audit viewer's two
			narrowed := [][]string{c.narrowed}
			for i := range director {
				narrowed = append(narrowed, slices.Delete(slices.Clone(director), i, i+1))
			}
			for i, perms := range narrowed {
				tok := fmt.Sprintf("canpat_narrowed-director-token-%02d", i)
				core.AddToken(tok, fakecore.Token{Subject: "user:dee", Permissions: perms, Expires: now.AddDate(1, 0, 0)})
				b := &client{t: t, h: h, cookies: map[string]string{}}
				w := b.submit(b.form("/login", "/login"), http.StatusUnauthorized, map[string]string{"token": tok})
				if !strings.Contains(w.Body.String(), "its roles open nothing here") {
					t.Errorf("%v: refused without saying why", perms)
				}
				nothing(b, strings.Join(perms, " "))
			}
			// an unknown token is still only "not accepted"
			b := &client{t: t, h: h, cookies: map[string]string{}}
			if w := b.submit(b.form("/login", "/login"), http.StatusUnauthorized, map[string]string{"token": "canpat_unknown-000000000000000000"}); !strings.Contains(w.Body.String(), "That token was not accepted.") {
				t.Error("an unknown token is told about roles")
			}
			// a launch ticket of somebody with those permissions is refused with the explanation
			land := func(b *client, perms []string) *httptest.ResponseRecorder {
				tk := core.NewTicket(fakecore.Grant{Subject: "user:dee", Name: "Dee", Permissions: perms})
				b.cookies["can_launch_"+module] = core.Binding(tk)
				f := parseForms(b.get("/login/ticket?t="+tk, 200))[0]
				v, err := f.fill(nil)
				e.must(err)
				return b.do("POST", f.action, v)
			}
			b = &client{t: t, h: h, cookies: map[string]string{}}
			if w := land(b, c.narrowed); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "its roles open nothing here") {
				t.Errorf("ticket: %d %s", w.Code, textOf(w.Body.String()))
			}
			nothing(b, "refused ticket")
			// a signed-in director (board only: an entity director is refused outright) whose role then loses permissions
			b = &client{t: t, h: h, cookies: map[string]string{}}
			w := land(b, director)
			if module == ModuleEntity {
				if w.Code != http.StatusUnauthorized {
					t.Errorf("an entity director signed in: %d", w.Code)
				}
				return
			}
			if w.Code != http.StatusSeeOther {
				t.Fatalf("director: %d %s", w.Code, textOf(w.Body.String()))
			}
			nothing(b, "director")
			core.SetSessionPermissions("user:dee", c.narrowed)
			now = now.Add(2 * time.Minute)
			if w := b.do("GET", "/", nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
				t.Errorf("the session outlived the revocation: %d", w.Code)
			}
			nothing(b, "revoked")
		})
	}
}

// The pages say where a stock installation cannot go on.
func TestUIStockInstallationNotices(t *testing.T) {
	e := newUIEnv(t, "")
	e.base()
	sec := e.login(Actor{Subject: "user:sam", Roles: []string{RoleSecretary}})
	mt := e.meeting(pD1, pD2, pD3)
	res := e.proposed(mt, e.sec)
	if p := sec.get("/resolutions/"+res.ID, 200); !strings.Contains(p, "no director can vote or sign") {
		t.Error("nothing said before opening the vote")
	}
	sec.send("/resolutions/"+res.ID, "/resolutions/"+res.ID+"/open-vote", nil)
	if p := sec.get("/resolutions/"+res.ID, 200); !strings.Contains(p, "no director can vote or sign") {
		t.Error("nothing said once voting is open")
	}
	e.must(func() error { _, err := e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"); return err }())
	mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, "x"))
	if p := sec.get("/minutes/"+mins.ID, 200); !strings.Contains(p, "these minutes stay a draft") {
		t.Error("nothing said about approval")
	}
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "E"}))
	m(e.s.RecordEntry(e.ctx, e.sec, ent.ID, RegDirectors, EntryInput{Kind: "appointed", PartyRef: pD1, Office: "director", EffectiveOn: "2026-01-01"}))
	if p := sec.get("/entities/"+ent.ID+"/registers/directors", 200); !strings.Contains(p, "entries stay unattested") {
		t.Error("nothing said about attestation")
	}
}

// Cancelling a meeting and ending a term are not undone, so each asks.
func TestUIConfirmations(t *testing.T) {
	e := newUIEnv(t, ModuleBoard)
	e.base()
	sec := e.login(e.sec)
	mt := e.meeting()
	body, mtg := "/bodies/"+e.body.ID, "/meetings/"+mt.ID
	for _, c := range []struct {
		from, action, value string
		set                 map[string]string
	}{
		{mtg, mtg + "/status", "cancelled", map[string]string{}},
		{body, body + "/members/end", "", map[string]string{"end_date": "2026-03-10"}},
	} {
		var which []string
		if c.value != "" {
			which = []string{c.value}
		}
		f := sec.form(c.from, c.action, which...)
		if _, err := f.fill(c.set); err == nil {
			t.Errorf("%s: the browser would send it without the tick", c.action)
		}
		set := map[string]string{"confirm": "yes"}
		maps.Copy(set, c.set)
		v, err := f.fill(set)
		e.must(err)
		v.Del("confirm")
		if w := sec.do("POST", c.action, v); w.Code != http.StatusBadRequest {
			t.Errorf("%s unconfirmed: %d", c.action, w.Code)
		}
	}
	if e.count(`SELECT (SELECT COUNT(*) FROM meetings WHERE status = 'cancelled') + (SELECT COUNT(*) FROM body_members WHERE end_date IS NOT NULL)`) != 0 {
		t.Fatal("an unconfirmed post changed something")
	}
	sec.submit(sec.form(mtg, mtg+"/status", "cancelled"), http.StatusSeeOther, nil)
	sec.submit(sec.form(body, body+"/members/end"), http.StatusSeeOther, map[string]string{"end_date": "2026-03-10"})
}

// conformanceModule describes one of the two UIs to the shared session suite. ids holds the record
// ids of the module built last: [0] a body or an entity, [1] a resolution.
func conformanceModule(module string, ids *[2]string) conformance.Module {
	return conformance.Module{
		Name: module, SessionCookie: "can_" + module + "_session", CSRFCookie: "can_" + module + "_login_csrf",
		Idle: 30 * time.Minute, Absolute: 8 * time.Hour, LoginCSRFMaxAge: 900, FormLimit: 256 << 10, FirstLimited: 11,
		StepUpStatus: http.StatusSeeOther,
		New: func(t *testing.T, secure bool) *conformance.Env {
			now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
			clock := func() time.Time { return now }
			core := fakecore.New(t, module)
			core.Now = clock
			can := core.Client(t)
			kr, err := ParseKeyring("k1 " + hexKeyA + "\n")
			if err != nil {
				t.Fatal(err)
			}
			s, err := Open(filepath.Join(t.TempDir(), "board.db"), Options{Keyring: kr, Now: clock})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			sec := Actor{Subject: "sec-sam", Roles: []string{RoleSecretary}}
			if module == ModuleEntity {
				ids[0] = m(s.CreateLegalEntity(t.Context(), sec, LegalEntityInput{Name: "Example"})).ID
			} else {
				ids[0] = m(s.CreateBody(t.Context(), sec, BodyInput{Name: "Board", Kind: "board"})).ID
				if ids[1], _, err = s.CreateResolution(t.Context(), sec, ids[0], ResolutionInput{Title: "T", Text: "RESOLVED.", Kind: "consent", ConsentDeadline: "2026-12-31"}, "", nil); err != nil {
					t.Fatal(err)
				}
			}
			ui := &UI{Svc: s, Section: module, Auth: &CanAuth{In: &modclient.Introspector{API: can, Now: clock}, Module: module}, Sessions: can, Secure: secure, Now: clock,
				Log: slog.New(slog.DiscardHandler)}
			return &conformance.Env{H: ui.Handler(), Core: core, Advance: func(d time.Duration) { now = now.Add(d) }}
		},
	}
}

func TestUISecurityConformanceBoard(t *testing.T) {
	var ids [2]string
	mod := conformanceModule(ModuleBoard, &ids)
	roles := manifestRoles(t, ModuleBoard)
	// a director from can-core names no person and sees no board
	mod.User, mod.Privileged = roles["director"], roles["secretary"]
	mod.Recheck, mod.PrivilegedRecheck = time.Minute, time.Minute
	mod.SSORecheck, mod.SSOPrivilegedRecheck = time.Minute, time.Minute
	mod.Gated = func(*testing.T, *conformance.Env, *conformance.Browser) (string, string, url.Values) {
		return "GET", "/bodies/" + ids[0], nil
	}
	mod.StepUp = func(*testing.T, *conformance.Env, *conformance.Browser) (string, url.Values) {
		return "/resolutions/" + ids[1] + "/withdraw", url.Values{"confirm": {"yes"}}
	}
	conformance.Run(t, mod)
}

func TestUISecurityConformanceEntity(t *testing.T) {
	var ids [2]string
	mod := conformanceModule(ModuleEntity, &ids)
	roles := manifestRoles(t, ModuleEntity)
	// the secretary is the only role can-core can give here
	mod.User, mod.Privileged = roles["secretary"], roles["secretary"]
	mod.SoleRole, mod.Demoted = true, []string{"entity.read", "entity.sensitive-read"}
	// every session of this module reads other people's records
	mod.Recheck, mod.PrivilegedRecheck = time.Minute, time.Minute
	mod.SSORecheck, mod.SSOPrivilegedRecheck = time.Minute, time.Minute
	mod.Gated = func(*testing.T, *conformance.Env, *conformance.Browser) (string, string, url.Values) {
		return "POST", "/entities", url.Values{"name": {"Another"}}
	}
	mod.StepUp = func(*testing.T, *conformance.Env, *conformance.Browser) (string, url.Values) {
		return "/entities/" + ids[0] + "/status", url.Values{"status": {"dissolved"}, "confirm": {"yes"}}
	}
	conformance.Run(t, mod)
}

func uiSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("ui*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			b, err := os.ReadFile(f) //nolint:gosec // the package's own sources
			if err != nil {
				t.Fatal(err)
			}
			out[f] = string(b)
		}
	}
	return out
}

// The UI asks the Service: it never reads the database, never asks the policy itself and never
// inspects a role to allow something.
func TestUISourceHasNoSecondAuthorizationPath(t *testing.T) {
	banned := []string{"Decide(", "FieldAccess(", "sodOK(", ".authorize(", ".hide(", "bodyFact(", "resFact(", "meetingFact(", "entityMemberFact(",
		"QueryContext(", "QueryRowContext(", "ExecContext(", "Svc.db", "sql.", ".tx(", "txAudit(", "Svc.load", ".keys"}
	for f, src := range uiSources(t) {
		for _, bad := range banned {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains %q: the UI goes through the Service", f, bad)
			}
		}
		// roles are looked at only to say who may hold a session and how often to ask again
		if f != "ui_session.go" && regexp.MustCompile(`\.Roles\b|\bRole[A-Z][A-Za-z]+\b`).MatchString(src) {
			t.Errorf("%s inspects roles", f)
		}
	}
}

func templateFiles(t *testing.T) map[string]string {
	t.Helper()
	ents, err := fs.ReadDir(uiAssets, "ui/templates")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		b, err := uiAssets.ReadFile("ui/templates/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// labelFamilies are the values the "label" function looks up, as the Service and the schema have them.
var labelFamilies = map[string][]string{
	"estatus": {"active", "dormant", "dissolved"}, "contact": {"registered_office", "registered_agent", "principal_office", "postal"},
	"register": {RegDirectors, RegMembers, RegCharges}, "entry": {"appointed", "ceased", "allotted", "transferred", "created", "satisfied"},
	"office": {"director", "officer", "secretary", "auditor"}, "detail": {"name", "address", "date_of_birth", "email", "description", "terms"},
	"fstatus": {"pending", "filed", "waived"}, "recur": {"once", "monthly", "quarterly", "annual"}, "bkind": {"board", "committee"},
	"role": {"chair", "member", "secretary", "observer"}, "mstatus": {"scheduled", "held", "cancelled"}, "mode": {"in-person", "remote", "hybrid"},
	"agenda": {"information", "discussion", "resolution", "closed"}, "att": {"present", "remote", "apology", "absent"}, "capacity": {"member", "observer", "invitee"},
	"minstatus": {"draft", "approved", "superseded"}, "action": {"open", "done", "cancelled"},
	"rstatus": {ResDraft, ResProposed, ResVoting, ResPassed, ResFailed, ResWithdrawn}, "rkind": {"meeting", "consent"},
	"reason":    {"tally", "all_signed", "declined", "deadline", "withdrawn", "proposer_sole_approver", "no_quorum"},
	"treatment": {"recuse", "abstain", "disclosed"}, "vote": {"for", "against", "abstain"},
}

func TestUIMessageCatalogueComplete(t *testing.T) {
	used := map[string]string{}
	need := func(key, where string) { used[key] = where }
	for name, src := range templateFiles(t) {
		for _, x := range regexp.MustCompile(`\bt "([A-Za-z0-9_.-]+)"`).FindAllStringSubmatch(src, -1) {
			need(x[1], name)
		}
		// nothing user-visible hides outside the catalogue
		for _, x := range regexp.MustCompile(`>([^<>{}]*[A-Za-z]{3,}[^<>{}]*)<`).FindAllStringSubmatch(src, -1) {
			if strings.TrimSpace(x[1]) != "" {
				t.Errorf("%s has literal text %q outside the catalogue", name, strings.TrimSpace(x[1]))
			}
		}
	}
	for f, src := range uiSources(t) {
		if f == "ui_messages.go" {
			continue
		}
		for _, x := range regexp.MustCompile(`"((?:err|login|flash|stepup|ticket|nav|limit|home|entities|entity|ids|register|filings|filing|bodies|body|meeting|minutes|actions|res|voted)\.[a-z_]+)"`).FindAllStringSubmatch(src, -1) {
			if !strings.HasSuffix(x[1], ".html") {
				need(x[1], f)
			}
		}
	}
	for _, k := range session.MessageKeys {
		need(k, "core/uikit/session")
	}
	for fam, vals := range labelFamilies {
		for _, v := range vals {
			need(fam+"."+v, "family "+fam)
		}
	}
	for k, where := range used {
		if _, ok := uiMessagesEN[k]; !ok {
			t.Errorf("message %q used in %s is not in the catalogue", k, where)
		}
	}
	for k := range uiMessagesEN {
		if _, ok := used[k]; !ok && k != "app.name" {
			t.Errorf("catalogue entry %q is not used", k)
		}
	}
}

// renderAllPages walks every page with something on it, as people who see the most.
func renderAllPages(t *testing.T) map[string]string {
	t.Helper()
	e := newUIEnv(t, "")
	e.base()
	hostile := "Ada <script>alert(1)</script>"
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: hostile, RegNumber: "1", TaxID: "2"}))
	m(e.s.AddContact(e.ctx, e.sec, ent.ID, ContactInput{Kind: "postal", Address: hostile, EffectiveFrom: "2026-01-01"}))
	m(e.s.AddDocument(e.ctx, e.sec, ent.ID, DocumentInput{Title: hostile, DocRef: "a/b"}))
	m(e.s.LinkShareClass(e.ctx, e.sec, ent.ID, "cls_a"))
	m(e.s.RecordEntry(e.ctx, e.sec, ent.ID, RegDirectors, EntryInput{Kind: "appointed", PartyRef: pD1, Office: "director", EffectiveOn: "2026-01-01", Detail: map[string]string{"name": hostile}}))
	m(e.s.RecordEntry(e.ctx, e.sec, ent.ID, RegMembers, EntryInput{Kind: "allotted", PartyRef: pD1, ClassRef: "cls_a", Quantity: 10, EffectiveOn: "2026-01-01"}))
	m(e.s.CreateObligation(e.ctx, e.sec, ent.ID, ObligationInput{Name: hostile, FirstDueOn: "2026-01-31", Recurrence: "monthly"}))
	filing := m(e.s.ListFilings(e.ctx, e.sec, ent.ID, ""))[0]

	mt := e.meeting(pD1, pD2, pD3)
	m(e.s.AddAgendaItem(e.ctx, e.sec, mt.ID, AgendaInput{Title: hostile, Kind: "discussion"}))
	m(e.s.AddPackItem(e.ctx, e.sec, mt.ID, PackInput{Title: hostile, DocRef: "a/b"}))
	m(e.s.CreateAction(e.ctx, e.sec, mt.ID, ActionInput{Text: hostile, AssigneeID: pD2, DueOn: "2026-05-01"}))
	proposed := e.proposed(mt, e.sec)
	m(e.s.DeclareConflict(e.ctx, e.d2, proposed.ID, ConflictInput{Treatment: "disclosed", Nature: hostile}))
	voting := e.proposed(mt, e.sec)
	m(e.s.OpenVote(e.ctx, e.sec, voting.ID))
	closed := e.proposed(mt, e.sec)
	m(e.s.OpenVote(e.ctx, e.sec, closed.ID))
	m(e.s.CastVote(e.ctx, e.d1, closed.ID, VoteInput{Choice: "for"}))
	m(e.s.CloseVote(e.ctx, e.sec, closed.ID))
	draft, _, err := e.s.CreateResolution(e.ctx, e.sec, e.body.ID, ResolutionInput{MeetingID: mt.ID, Title: hostile, Text: hostile}, "", nil)
	e.must(err)
	m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
	mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, hostile))
	later := m(e.s.ScheduleMeeting(e.ctx, e.sec, e.body.ID, MeetingInput{Title: "Later", StartsOn: "2026-06-01"}))

	out := map[string]string{}
	anon := &client{t: t, h: e.h, cookies: map[string]string{}}
	out["login"] = anon.get("/login", 200)
	out["not-found-anon"] = anon.get("/nope", 404)
	var ticket strings.Builder
	tpl, err := e.ui.tpl.Get("ticket.html")
	e.must(err)
	e.must(tpl.ExecuteTemplate(&ticket, "layout", page{Lang: "en", Title: "Continue", Data: session.TicketView{CSRF: "c", Ticket: "t", Name: "Ann", Account: "user:ann", Subject: "user:ann", Other: "user:bob"}}))
	out["ticket"] = ticket.String()

	sec, d1, off := e.login(e.sec), e.login(e.d1), e.login(e.off)
	en, b := "/entities/"+ent.ID, "/bodies/"+e.body.ID
	for name, p := range map[string]struct {
		c    *client
		path string
	}{
		"home": {sec, "/"}, "home-director": {d1, "/"}, "entities": {sec, "/entities"}, "entity": {sec, en}, "ids": {sec, en + "/identifiers"},
		"directors": {sec, en + "/registers/directors"}, "directors-officer": {off, en + "/registers/directors"}, "members": {sec, en + "/registers/members"},
		"charges": {sec, en + "/registers/charges"}, "filings": {sec, "/filings"}, "entity-filings": {sec, en + "/filings"}, "filing": {sec, en + "/filings/" + filing.ID},
		"bodies": {sec, "/bodies"}, "body": {sec, b}, "meeting": {sec, "/meetings/" + mt.ID}, "meeting-director": {d1, "/meetings/" + mt.ID}, "meeting-later": {sec, "/meetings/" + later.ID},
		"minutes": {sec, "/minutes/" + mins.ID}, "minutes-director": {d1, "/minutes/" + mins.ID},
		"res-draft": {sec, "/resolutions/" + draft}, "res-proposed": {sec, "/resolutions/" + proposed.ID}, "res-voting": {d1, "/resolutions/" + voting.ID},
		"res-voting-sec": {sec, "/resolutions/" + voting.ID}, "res-closed": {d1, "/resolutions/" + closed.ID}, "actions": {e.login(e.d2), "/actions"},
	} {
		out[name] = p.c.get(p.path, 200)
	}
	voted, err := e.ui.tpl.Get("voted.html")
	e.must(err)
	var vb strings.Builder
	e.must(voted.ExecuteTemplate(&vb, "layout", page{Lang: "en", Title: "Voted", Authed: true, CSRF: "c", Data: closed.ID}))
	out["voted"] = vb.String()
	out["err-not-found"] = sec.get("/bodies/nope", 404)
	return out
}

func TestUIPagesPassAccessibilityChecklist(t *testing.T) {
	pages := renderAllPages(t)
	names := make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		for _, p := range a11yProblems(pages[n]) {
			t.Errorf("%s: %s", n, p)
		}
		if strings.Contains(pages[n], "<script>alert") {
			t.Errorf("%s: hostile text was not escaped", n)
		}
		if k := regexp.MustCompile(`>\s*(estatus|rstatus|mstatus|fstatus|err|flash|kind|reason|entry|role|att)\.[a-z_]+`).FindString(pages[n]); k != "" {
			t.Errorf("%s: a catalogue key shows: %s", n, k)
		}
	}
}

func TestUIEveryTemplateParses(t *testing.T) {
	u := &UI{}
	u.once.Do(u.init)
	if err := u.tpl.ParseAll(); err != nil {
		t.Fatal(err)
	}
}

func TestUIStylesheetContrast(t *testing.T) {
	b, err := uiAssets.ReadFile("ui/static/board.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	pairs := regexp.MustCompile(`contrast:\s*(#[0-9a-fA-F]{6})\s+(#[0-9a-fA-F]{6})`).FindAllStringSubmatch(css, -1)
	if len(pairs) < 10 {
		t.Fatalf("only %d contrast pairs declared", len(pairs))
	}
	for _, p := range pairs {
		a, c := lum(p[1]), lum(p[2])
		if a < c {
			a, c = c, a
		}
		if r := (a + 0.05) / (c + 0.05); r < 4.5 {
			t.Errorf("contrast %s on %s is %.2f:1, want 4.5:1", p[1], p[2], r)
		}
	}
	if strings.Contains(css, "@import") || strings.Contains(css, "url(") {
		t.Error("stylesheet must not load anything")
	}
}

const routesContract = "../../specs/075-board-entity-ui/contracts/ui-routes.md"

var routeRow = regexp.MustCompile("(?m)^\\| `((?:GET|POST) [^`]+)` \\| (both|board|entity) \\| (yes|no|dissolve) \\|")

// The route table of specs/075-board-entity-ui/contracts/ui-routes.md is the contract, and every
// route it marks as stepped up refuses a post that is not confirmed.
func TestUIRoutesMatchContract(t *testing.T) {
	b, err := os.ReadFile(routesContract)
	if err != nil {
		t.Fatal(err)
	}
	e := newUIEnv(t, "")
	sec := e.login(e.sec)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(sec.get("/", 200))[1]
	got := map[string][]string{}
	stepped := 0
	for _, r := range routeRow.FindAllStringSubmatch(string(b), -1) {
		route, section, up := r[1], r[2], r[3]
		sections := []string{section}
		if section == "both" {
			sections = []string{ModuleBoard, ModuleEntity}
		}
		for _, s := range sections {
			got[s] = append(got[s], route)
		}
		if up == "no" {
			continue
		}
		stepped++
		path := strings.NewReplacer("{id}", "x", "{sub}", "y", "{register}", "members").Replace(strings.TrimPrefix(route, "POST "))
		f := url.Values{"csrf": {csrf}, "token": {sec.token}}
		if up == "dissolve" {
			f.Set("status", "dissolved")
		}
		if w := sec.do("POST", path, f); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Tick the box") {
			t.Errorf("%s unconfirmed: %d", route, w.Code)
		}
		f.Set("confirm", "yes")
		f.Set("token", "another-token")
		if w := sec.do("POST", path, f); w.Code != http.StatusBadRequest {
			t.Errorf("%s with another token: %d", route, w.Code)
		}
	}
	if stepped != 8 {
		t.Errorf("%d stepped-up routes in the contract", stepped)
	}
	for _, s := range []string{ModuleBoard, ModuleEntity} {
		served := UIRoutes(s)
		sort.Strings(served)
		sort.Strings(got[s])
		if !slices.Equal(served, got[s]) {
			t.Errorf("%s: served %v\ncontract %v", s, served, got[s])
		}
	}
}
