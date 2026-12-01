package board

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
	"github.com/dodwmd/companyinacan/core/modclient/fakecore"
)

// fakeDirectory is a people directory in memory: accounts map to persons.
type fakeDirectory struct {
	mu      sync.Mutex
	links   map[string]string
	persons map[string]bool
	down    bool
	asked   int
}

func newFakeDirectory(links map[string]string) *fakeDirectory {
	d := &fakeDirectory{links: map[string]string{}, persons: map[string]bool{}}
	for s, p := range links {
		d.link(s, p)
	}
	return d
}

// link moves an account to a person ("" unlinks it); the directory links one account per person.
func (d *fakeDirectory) link(subject, person string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for s, p := range d.links {
		if p == person {
			delete(d.links, s)
		}
	}
	if person == "" {
		delete(d.links, subject)
		return
	}
	d.links[subject], d.persons[person] = person, true
}

func (d *fakeDirectory) setDown(v bool) { d.mu.Lock(); d.down = v; d.mu.Unlock() }

func (d *fakeDirectory) PersonForSubject(_ context.Context, subject string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	if d.down {
		return "", errDirectory
	}
	return d.links[subject], nil
}

func (d *fakeDirectory) PersonExists(_ context.Context, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return false, errDirectory
	}
	return d.persons[id], nil
}

// as resolves a principal afresh, as a request after the cache has expired would.
func (e *env) as(subject string, roles ...string) Actor {
	e.t.Helper()
	return m(e.s.ResolveActorFresh(e.ctx, &Principal{Subject: subject, Roles: roles, CanCore: true}))
}

func TestResolveActorTakesThePersonFromTheDirectoryOnly(t *testing.T) {
	e := newEnv(t)
	dir := newFakeDirectory(map[string]string{"user:ann": pD1, "svc-can-core": pD2})
	e.s.directory = dir
	for name, c := range map[string]struct {
		p      Principal
		person string
	}{
		"linked":                      {Principal{Subject: "user:ann"}, pD1},
		"another case is another one": {Principal{Subject: "user:Ann"}, ""},
		"agreeing claim":              {Principal{Subject: "user:ann", PersonID: pD1}, pD1},
		"disagreeing claim":           {Principal{Subject: "user:ann", PersonID: pD3}, ""},
		"claim for an unlinked":       {Principal{Subject: "user:bob", PersonID: pD3}, ""},
		"service account":             {Principal{Subject: "svc-can-core", Service: true, PersonID: pD2}, ""},
	} {
		c.p.Roles = []string{RoleDirector}
		a := m(e.s.ResolveActor(e.ctx, &c.p))
		if a.PersonID != c.person || !a.NeedPerson || a.DirectoryDown {
			t.Errorf("%s: %+v", name, a)
		}
	}

	// A cached answer serves a request; a step-up asks again; a failed question forgets.
	p := &Principal{Subject: "user:ann", Roles: []string{RoleDirector}}
	dir.link("user:ann", "")
	if a := m(e.s.ResolveActor(e.ctx, p)); a.PersonID != pD1 {
		t.Errorf("not cached: %+v", a)
	}
	if a := m(e.s.ResolveActorFresh(e.ctx, p)); a.PersonID != "" {
		t.Errorf("a step-up used a cached link: %+v", a)
	}
	dir.link("user:ann", pD1)
	m(e.s.ResolveActorFresh(e.ctx, p))
	dir.setDown(true)
	if a := m(e.s.ResolveActorFresh(e.ctx, p)); a.PersonID != "" || !a.DirectoryDown {
		t.Errorf("down: %+v", a)
	}
	if a := m(e.s.ResolveActor(e.ctx, p)); a.PersonID != "" || !a.DirectoryDown {
		t.Errorf("a failure left the old answer in the cache: %+v", a)
	}
	dir.setDown(false)
	m(e.s.ResolveActor(e.ctx, p))
	dir.link("user:ann", "")
	e.clock = e.clock.Add(subjectTTL)
	if a := m(e.s.ResolveActor(e.ctx, p)); a.PersonID != "" {
		t.Errorf("the cache outlived its time: %+v", a)
	}

	// Without a directory nothing changes: the credential's claim, and no requirement.
	e.s.directory = nil
	if a := m(e.s.ResolveActor(e.ctx, &Principal{Subject: "x", PersonID: pD3})); a.PersonID != pD3 || a.NeedPerson {
		t.Errorf("no directory: %+v", a)
	}
}

// What rests on knowing who the caller is needs a linked account, and a directory that answers.
func TestDirectoryModeNeedsALinkedCaller(t *testing.T) {
	e := newEnv(t).base()
	dir := newFakeDirectory(map[string]string{"user:sam": pSe, "user:d1": pD1})
	for _, p := range []string{pD2, pD3, pOf} {
		dir.persons[p] = true
	}
	e.s.directory = dir
	mt := e.meeting(pD1, pD2, pD3)
	m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "E"}))
	entry := EntryInput{Kind: "appointed", PartyRef: pD2, Office: "director", EffectiveOn: "2026-01-01"}

	steps := func(sec Actor) []error {
		_, draft := e.s.DraftMinutes(e.ctx, sec, mt.ID, "x")
		_, record := e.s.RecordEntry(e.ctx, sec, ent.ID, RegDirectors, entry)
		_, _, res := e.s.CreateResolution(e.ctx, sec, e.body.ID, ResolutionInput{MeetingID: mt.ID, Title: "T", Text: "X."}, "", nil)
		return []error{draft, record, res}
	}
	for _, err := range steps(e.as("user:nobody", RoleSecretary)) {
		if !errors.Is(err, ErrIdentityRequired) {
			t.Errorf("unlinked secretary: %v", err)
		}
	}
	dir.setDown(true)
	down := e.as("user:sam", RoleSecretary)
	for _, err := range steps(down) {
		if !errors.Is(err, ErrIdentityUnavailable) {
			t.Errorf("secretary with the directory down: %v", err)
		}
	}
	// reads by role still work
	if _, err := e.s.GetBody(e.ctx, down, e.body.ID); err != nil {
		t.Errorf("read while down: %v", err)
	}
	// a member can only be checked against a directory that answers
	if _, err := e.s.AddMember(e.ctx, down, e.body.ID, MemberInput{PersonID: pD4, Role: "member"}); !errors.Is(err, ErrIdentityUnavailable) {
		t.Errorf("member while down: %v", err)
	}
	dir.setDown(false)
	sec := e.as("user:sam", RoleSecretary)
	var invalidErr *InvalidError
	if _, err := e.s.AddMember(e.ctx, sec, e.body.ID, MemberInput{PersonID: "pers_00000000000000000000dead", Role: "member"}); !errors.As(err, &invalidErr) {
		t.Errorf("a made-up or erased person became a member: %v", err)
	}
	for i, err := range steps(sec) {
		if err != nil {
			t.Errorf("linked secretary, step %d: %v", i, err)
		}
	}
}

// Votes, approvals and attestations while the directory is down, and by a can-core credential
// with and without a directory.
func TestVoteApproveAttestFailClosed(t *testing.T) {
	e := newEnv(t).base()
	mt := e.meeting(pD1, pD2, pD3)
	res := e.proposed(mt, e.sec)
	m(e.s.OpenVote(e.ctx, e.sec, res.ID))
	m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
	mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, "x"))
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "E"}))
	entry := m(e.s.RecordEntry(e.ctx, e.sec, ent.ID, RegDirectors, EntryInput{Kind: "appointed", PartyRef: pOf, Office: "director", EffectiveOn: "2026-01-01"}))

	// no directory: a can-core officer names no person, so nothing could tell that the entry names them
	stock := e.as("user:off", RoleOfficer)
	if _, err := e.s.AttestEntry(e.ctx, stock, entry.ID); !errors.Is(err, ErrIdentityRequired) {
		t.Errorf("a can-core officer without a person attested: %v", err)
	}
	if Decide(stock, ActRegisterAttest, Fact{}) {
		t.Error("the attestation is offered")
	}

	dir := newFakeDirectory(map[string]string{"user:d1": pD1, "user:off": pOf, "user:other": pD5})
	e.s.directory = dir
	dir.setDown(true)
	d1, off := e.as("user:d1", RoleDirector), e.as("user:off", RoleOfficer)
	_, vote := e.s.CastVote(e.ctx, d1, res.ID, VoteInput{Choice: "for"})
	_, approve := e.s.ApproveMinutes(e.ctx, d1, mins.ID)
	_, attest := e.s.AttestEntry(e.ctx, off, entry.ID)
	for _, err := range []error{vote, approve, attest} {
		if !errors.Is(err, ErrIdentityUnavailable) {
			t.Errorf("with the directory down: %v", err)
		}
	}
	if n := e.count(`SELECT (SELECT COUNT(*) FROM votes) + (SELECT COUNT(*) FROM minutes WHERE status = 'approved') + (SELECT COUNT(*) FROM register_entries WHERE attested_on IS NOT NULL)`); n != 0 {
		t.Fatalf("%d things happened while the directory was down", n)
	}
	dir.setDown(false)
	if _, err := e.s.AttestEntry(e.ctx, e.as("user:off", RoleOfficer), entry.ID); !errors.Is(err, ErrSeparation) {
		t.Errorf("an officer attested an entry that names them: %v", err)
	}
	if _, err := e.s.AttestEntry(e.ctx, e.as("user:other", RoleOfficer), entry.ID); err != nil {
		t.Errorf("a linked officer: %v", err)
	}
	if _, err := e.s.CastVote(e.ctx, e.as("user:d1", RoleDirector), res.ID, VoteInput{Choice: "for"}); err != nil {
		t.Errorf("a linked director votes: %v", err)
	}
	dir.link("user:d1", pD1)
	if _, err := e.s.ApproveMinutes(e.ctx, e.as("user:d1", RoleDirector), mins.ID); err != nil {
		t.Errorf("a linked director approves: %v", err)
	}
}

// Relinking never lets one account act as two persons on one record, nor one person through two
// accounts.
func TestRelinkDoesNotDoubleAnybody(t *testing.T) {
	for _, secret := range []bool{false, true} {
		e := newEnv(t).base()
		dir := newFakeDirectory(map[string]string{"user:sam": pSe, "user:d1": pD1})
		e.s.directory = dir
		mt := e.meeting(pD1, pD2, pD3)
		id, _, err := e.s.CreateResolution(e.ctx, e.sec, e.body.ID, ResolutionInput{MeetingID: mt.ID, Title: "T", Text: "RESOLVED.", SecretBallot: secret}, "", nil)
		e.must(err)
		m(e.s.ProposeResolution(e.ctx, e.sec, id))
		m(e.s.OpenVote(e.ctx, e.sec, id))
		m(e.s.CastVote(e.ctx, e.as("user:d1", RoleDirector), id, VoteInput{Choice: "for"}))
		// the same account, now linked to another member
		dir.link("user:d1", pD2)
		if _, err := e.s.CastVote(e.ctx, e.as("user:d1", RoleDirector), id, VoteInput{Choice: "for"}); !errors.Is(err, ErrConflict) {
			t.Errorf("secret %v: one account voted twice: %v", secret, err)
		}
		// another account, now linked to the member who voted
		dir.link("user:new", pD1)
		if _, err := e.s.CastVote(e.ctx, e.as("user:new", RoleDirector), id, VoteInput{Choice: "for"}); !errors.Is(err, ErrConflict) {
			t.Errorf("secret %v: one person voted twice: %v", secret, err)
		}
		// an unlinked account is nobody's member any more
		if _, err := e.s.CastVote(e.ctx, e.as("user:gone", RoleDirector), id, VoteInput{Choice: "for"}); err == nil {
			t.Errorf("secret %v: an unlinked account voted", secret)
		}
		m(e.s.CloseVote(e.ctx, e.sec, id))
		if n := e.count(`SELECT COUNT(*) FROM receipt_staging`); n != 0 {
			t.Errorf("secret %v: the staged accounts outlived the vote", secret)
		}
	}

	// whoever drafted, edited or recorded cannot approve or attest through a later account
	e := newEnv(t).base()
	dir := newFakeDirectory(map[string]string{"user:first": pD1, "user:second": pD2})
	e.s.directory = dir
	mt := e.meeting(pD1, pD2, pD3)
	m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
	mins := m(e.s.DraftMinutes(e.ctx, e.as("user:first", RoleSecretary), mt.ID, "x"))
	m(e.s.EditMinutes(e.ctx, e.as("user:second", RoleSecretary), mins.ID, "y"))
	ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "E"}))
	entry := m(e.s.RecordEntry(e.ctx, e.as("user:first", RoleSecretary), ent.ID, RegDirectors, EntryInput{Kind: "appointed", PartyRef: pOf, Office: "director", EffectiveOn: "2026-01-01"}))
	dir.link("user:third", pD1)
	dir.link("user:fourth", pD2)
	for _, who := range []string{"user:third", "user:fourth"} {
		if _, err := e.s.ApproveMinutes(e.ctx, e.as(who, RoleDirector), mins.ID); !errors.Is(err, ErrSeparation) {
			t.Errorf("%s approved what their person wrote: %v", who, err)
		}
	}
	if _, err := e.s.AttestEntry(e.ctx, e.as("user:third", RoleOfficer), entry.ID); !errors.Is(err, ErrSeparation) {
		t.Errorf("attested what their person recorded: %v", err)
	}
	if _, err := e.s.db.Exec(`UPDATE register_entries SET recorded_person = ''`); err == nil {
		t.Error("the recorder's person can be rewritten")
	}
}

// An approval holds for the text that was shown, even if it changes between the check and the write.
func TestApprovalIsConditionedOnTheShownText(t *testing.T) {
	e := newEnv(t).base()
	mt := e.meeting(pD1, pD2, pD3)
	m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
	mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, "as read"))
	shown := contentHash(mins.ID, "as read")
	approved := func() int { return e.count(`SELECT COUNT(*) FROM minutes WHERE status = 'approved'`) }

	for _, h := range []string{"", contentHash(mins.ID, "something else")} {
		if _, err := e.s.ApproveShownMinutes(e.ctx, e.d2, mins.ID, h); !errors.Is(err, ErrConflict) {
			t.Errorf("shown %q: %v", h, err)
		}
	}
	for name, approve := range map[string]func() error{
		"shown": func() error { _, err := e.s.ApproveShownMinutes(e.ctx, e.d2, mins.ID, shown); return err },
		"api":   func() error { _, err := e.s.ApproveMinutes(e.ctx, e.d2, mins.ID); return err },
	} {
		m(e.s.EditMinutes(e.ctx, e.sec, mins.ID, "as read"))
		e.s.approveHook = func() { m(e.s.EditMinutes(e.ctx, e.sec, mins.ID, "changed meanwhile, "+name)) }
		if err := approve(); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: an edit made during the approval: %v", name, err)
		}
		e.s.approveHook = nil
		if approved() != 0 {
			t.Fatalf("%s: unread text was approved", name)
		}
	}
	m(e.s.EditMinutes(e.ctx, e.sec, mins.ID, "as read"))
	if _, err := e.s.ApproveShownMinutes(e.ctx, e.d2, mins.ID, shown); err != nil || approved() != 1 {
		t.Fatal(err)
	}
}

// The directory client believes only an exact, single, unerased answer.
func TestHTTPDirectoryFailsClosed(t *testing.T) {
	var status int
	var body string
	var elsewhere bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusFound {
			http.Redirect(w, r, other.URL, status)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	d := &HTTPDirectory{BaseURL: srv.URL, Token: strings.Repeat("t", 24)}
	item := func(id, subject, extra string) string {
		return `{"id":"` + id + `","sso_subject":"` + subject + `"` + extra + `}`
	}
	for name, c := range map[string]struct {
		status  int
		body    string
		person  string
		failure bool
	}{
		"match":          {200, `{"items":[` + item(pD1, "user:ann", "") + `]}`, pD1, false},
		"nobody":         {200, `{"items":[]}`, "", false},
		"erased":         {200, `{"items":[` + item(pD1, "user:ann", `,"erased":true`) + `]}`, "", false},
		"another case":   {200, `{"items":[` + item(pD1, "user:Ann", "") + `]}`, "", true},
		"filter ignored": {200, `{"items":[` + item(pD1, "user:bob", "") + `]}`, "", true},
		"subject hidden": {200, `{"items":[{"id":"` + pD1 + `"}]}`, "", true},
		"two":            {200, `{"items":[` + item(pD1, "user:ann", "") + "," + item(pD2, "user:ann", "") + `]}`, "", true},
		"bad id":         {200, `{"items":[` + item("x", "user:ann", "") + `]}`, "", true},
		"no list":        {200, `{}`, "", true},
		"not found":      {404, `{}`, "", true},
		"refused":        {403, `{}`, "", true},
		"broken":         {500, ``, "", true},
		"redirect":       {302, ``, "", true},
	} {
		status, body = c.status, c.body
		person, err := d.PersonForSubject(context.Background(), "user:ann")
		if person != c.person || (err != nil) != c.failure {
			t.Errorf("%s: %q %v", name, person, err)
		}
	}
	if elsewhere {
		t.Error("the credential followed a redirect")
	}
	status, body = 200, `{"id":"`+pD1+`","erased":true}`
	if ok, err := d.PersonExists(context.Background(), pD1); ok || err != nil {
		t.Error("an erased person exists", ok, err)
	}
	srv.Close()
	if _, err := d.PersonForSubject(context.Background(), "user:ann"); err == nil {
		t.Error("unreachable is not an answer")
	}
}

// can-core sign-ins with the directory connected: a director votes and approves, an officer
// attests, each after typing the token again, and the page says why when the directory is down.
func TestUICanCoreSignInsWithTheDirectory(t *testing.T) {
	now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	for _, module := range []string{ModuleBoard, ModuleEntity} {
		core := fakecore.New(t, module)
		core.Now = func() time.Time { return now }
		e := newEnv(t).base()
		mt := e.meeting(pD1, pD2, pD3)
		res := e.proposed(mt, e.sec)
		m(e.s.OpenVote(e.ctx, e.sec, res.ID))
		m(e.s.SetMeetingStatus(e.ctx, e.sec, mt.ID, "held"))
		mins := m(e.s.DraftMinutes(e.ctx, e.sec, mt.ID, "x"))
		ent := m(e.s.CreateLegalEntity(e.ctx, e.sec, LegalEntityInput{Name: "E"}))
		entry := m(e.s.RecordEntry(e.ctx, e.sec, ent.ID, RegDirectors, EntryInput{Kind: "appointed", PartyRef: pD5, Office: "director", EffectiveOn: "2026-01-01"}))
		dir := newFakeDirectory(map[string]string{"user:dee": pD1})
		e.s.directory = dir
		ui := &UI{Svc: e.s, Section: module, Auth: &CanAuth{In: &modclient.Introspector{API: core.Client(t), Now: core.Now}, Module: module},
			Now: core.Now, Log: slog.New(slog.DiscardHandler)}
		h := ui.Handler()
		login := func(subject, role string) *client {
			tok := "canpat_" + module + "-" + role + "-" + strings.TrimPrefix(subject, "user:") + "-token-000000000"
			core.AddToken(tok, fakecore.Token{Subject: subject, Permissions: manifestRoles(t, module)[role], Expires: now.AddDate(1, 0, 0)})
			c := &client{t: t, h: h, cookies: map[string]string{}, token: tok}
			c.submit(c.form("/login", "/login"), http.StatusSeeOther, map[string]string{"token": tok})
			return c
		}

		if module == ModuleBoard {
			d := login("user:dee", "director")
			path := "/resolutions/" + res.ID
			vote := d.form(path, path+"/vote")
			// the step-up asks the directory now, not the cache the page was made from
			dir.link("user:dee", "")
			d.submit(vote, http.StatusNotFound, map[string]string{"choice": "for"}) // no member, so nothing to see
			dir.link("user:dee", pD1)
			dir.setDown(true)
			if w := d.submit(vote, http.StatusServiceUnavailable, map[string]string{"choice": "for"}); !strings.Contains(w.Body.String(), "directory cannot be reached") {
				t.Error("a vote with the directory down does not say why")
			}
			dir.setDown(false)
			d.submit(vote, http.StatusBadRequest, map[string]string{"choice": "for", "token": "not-the-token"})
			if e.count(`SELECT COUNT(*) FROM votes`) != 0 {
				t.Fatal("a refused step-up or an unverified director voted")
			}
			d.submit(vote, http.StatusSeeOther, map[string]string{"choice": "for"})
			d.send("/minutes/"+mins.ID, "/minutes/"+mins.ID+"/approve", nil)
			if e.count(`SELECT (SELECT COUNT(*) FROM votes WHERE voter_person = ?) + (SELECT COUNT(*) FROM minutes WHERE status = 'approved')`, pD1) != 2 {
				t.Error("the director did not vote and approve")
			}
			continue
		}
		reg := "/entities/" + ent.ID + "/registers/directors"
		unlinked := login("user:una", "officer")
		if p := unlinked.get(reg, 200); !strings.Contains(p, "not linked to a person") || unlinked.offers(reg, reg+"/attest") {
			t.Error("an unlinked officer is offered the attestation, or not told why not")
		}
		// a director of the entity module sees the entities whose governing body they sit on: none
		// here, but signs in
		if p := login("user:dir", "director").get("/entities", 200); strings.Contains(p, ent.ID) {
			t.Error("an entity director sees an entity they are no director of")
		}
		dir.link("user:dee", pOf)
		off := login("user:dee", "officer")
		off.send(reg, reg+"/attest", map[string]string{"entry_id": entry.ID})
		if e.count(`SELECT COUNT(*) FROM register_entries WHERE attested_on IS NOT NULL`) != 1 {
			t.Error("the officer did not attest")
		}
		if !regexp.MustCompile(`Attested`).MatchString(off.get(reg, 200)) {
			t.Error("not shown as attested")
		}
	}
}

// Officer and director are told apart by the permission each has of its own, never by what is missing.
func TestEntityOfficerAndDirectorAreRecognisedByTheirOwnPermission(t *testing.T) {
	perms := manifestRoles(t, ModuleEntity)
	for marker, role := range map[string]string{"entity.officer": RoleOfficer, "entity.director": RoleDirector} {
		held := perms[role]
		if !slices.Contains(held, marker) {
			t.Fatalf("%s lacks %s", role, marker)
		}
		without := slices.DeleteFunc(slices.Clone(held), func(p string) bool { return p == marker })
		if got := rolesFromPermissions(ModuleEntity, without); len(got) != 0 {
			t.Errorf("%s without %s is still %v", role, marker, got)
		}
		if got := rolesFromPermissions(ModuleEntity, []string{marker}); len(got) != 0 {
			t.Errorf("%s alone is %v", marker, got)
		}
	}
	both := append(slices.Clone(perms[RoleOfficer]), "entity.director")
	if got := rolesFromPermissions(ModuleEntity, both); !slices.Equal(got, []string{RoleOfficer, RoleDirector}) {
		t.Error(got)
	}
}
