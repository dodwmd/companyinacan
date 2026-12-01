package people

import (
	"context"
	"encoding/json"
)

// defaultOffboarding is the checklist a leaver gets while the company has no offboarding template of
// its own (specs/079-hire-leave). Templates cannot be edited or deleted, so it must give way by
// itself: it is stored (a checklist names its template) under a fixed id and never as an automatic
// template, and once any other offboarding template exists, automatic or not, nobody new gets it.
// Its tasks carry no machine action: ticking one grants, removes or changes nothing anywhere. All
// but the first are HR's, because a task for the manager is unassigned once the person is former
// and their reporting line has ended.
var defaultOffboarding = TemplateInput{Name: "Offboarding (default)", Kind: "offboarding", Items: []TemplateItem{
	{Title: "Agree the last working day and the handover of work, files and customers", AssigneeRole: "manager", DueOffsetDays: 0},
	{Title: "Reassign open work (tracker issues, tickets, deals)", AssigneeRole: "hr", DueOffsetDays: 3},
	{Title: "Equity: if they hold grants, record the leaving date on each (vesting does not stop by itself)", AssigneeRole: "hr", DueOffsetDays: 3},
	{Title: "Collect equipment, keys and cards", AssigneeRole: "hr", DueOffsetDays: 5},
	{Title: "Settle the final timesheets, expense claims and leave balance", AssigneeRole: "hr", DueOffsetDays: 5},
	{Title: "Mark them as former on the last day", AssigneeRole: "hr", DueOffsetDays: 7},
	{Title: "Check that accounts and access are gone, including any that are not provisioned", AssigneeRole: "hr", DueOffsetDays: 7},
}}

const defaultOffboardingID = "tpl_default_offboarding"

// defaultOffboardingChecklist gives the person the default checklist, inside the transaction of the
// status change, unless the company has its own offboarding template or the person already has it.
func (s *Service) defaultOffboardingChecklist(ctx context.Context, tx *sqlTx, personID string, a Actor) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM checklist_templates WHERE kind = 'offboarding' AND id <> ?)
		+ (SELECT COUNT(*) FROM checklists WHERE person_id = ? AND template_id = ?)`, defaultOffboardingID, personID, defaultOffboardingID).Scan(&n); err != nil || n > 0 {
		return err
	}
	items, err := json.Marshal(defaultOffboarding.Items)
	if err != nil {
		return err
	}
	// OR IGNORE: it is there from an earlier leaver, or a template of the other kind has the name.
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO checklist_templates (id, name, kind, auto_status, items, created_at) VALUES (?,?,?,'',?,?)`,
		defaultOffboardingID, defaultOffboarding.Name, defaultOffboarding.Kind, string(items), s.now().Unix())
	if err != nil {
		return err
	}
	created, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if created > 0 {
		if err := s.auditIn(ctx, tx, a, "create", "template:"+defaultOffboardingID, nil); err != nil {
			return err
		}
	} else if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM checklist_templates WHERE id = ?`, defaultOffboardingID).Scan(&n); err != nil || n == 0 {
		return err
	}
	_, err = s.instantiate(ctx, tx, personID, defaultOffboardingID, s.today(), a.auditID())
	return err
}
