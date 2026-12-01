package people

// Company policy pages (specs/084-policies). As elsewhere, every decision is the Service's.

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type policyRow struct {
	VersionID, Title, Due, Acked string
	Version                      int
	Overdue                      bool
}

func (u *UI) policyRow(m MyPolicy) policyRow {
	return policyRow{VersionID: m.VersionID, Title: m.Title, Version: m.Version, Due: fmtDate(m.DueDate), Acked: fmtWhen(m.AcknowledgedAt), Overdue: m.Status == AckOverdue}
}

// openPolicies are those still to be acknowledged, as the home page and the list show them.
func (u *UI) openPolicies(l []MyPolicy) []policyRow {
	var out []policyRow
	for _, m := range l {
		if m.Status != AckAcknowledged && len(out) < maxListRows {
			out = append(out, u.policyRow(m))
		}
	}
	return out
}

type policiesData struct {
	Todo, Done []policyRow
	Manage     bool
}

func (u *UI) policies(c *uiCtx) error {
	l, err := u.Svc.MyPolicies(c.r.Context(), c.a)
	if err := soft(err); err != nil {
		return err
	}
	d := policiesData{Todo: u.openPolicies(l), Manage: u.Svc.CanManagePolicies(c.a)}
	for _, m := range l {
		if m.Status == AckAcknowledged && len(d.Done) < maxListRows {
			d.Done = append(d.Done, u.policyRow(m))
		}
	}
	u.render(c.w, c.r, c, http.StatusOK, "policies.html", "nav.policies", d)
	return nil
}

type policyReadData struct {
	V                     *PolicyVersion
	Published, Due, Acked string
	CanAck, Manage        bool
}

func (u *UI) policyRead(c *uiCtx) error {
	v, err := u.Svc.GetPolicyVersion(c.r.Context(), c.a, c.r.PathValue("id"))
	if err != nil {
		return err
	}
	d := policyReadData{V: v, Published: fmtWhen(v.PublishedAt), Due: fmtDate(v.MyDueOn), Acked: fmtWhen(v.MyAckAt),
		CanAck: v.Current && (v.MyStatus == AckPending || v.MyStatus == AckOverdue), Manage: u.Svc.CanManagePolicies(c.a)}
	u.render(c.w, c.r, c, http.StatusOK, "policy.html", "nav.policies", d)
	return nil
}

func (u *UI) policyAck(c *uiCtx) error {
	id := c.r.PathValue("id")
	if c.form("confirm") != "yes" {
		return &InvalidError{Msg: u.msg("pol.ack_needed")}
	}
	// The hash is the one of the text the person was shown.
	if _, err := u.Svc.AcknowledgePolicy(c.r.Context(), c.a, id, c.form("sha256")); err != nil {
		return err
	}
	return c.redirect(withOK("/policies/versions/"+esc(id), "saved"))
}

type unitChoice struct {
	Field, ID, Label string
	Checked          bool
}

type policyForm struct {
	Action, CSRF, Title, Body string
	Everyone                  bool
	Units                     []unitChoice
	DueDays, BaseVersion      int
}

func (u *UI) policyForm(c *uiCtx, action string, v *PolicyVersion) (policyForm, error) {
	f := policyForm{Action: action, CSRF: c.ss.CSRF, DueDays: defaultDueDays} // nobody is preselected
	if v != nil {
		f.Title, f.Body, f.Everyone, f.DueDays, f.BaseVersion = v.Title, v.Body, v.Everyone, v.DueDays, v.Version
	}
	for _, g := range []struct {
		kind, field, label string
	}{{"departments", "department_id", "pol.f_department"}, {"teams", "team_id", "pol.f_team"}} {
		l, err := u.Svc.ListOrgUnits(c.r.Context(), c.a, g.kind)
		if err != nil {
			return f, err
		}
		for _, o := range l {
			ch := unitChoice{Field: g.field, ID: o.ID, Label: u.msg(g.label, o.Name)}
			if v != nil {
				ch.Checked = slices.Contains(v.TeamIDs, o.ID) || slices.Contains(v.DepartmentIDs, o.ID)
			}
			f.Units = append(f.Units, ch)
		}
	}
	return f, nil
}

func policyInput(c *uiCtx) PolicyInput {
	in := PolicyInput{Title: c.form("title"), Body: c.r.PostForm.Get("body"), Everyone: c.form("everyone") == "yes",
		TeamIDs: slices.Clone(c.r.PostForm["team_id"]), DepartmentIDs: slices.Clone(c.r.PostForm["department_id"])}
	in.BaseVersion, _ = strconv.Atoi(c.form("base_version"))
	if d := strings.TrimSpace(c.form("due_days")); d != "" {
		n, err := strconv.Atoi(d)
		if err != nil {
			n = -1 // refused by the Service with the range
		}
		in.DueDays = &n
	}
	return in
}

type policyManageData struct {
	Rows []PolicySummary
	Form policyForm
}

func (u *UI) policyManage(c *uiCtx) error {
	rows, err := u.Svc.ListPolicies(c.r.Context(), c.a)
	if err != nil {
		return err
	}
	f, err := u.policyForm(c, "/policies/manage", nil)
	if err != nil {
		return err
	}
	u.render(c.w, c.r, c, http.StatusOK, "policy_manage.html", "pol.manage", policyManageData{Rows: rows, Form: f})
	return nil
}

func (u *UI) policyCreate(c *uiCtx) error {
	v, err := u.Svc.CreatePolicy(c.r.Context(), c.a, policyInput(c))
	if err != nil {
		return err
	}
	return c.redirect(withOK("/policies/manage/"+esc(v.PolicyID), "saved"))
}

type policyVersionRow struct {
	ID, Published string
	Version       int
	Current       bool
}

type policyEditData struct {
	ID, Title string
	Archived  bool
	Versions  []policyVersionRow
	Form      policyForm
}

func (u *UI) policyEdit(c *uiCtx) error {
	id := c.r.PathValue("id")
	vs, err := u.Svc.PolicyVersions(c.r.Context(), c.a, id)
	if err != nil {
		return err
	}
	f, err := u.policyForm(c, "/policies/manage/"+esc(id), &vs[0])
	if err != nil {
		return err
	}
	d := policyEditData{ID: id, Title: vs[0].Title, Archived: vs[0].Archived, Form: f}
	for _, v := range vs {
		d.Versions = append(d.Versions, policyVersionRow{ID: v.ID, Version: v.Version, Published: fmtWhen(v.PublishedAt), Current: v.Current})
	}
	u.render(c.w, c.r, c, http.StatusOK, "policy_edit.html", "pol.manage", d)
	return nil
}

func (u *UI) policyPublish(c *uiCtx) error {
	id := c.r.PathValue("id")
	if _, err := u.Svc.PublishPolicyVersion(c.r.Context(), c.a, id, policyInput(c)); err != nil {
		return err
	}
	return c.redirect(withOK("/policies/manage/"+esc(id), "saved"))
}

func (u *UI) policyArchive(c *uiCtx) error {
	id := c.r.PathValue("id")
	if err := u.Svc.ArchivePolicy(c.r.Context(), c.a, id); err != nil {
		return err
	}
	return c.redirect(withOK("/policies/manage/"+esc(id), "saved"))
}

type policyPersonRow struct {
	ID, Name, State, Due, Acked, SHA256 string
	Title, VersionID                    string
	Required, Overdue                   bool
}

type policyReportData struct {
	R    *PolicyReport
	Rows []policyPersonRow
}

func (u *UI) policyReport(c *uiCtx) error {
	rep, err := u.Svc.PolicyCompletion(c.r.Context(), c.a, c.r.PathValue("id"))
	if err != nil {
		return err
	}
	n := u.namer(c)
	d := policyReportData{R: rep}
	for _, p := range rep.People {
		d.Rows = append(d.Rows, policyPersonRow{ID: p.PersonID, Name: n.name(p.PersonID), State: u.msg("pstatus." + p.Status), Due: fmtDate(p.DueDate),
			Acked: fmtWhen(p.AcknowledgedAt), SHA256: p.SHA256, Required: p.Required, Overdue: p.Status == AckOverdue})
	}
	u.render(c.w, c.r, c, http.StatusOK, "policy_report.html", "pol.report", d)
	return nil
}

func (u *UI) policyOverdue(c *uiCtx) error {
	l, err := u.Svc.OverduePolicies(c.r.Context(), c.a)
	if err != nil {
		return err
	}
	n := u.namer(c)
	var rows []policyPersonRow
	for _, o := range l {
		rows = append(rows, policyPersonRow{ID: o.PersonID, Name: n.name(o.PersonID), Title: o.Title, VersionID: o.VersionID, Due: fmtDate(o.DueDate)})
	}
	u.render(c.w, c.r, c, http.StatusOK, "policy_overdue.html", "pol.overdue", rows)
	return nil
}
