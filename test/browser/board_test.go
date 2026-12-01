//go:build browser

package browser

// The board and entity web UI (specs/075-board-entity-ui) in a real browser. can-board is not part
// of the Compose stack, so this serves the UI in this process, on an empty database, over plain http.
// What it adds to core/board's own tests is the browser's part: forms, validation, textarea line
// ends, the strict CSP, same-origin headers, cookies and the phone layout.

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/dodwmd/companyinacan/core/board"
)

const (
	brdSecretary = "browser-board-secretary-token"
	brdOfficer   = "browser-board-officer-token"
	brdDirector1 = "browser-board-director-1-token"
	brdDirector2 = "browser-board-director-2-token"
	brdPerson1   = "pers_0000000000000000000b0001"
	brdPerson2   = "pers_0000000000000000000b0002"
)

type brdAuth map[string]board.Principal

func (m brdAuth) Authenticate(r *http.Request) (*board.Principal, error) {
	p, ok := m[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		return nil, board.ErrUnauthenticated
	}
	return &p, nil
}

func boardServer(t *testing.T) string {
	t.Helper()
	kr, err := board.ParseKeyring("k1 " + strings.Repeat("0123456789abcdef", 4) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := board.Open(filepath.Join(t.TempDir(), "board.db"), board.Options{Keyring: kr})
	if err != nil {
		t.Fatal(err)
	}
	ui := &board.UI{Svc: svc, Log: slog.New(slog.DiscardHandler), Auth: brdAuth{
		brdSecretary: {Subject: "sec", Roles: []string{board.RoleSecretary}},
		brdOfficer:   {Subject: "off", Roles: []string{board.RoleOfficer}},
		brdDirector1: {Subject: "d1", Roles: []string{board.RoleDirector}, PersonID: brdPerson1},
		brdDirector2: {Subject: "d2", Roles: []string{board.RoleDirector}, PersonID: brdPerson2},
	}}
	srv := httptest.NewServer(ui.Handler())
	t.Cleanup(func() { srv.Close(); _ = svc.Close() })
	return srv.URL
}

func TestBoardEntityUI(t *testing.T) {
	for _, vp := range viewports {
		t.Run(vp.Name, func(t *testing.T) { boardFlow(t, vp) })
	}
}

func boardFlow(t *testing.T, vp viewport) {
	base := boardServer(t)
	signIn := func(token string) *session {
		s := newSession(t, vp)
		s.goTo(base + "/login")
		s.fill(`input[name="token"]`, token)
		s.submit("/login")
		if s.path() != "/" {
			t.Fatalf("sign-in failed: %.300s", s.text())
		}
		return s
	}
	// in is a field of the form with this action
	in := func(action, name string) string { return `form[action="` + action + `"] [name="` + name + `"]` }
	today := time.Now().UTC().Format("2006-01-02")
	sec, off := signIn(brdSecretary), signIn(brdOfficer)

	// ---- a company, its register and a filing marked done
	sec.goTo(base + "/entities")
	sec.fill(in("/entities", "name"), "Browser Holdings Averyveryveryverylongcompanyname Pty Ltd")
	sec.fill(in("/entities", "registration_number"), "ACN 000 111 222")
	sec.submit("/entities")
	sec.has("Entity created.")
	ent := sec.path()
	sec.fill(in(ent+"/contacts", "address"), "1 Example Street\nSydney")
	sec.fill(in(ent+"/contacts", "effective_from"), "2026-01-01")
	sec.submit(ent + "/contacts")
	sec.has("Contact record added.", "1 Example Street")

	reg := ent + "/registers/directors"
	sec.goTo(base + reg)
	sec.fill(in(reg, "party_ref"), brdPerson1)
	sec.fill(in(reg, "effective_on"), "2026-02-01")
	sec.fill(in(reg, "detail_name"), "Dana Director")
	// the page also has a GET form with this address (the as-of filter): the step-up is on the post one
	post := `form[method="post"][action="` + reg + `"] `
	sec.run(chromedp.Click(chromedp.CSS(post + `input[name="confirm"]`)))
	sec.fill(post+`input[name="token"]`, brdSecretary)
	sec.click(post + `button`)
	sec.has("Register entry recorded.", "Dana Director", "Not attested")
	off.goTo(base + reg)
	stepUp(off, reg+"/attest", brdOfficer)
	off.has("Entry attested.")

	sec.goTo(base + ent + "/filings")
	sec.fill(in(ent+"/obligations", "name"), "Annual statement")
	sec.fill(in(ent+"/obligations", "first_due_on"), "2026-01-31")
	sec.submit(ent + "/obligations")
	sec.has("Obligation added.", "Overdue")
	off.goTo(base + "/filings")
	off.click(`a[href^="` + ent + `/filings/"]`)
	filing := off.path()
	off.fill(in(filing, "doc_ref"), "files/receipt-1")
	stepUp(off, filing, brdOfficer)
	off.has("Filing recorded.", "files/receipt-1", "31 Jan 2027")

	// ---- a board, a meeting, a vote and minutes
	sec.goTo(base + "/bodies")
	sec.fill(in("/bodies", "name"), "Board of Directors")
	sec.submit("/bodies")
	body := sec.path()
	for i, p := range []string{brdPerson1, brdPerson2} {
		sec.fill(in(body+"/members", "person_id"), p)
		sec.fill(in(body+"/members", "role"), []string{"chair", "member"}[i])
		sec.submit(body + "/members")
		sec.has("Term started.")
	}
	sec.fill(in(body+"/meetings", "title"), "Browser meeting")
	sec.fill(in(body+"/meetings", "starts_on"), today)
	sec.submit(body + "/meetings")
	meeting := sec.path()
	for _, p := range []string{brdPerson1, brdPerson2} {
		sec.fill(in(meeting+"/attendance", "person_id"), p)
		sec.submit(meeting + "/attendance")
		sec.has("Attendance recorded.")
	}
	sec.goTo(base + body)
	sec.fill(in(body+"/resolutions", "title"), "Approve the budget")
	sec.fill(in(body+"/resolutions", "text"), "RESOLVED:\nthe budget is approved.")
	sec.fill(in(body+"/resolutions", "meeting_id"), strings.TrimPrefix(meeting, "/meetings/"))
	sec.submit(body + "/resolutions")
	sec.has("Resolution drafted.", "the budget is approved.")
	res := sec.path()
	sec.submit(res + "/propose")
	sec.submit(res + "/open-vote")
	sec.has("Voting is open.")

	directors := []*session{signIn(brdDirector1), signIn(brdDirector2)}
	for i, d := range directors {
		d.goTo(base + res)
		d.run(chromedp.Click(chromedp.CSS(`form[action="` + res + `/vote"] #v_for`)))
		stepUp(d, res+"/vote", []string{brdDirector1, brdDirector2}[i])
		d.has("Your vote was recorded.")
	}
	sec.goTo(base + res)
	stepUp(sec, res+"/close", brdSecretary)
	sec.has("Voting closed.", "Passed")

	sec.goTo(base + meeting)
	sec.submit(meeting + "/status")
	sec.fill(in(meeting+"/minutes", "content"), "Present: both directors.\nThe budget was approved.")
	sec.submit(meeting + "/minutes")
	sec.has("Draft minutes saved.")
	minutes := sec.path()
	d := directors[1]
	d.goTo(base + minutes)
	d.has("The budget was approved.")
	stepUp(d, minutes+"/approve", brdDirector2)
	d.has("Minutes approved.")

	// every page the secretary can reach by following links
	sec.goTo(base + "/")
	sec.crawl(base+"/", 20, skipCrawl)
}
