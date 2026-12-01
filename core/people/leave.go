package people

import (
	"context"
	"encoding/json"
)

// defaultOffboarding is created once, only when somebody starts offboarding and no offboarding
// template exists at all, so a leaver always gets a checklist (specs/079-hire-leave). HR edits or
// replaces it like any template. Its tasks carry no machine action: ticking one grants, removes or
// changes nothing anywhere. All but the first are HR's, because a task for the manager is
// unassigned once the person is former and their reporting line has ended.
var defaultOffboarding = TemplateInput{Name: "Offboarding (default)", Kind: "offboarding", AutoStatus: string(StOffboarding), Items: []TemplateItem{
	{Title: "Agree the last working day and the handover of work, files and customers", AssigneeRole: "manager", DueOffsetDays: 0},
	{Title: "Reassign open work (tracker issues, tickets, deals)", AssigneeRole: "hr", DueOffsetDays: 3},
	{Title: "Equity: if they hold grants, record the leaving date on each (vesting does not stop by itself)", AssigneeRole: "hr", DueOffsetDays: 3},
	{Title: "Collect equipment, keys and cards", AssigneeRole: "hr", DueOffsetDays: 5},
	{Title: "Settle the final timesheets, expense claims and leave balance", AssigneeRole: "hr", DueOffsetDays: 5},
	{Title: "Mark them as former on the last day", AssigneeRole: "hr", DueOffsetDays: 7},
	{Title: "Check that accounts and access are gone, including any that are not provisioned", AssigneeRole: "hr", DueOffsetDays: 7},
}}

// ensureOffboardingTemplate creates the default inside the transaction of the status change. A
// company that has any offboarding template, automatic or not, has made its own choice.
func (s *Service) ensureOffboardingTemplate(ctx context.Context, tx *sqlTx, a Actor) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM checklist_templates WHERE kind = 'offboarding'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	items, err := json.Marshal(defaultOffboarding.Items)
	if err != nil {
		return err
	}
	id := newID("tpl")
	// OR IGNORE: a template of the other kind may already have taken the name.
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO checklist_templates (id, name, kind, auto_status, items, created_at) VALUES (?,?,?,?,?,?)`,
		id, defaultOffboarding.Name, defaultOffboarding.Kind, defaultOffboarding.AutoStatus, string(items), s.now().Unix())
	if err != nil {
		return err
	}
	if k, err := res.RowsAffected(); err != nil || k == 0 {
		return err
	}
	return s.auditIn(ctx, tx, a, "create", "template:"+id, nil)
}
