package adminui

import (
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/server/overview"
)

// The business overview (specs/053-business-overview): a few aggregate figures per module and what
// needs attention (attention.go). It is open to every signed-in person and shows each only what they
// may see: the module figures come from the modules themselves, which apply their own rules to the
// viewer.

// backupStale is how old the last database dump may be before the page says so (dumps run daily).
const backupStale = 36 * time.Hour

// maxWaiting bounds the approvals counted.
const maxWaiting = 200

// home is where sign-in lands (the root of the site): the business overview, which every signed-in
// person may open. The technical dashboard is at /dashboard.
func (s *Server) home(w http.ResponseWriter, r *http.Request, _ *sessionCtx) {
	flash := r.URL.Query().Get("flash")
	if _, ok := messagesEN[flash]; !ok || !strings.HasPrefix(flash, "flash.") {
		flash = ""
	}
	s.redirect(w, r, "/overview", flash)
}

func (s *Server) overviewRoutes() []route {
	return []route{{"GET /overview", s.authed(s.overviewPage)}}
}

// overviewLink is where a figure leads: a page of the admin UI (Href) or a page of a module's own
// UI, opened through the Apps launcher (App and Return).
type overviewLink struct{ Href, App, Return, Name, CSRF string }

type overviewRow struct {
	Label     string
	Value     string
	Amounts   []string
	Attention bool
	Link      *overviewLink
	// Module (the area) and Unknown are set in the "needs attention" list only. Unknown means the
	// source could not be read: it is never shown as nothing to do.
	Module  string
	Unknown bool
	// LinkFailed means there may be a page for the row, but which could not be told.
	LinkFailed bool
}

type overviewSection struct {
	ID, Name    string
	Unavailable bool
	At          time.Time
	Rows        []overviewRow
}

type overviewData struct {
	Attention []overviewRow
	Sections  []overviewSection
	// Failed means the modules could not be listed, or the person's rights could not be read.
	Failed bool
	// Incomplete means something that may need attention is missing from the page.
	Incomplete bool
	// NotChecked names what no source here covers, told to people who run the platform.
	NotChecked []string
}

func (s *Server) overviewRow(m overview.Module, v overview.Value, apps map[string]string, platform bool, csrf string) overviewRow {
	row := overviewRow{Label: s.msg("ov." + "fig_" + strings.ReplaceAll(v.Key, ".", "_")), Value: strconv.FormatInt(v.Count, 10), Attention: v.Attention && v.Count > 0}
	if v.Unit != "" {
		row.Value += " " + v.Unit
	}
	for _, a := range v.Amounts {
		row.Amounts = append(row.Amounts, overview.FormatMoney(a.Currency, a.Minor))
	}
	switch {
	case m.ID == "forms":
		// forms has no web page of its own: new leads are the admin UI's leads view.
		if platform && s.Leads != nil {
			row.Link = &overviewLink{Href: "/leads?status=new", Name: s.msg("nav.leads")}
		}
	case v.Path != "" && apps[m.ID] != "":
		row.Link = &overviewLink{App: m.ID, Return: v.Path, Name: apps[m.ID], CSRF: csrf}
	}
	return row
}

// backupSection reports the last database dump run, which is all can-core knows about backups: the
// off-site copy is made on the server and is checked there (can status, docs/backup-restore.md). It
// is also what the "needs attention" list says about backups.
func (s *Server) backupSection(run backup.DumpRun, err error) overviewSection {
	sec := overviewSection{ID: "backup", Name: s.msg("ov.backup")}
	row := overviewRow{Label: s.msg("ov.backup_last"), Link: &overviewLink{Href: "/status", Name: s.msg("ov.backup_status")}}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		row.Value, row.Attention = s.msg("ov.backup_none"), true
	case err != nil:
		s.Log.Warn("overview: cannot read the last dump run", "error", err)
		sec.Unavailable = true
		return sec
	default:
		at := run.At.UTC().Format("2006-01-02 15:04") + " UTC"
		switch {
		case !run.OK:
			row.Value, row.Attention = s.msg("ov.backup_failed", at), true
		case s.Now().Sub(run.At) > backupStale:
			row.Value, row.Attention = s.msg("ov.backup_stale", at), true
		case len(run.Skipped) > 0:
			skipped := make([]string, 0, len(run.Skipped))
			for _, k := range run.Skipped {
				skipped = append(skipped, k.ID)
			}
			row.Value, row.Attention = s.msg("ov.backup_skipped", at, strings.Join(skipped, ", ")), true
		case len(run.Warnings) > 0:
			row.Value, row.Attention = s.msg("ov.backup_warnings", at), true
		default:
			row.Value = s.msg("ov.backup_ok", at)
		}
	}
	sec.Rows = []overviewRow{row}
	return sec
}
