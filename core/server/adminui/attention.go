package adminui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/server/modmgr"
	"github.com/dodwmd/companyinacan/core/server/overview"
	"github.com/dodwmd/companyinacan/core/server/rbac"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// The "needs attention" list of the overview (specs/073-attention-list). Each person gets only what
// they may see and can act on. It is computed on page load from what can-core and the modules already
// know: nothing is stored and nothing runs in the background. Every source is read under a time
// limit, and one that cannot be read is listed as unknown.

const (
	// attentionTimeout bounds each source can-core reads itself; the module figures get one second
	// more than a module gets to answer.
	attentionTimeout = 2 * time.Second
	moduleTimeout    = overview.DefaultTimeout + time.Second
	// attentionSlots is how many reads of one source may be in flight: a read that ignores its time
	// limit holds one until it returns, so a stuck source cannot pile up goroutines.
	attentionSlots = 8
	// reconcileStale is how long without a reconcile (it runs every 30 seconds by default, and one
	// apply takes at most modmgr.ApplyTimeout) before the list says so.
	reconcileStale = time.Hour
	diskFull       = 85 // percent
	certDays       = 14
)

// bounded runs f for at most limit. f must hand back its result and write nothing the caller reads,
// as it may still be running when bounded has given up on it.
func bounded[T any](ctx context.Context, s *Server, source string, limit time.Duration, f func(context.Context) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	v, _ := s.attnSlots.LoadOrStore(source, make(chan struct{}, attentionSlots))
	slot := v.(chan struct{})
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-slot }()
		defer func() { // outside the request's goroutine a panic would end can-core
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		v, err := f(ctx)
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

// viewer is who the page is built for.
type viewer struct {
	subject, csrf string
	// view is platform.view; operate is view and platform.operate (what the pages behind the
	// platform's items need); mail is notifications.admin and platform.operate (see and resend).
	view, operate, mail bool
	// hooks is platform.webhooks.
	hooks bool
}

// check is one source of the list that can-core reads itself.
type check struct {
	source, area string
	link         *overviewLink
	run          func(context.Context) ([]overviewRow, error)
}

type moduleData struct {
	modules []overview.Module
	apps    map[string]string // names of the modules whose web UI the person can open
	// appsFailed means the apps could not be listed, so a missing name says nothing.
	appsFailed bool
}

type dumpRead struct {
	run backup.DumpRun
	err error
}

func (s *Server) item(area, label, value, href, name string) overviewRow {
	return overviewRow{Module: area, Label: label, Value: value, Attention: true, Link: &overviewLink{Href: href, Name: name}}
}

func (s *Server) unknown(area string, link *overviewLink) overviewRow {
	return overviewRow{Module: area, Label: area, Value: s.msg("att.unknown"), Unknown: true, Link: link}
}

func (s *Server) statusLink() *overviewLink {
	return &overviewLink{Href: "/status", Name: s.msg("ov.backup_status")}
}

func (s *Server) overviewPage(w http.ResponseWriter, r *http.Request, sc *sessionCtx) {
	ctx := r.Context()
	d := overviewData{}
	v := viewer{subject: subjectOf(sc), csrf: sc.Session.CSRF}
	// A part that cannot be read is said to be unavailable, never left out as if there were nothing.
	if err := s.rights(r, sc, &v); err != nil {
		s.Log.Error("overview: cannot read the person's rights", "error", err)
		d.Failed = true
		d.Attention = append(d.Attention, s.unknown(s.msg("att.platform"), nil))
	}

	// The last dump run is read once, for its section and for the list.
	var dump *dumpRead
	if v.view && s.Mod != nil && s.Mod.LastDump != nil {
		last := s.Mod.LastDump
		read, err := bounded(ctx, s, "dump", attentionTimeout, func(context.Context) (dumpRead, error) {
			run, err := last()
			return dumpRead{run, err}, nil
		})
		if err != nil {
			read.err = err
		}
		dump = &read
	}

	checks := s.checks(v, dump)
	results := make([]chan []overviewRow, len(checks))
	for i, c := range checks {
		results[i] = make(chan []overviewRow, 1)
		go func() {
			rows, err := bounded(ctx, s, c.source, attentionTimeout, c.run)
			if err != nil {
				s.Log.Warn("overview: cannot check", "source", c.source, "error", err)
				rows = []overviewRow{s.unknown(c.area, c.link)}
			}
			results[i] <- rows
		}()
	}

	if s.Approvals != nil {
		sec, rows := s.approvalSection(ctx, v)
		d.Sections = append(d.Sections, sec)
		d.Attention = append(d.Attention, rows...)
	}
	for _, ch := range results {
		d.Attention = append(d.Attention, <-ch...)
	}

	// The collection honours the context and limits the calls to each module itself, so it is not
	// put in the slots of bounded, where a slow module would hold up other people's pages.
	mctx, cancel := context.WithTimeout(ctx, moduleTimeout)
	got, err := s.collectModules(mctx, v.subject)
	cancel()
	if err != nil {
		s.Log.Error("overview failed", "error", err)
		d.Failed = true
		d.Attention = append(d.Attention, s.unknown(s.msg("att.modules"), nil))
	}
	partial := false // an answer left out a figure this person should have had
	for _, m := range got.modules {
		sec := overviewSection{ID: m.ID, Name: m.Name, Unavailable: m.Unavailable || (len(m.Values) == 0 && len(m.Missing) > 0), At: m.At}
		for _, val := range m.Values {
			sec.Rows = append(sec.Rows, s.moduleRow(m, val, got, v))
		}
		partial = partial || len(m.Missing) > 0
		d.Sections = append(d.Sections, sec)
		d.Attention = append(d.Attention, s.moduleAttention(m, got, v)...)
	}

	if dump != nil {
		d.Sections = append(d.Sections, s.backupSection(dump.run, dump.err))
	}

	d.Incomplete = d.Failed || partial || s.figuresMissing(ctx)
	for _, sec := range d.Sections {
		d.Incomplete = d.Incomplete || sec.Unavailable
	}
	for _, row := range d.Attention {
		d.Incomplete = d.Incomplete || row.Unknown
	}
	if v.operate {
		d.NotChecked = s.notChecked()
	}
	s.render(w, r, http.StatusOK, "overview.html", s.page(r, sc, "overview", s.msg("ov.title"), d))
}

// rights fills in what the person may do on the platform; on an error they get none of it.
func (s *Server) rights(r *http.Request, sc *sessionCtx, v *viewer) error {
	ctx, cancel := context.WithTimeout(r.Context(), attentionTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	var held [4]bool
	for i, p := range []string{rbac.PermView, rbac.PermOperate, rbac.PermNotifyAdmin, rbac.PermWebhooks} {
		ok, err := s.allowed(r, sc, p)
		if err != nil {
			return err
		}
		held[i] = ok
	}
	v.view, v.operate, v.mail, v.hooks = held[0], held[0] && held[1], held[1] && held[2], held[3]
	return nil
}

// approvalSection counts what waits for this person's decision, which they can by definition act on.
func (s *Server) approvalSection(ctx context.Context, v viewer) (overviewSection, []overviewRow) {
	sec := overviewSection{ID: "approvals", Name: s.msg("nav.approvals")}
	link := &overviewLink{Href: "/approvals", Name: s.msg("nav.approvals")}
	n, err := bounded(ctx, s, "approvals", attentionTimeout, func(ctx context.Context) (int, error) {
		waiting, err := s.Approvals.Waiting(ctx, v.subject, maxWaiting)
		return len(waiting), err
	})
	if err != nil {
		s.Log.Error("overview: cannot read approvals", "error", err)
		sec.Unavailable = true
		return sec, []overviewRow{s.unknown(sec.Name, link)}
	}
	count := strconv.Itoa(n)
	if n >= maxWaiting {
		count += "+"
	}
	row := overviewRow{Label: s.msg("ov.approvals"), Value: count, Attention: n > 0, Link: link}
	sec.Rows = []overviewRow{row}
	if !row.Attention {
		return sec, nil
	}
	row.Module = sec.Name
	return sec, []overviewRow{row}
}

// checks are the platform sources this person can act on.
func (s *Server) checks(v viewer, dump *dumpRead) []check {
	var out []check
	if v.operate {
		health := check{source: "health", area: s.msg("att.health"), link: &overviewLink{Href: "/modules", Name: s.msg("nav.modules")}, run: s.recordedFailures}
		if s.Mod != nil {
			health.link, health.run = s.statusLink(), s.statusItems
			out = append(out,
				check{source: "backups", area: s.msg("ov.backup"), link: s.statusLink(), run: func(context.Context) ([]overviewRow, error) { return s.backupItems(dump) }},
				check{source: "upgrades", area: s.msg("att.upgrades"), link: &overviewLink{Href: "/catalogue", Name: s.msg("att.upgrades")}, run: s.heldUpgrades})
		}
		out = append(out, health, check{source: "events", area: s.msg("att.events"), link: &overviewLink{Href: "/events", Name: s.msg("nav.events")}, run: s.deadEvents})
	}
	if v.hooks && s.Webhooks != nil {
		out = append(out, check{source: "webhooks", area: s.msg("att.webhooks"), link: &overviewLink{Href: webhooksPath, Name: s.msg("att.webhooks")}, run: s.disabledWebhooks})
	}
	if v.mail && s.Email != nil {
		out = append(out, check{source: "email", area: s.msg("att.email"), link: &overviewLink{Href: "/email", Name: s.msg("att.email")}, run: s.stuckEmail})
	}
	return out
}

// backupItems is what the last dump run adds to the list; nil dump means dumps are off.
func (s *Server) backupItems(dump *dumpRead) ([]overviewRow, error) {
	area := s.msg("ov.backup")
	if dump == nil {
		return []overviewRow{s.item(area, area, s.msg("att.dumps_off"), "/status", s.msg("ov.backup_status"))}, nil
	}
	sec := s.backupSection(dump.run, dump.err)
	if sec.Unavailable {
		return nil, dump.err
	}
	var out []overviewRow
	for _, row := range sec.Rows {
		if row.Attention {
			row.Module = area
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *Server) heldUpgrades(ctx context.Context) ([]overviewRow, error) {
	pending, err := s.Mod.PendingUpgrades(ctx)
	if err != nil {
		return nil, err
	}
	var out []overviewRow
	area := s.msg("att.upgrades")
	for _, p := range pending {
		out = append(out, s.item(area, s.msg("att.upgrade_held", p.Module), s.msg("ov.badge"), "/catalogue", area))
	}
	return out, nil
}

// statusItems reports what module management's status knows: failed or unready modules, the last
// reconcile, disk space and certificates. A reader that does not exist is named under "not
// checked"; one that failed is unknown.
func (s *Server) statusItems(ctx context.Context) ([]overviewRow, error) {
	mod := *s.Mod
	mod.LastDump = nil // read once, by the backup check: a stuck dump record does not hide the rest
	h, err := mod.Status(ctx)
	if err != nil {
		return nil, err
	}
	var out []overviewRow
	area, server, certs := s.msg("att.health"), s.msg("att.server"), s.msg("att.certificates")
	status := s.msg("ov.backup_status")
	for _, m := range h.Modules {
		label, href := s.msg("att.module_failed", m.ID), "/catalogue/"+m.ID
		switch {
		case m.State == store.StateFailed:
			out = append(out, s.item(area, label, s.msg("att.module_failed_v"), href, area))
		case upgradeFailed(m.State, m.LastError):
			out = append(out, s.item(area, label, s.msg("att.module_upgrade_v"), href, area))
		case m.State == store.StateEnabled && m.Ready == modmgr.ReadyNo:
			out = append(out, s.item(area, label, s.msg("att.module_unready_v"), href, area))
		case m.State == store.StateEnabled && m.Ready == modmgr.ReadyUnknown:
			row := s.unknown(area, &overviewLink{Href: href, Name: area})
			row.Label = label
			out = append(out, row)
		}
	}
	if rec := h.Reconcile; rec == nil {
		// No run has finished. That is as it should be only while there is nothing to apply.
		if !s.noCompany(ctx) {
			row := s.unknown(server, s.statusLink())
			row.Label = s.msg("att.reconcile")
			out = append(out, row)
		}
	} else {
		switch {
		case !rec.OK:
			out = append(out, s.item(server, s.msg("att.reconcile"), s.msg("att.reconcile_failed"), "/status", status))
		case s.Now().Sub(rec.At) > reconcileStale:
			out = append(out, s.item(server, s.msg("att.reconcile"), s.msg("att.reconcile_stale", rec.At.UTC().Format("2006-01-02 15:04")+" UTC"), "/status", status))
		}
	}
	if s.Mod.Disk != nil {
		if h.DiskNote != "" {
			out = append(out, s.unknown(server, s.statusLink()))
		}
		for _, disk := range h.Disk {
			if disk.UsedPercent >= diskFull {
				out = append(out, s.item(server, s.msg("att.disk", disk.Name), s.msg("att.disk_full", disk.UsedPercent), "/status", status))
			}
		}
	}
	if s.Mod.Ingress != nil {
		if h.CertsNote != "" {
			out = append(out, s.unknown(certs, s.statusLink()))
		}
		for _, c := range h.Certs {
			label := s.msg("att.cert", c.Host)
			switch {
			case c.State == "failed":
				out = append(out, s.item(certs, label, s.msg("att.cert_failed"), "/status", status))
			case c.State == "valid" && c.DaysLeft < certDays:
				out = append(out, s.item(certs, label, s.msg("att.cert_expiring", c.DaysLeft), "/status", status))
			case c.State != "valid" && c.State != "pending":
				row := s.unknown(certs, s.statusLink())
				row.Label = label
				out = append(out, row)
			}
		}
	}
	return out, nil
}

// upgradeFailed reports a running module whose last upgrade failed: the previous release is still
// enabled and only the error says so (as `can-core modules problems` reads it).
func upgradeFailed(state, lastError string) bool {
	return state == store.StateEnabled && lastError != ""
}

// noCompany reports that there is no company.yaml, so nothing to reconcile. One that cannot be read
// is not known to be absent.
func (s *Server) noCompany(ctx context.Context) bool {
	if s.Mod.Company == nil {
		return false
	}
	_, err := s.Mod.Company.Get(ctx)
	return errors.Is(err, modmgr.ErrNoCompany)
}

// recordedFailures is the module health without module management: the recorded state.
func (s *Server) recordedFailures(ctx context.Context) ([]overviewRow, error) {
	ms, err := s.DB.ListModules(ctx)
	if err != nil {
		return nil, err
	}
	var out []overviewRow
	area := s.msg("att.health")
	for _, m := range ms {
		value := ""
		switch {
		case m.State == store.StateFailed:
			value = s.msg("att.module_failed_v")
		case upgradeFailed(m.State, m.LastError):
			value = s.msg("att.module_upgrade_v")
		default:
			continue
		}
		out = append(out, s.item(area, s.msg("att.module_failed", m.ID), value, "/modules/"+m.ID, area))
	}
	return out, nil
}

func (s *Server) deadEvents(ctx context.Context) ([]overviewRow, error) {
	n, newest, err := s.DB.DeadDeliveries(ctx)
	if err != nil || n == 0 {
		return nil, err
	}
	// The event list shows only the newest deliveries, so the link goes to a given-up one itself.
	area := s.msg("att.events")
	return []overviewRow{s.item(area, s.msg("att.events_dead"), strconv.Itoa(n), "/events/"+strconv.FormatInt(newest, 10), area)}, nil
}

func (s *Server) stuckEmail(ctx context.Context) ([]overviewRow, error) {
	dead, pending, err := s.Email.Stuck(ctx)
	if err != nil {
		return nil, err
	}
	var out []overviewRow
	area := s.msg("att.email")
	if dead > 0 {
		// Every one of them is on this view; the page of all mail shows only the newest.
		out = append(out, s.item(area, s.msg("att.email_dead"), strconv.Itoa(dead), emailDeadPath, area))
	}
	if _, problem := s.Email.RelayStatus(); problem != "" && pending > 0 {
		out = append(out, s.item(area, s.msg("att.email_relay"), strconv.Itoa(pending), "/email", area))
	}
	return out, nil
}

func (s *Server) collectModules(ctx context.Context, subject string) (moduleData, error) {
	d := moduleData{apps: map[string]string{}}
	if s.Overview == nil {
		return d, nil
	}
	if s.Tickets != nil {
		list, err := s.Tickets.Apps(ctx, subject)
		if err != nil { // only the links are lost
			s.Log.Error("overview: cannot list the apps", "error", err)
			d.appsFailed = true
		}
		for _, a := range list {
			d.apps[a.ID] = a.Name
		}
	}
	var err error
	d.modules, err = s.Overview.Collect(ctx, subject)
	return d, err
}

// moduleRow is a module's figure as a row; a link that could not be looked up is said to be so.
func (s *Server) moduleRow(m overview.Module, val overview.Value, d moduleData, v viewer) overviewRow {
	row := s.overviewRow(m, val, d.apps, v.view, v.csrf)
	row.LinkFailed = row.Link == nil && d.appsFailed && m.ID != "forms" && val.Path != ""
	return row
}

// moduleAttention is what one module adds to the person's list.
func (s *Server) moduleAttention(m overview.Module, d moduleData, v viewer) []overviewRow {
	// Leads are worked in the admin UI; everything else needs the module's own permissions.
	can := func(f overview.Figure) bool {
		if f.Module == "forms" {
			return v.operate && s.Leads != nil
		}
		return f.ActionableBy(m.Permissions)
	}
	unknown := func(f overview.Figure) overviewRow {
		of := s.moduleRow(m, overview.Value{Figure: f}, d, v)
		if v.operate && s.Mod != nil {
			of.Link, of.LinkFailed = s.statusLink(), false
		}
		row := s.unknown(m.Name, of.Link)
		row.LinkFailed = of.LinkFailed
		return row
	}
	if m.Unavailable {
		for _, f := range overview.Figures {
			// With the person's permissions unread, what they could act on cannot be told. Leads do
			// not depend on them.
			if f.Module != m.ID || !f.Attention || ((m.Permissions != nil || f.Module == "forms") && !can(f)) {
				continue
			}
			return []overviewRow{unknown(f)}
		}
		return nil
	}
	var out []overviewRow
	for _, val := range m.Values {
		row := s.moduleRow(m, val, d, v)
		if row.Attention && !val.Blocked && can(val.Figure) {
			row.Module = m.Name
			out = append(out, row)
		}
	}
	if i := slices.IndexFunc(m.Missing, can); i >= 0 {
		out = append(out, unknown(m.Missing[i]))
	}
	return out
}

// figuresMissing reports a failed module that has things to attend to: it is not asked, and who
// had a right in it can no longer be told, so everyone is told only that something is missing.
func (s *Server) figuresMissing(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, attentionTimeout)
	defer cancel()
	ms, err := s.DB.ListModules(ctx)
	if err != nil {
		s.Log.Error("overview: cannot list the modules", "error", err)
		return true
	}
	return slices.ContainsFunc(ms, func(m store.Module) bool {
		return m.State == store.StateFailed && slices.ContainsFunc(overview.Figures, func(f overview.Figure) bool { return f.Module == m.ID && f.Attention })
	})
}

// notChecked is what the list cannot report in this installation.
func (s *Server) notChecked() []string {
	keys := []string{"att.nc_offsite", "att.nc_wrapped", "att.nc_domains"}
	if s.Mod == nil {
		keys = append(keys, "att.nc_management")
	}
	if s.Mod == nil || s.Mod.Ingress == nil {
		keys = append(keys, "att.nc_certs")
	}
	if s.Mod == nil || s.Mod.Probe == nil {
		keys = append(keys, "att.nc_pods")
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = s.msg(k)
	}
	return out
}
