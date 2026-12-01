package people

// 1:1 action items as issues of the work tracker (specs/072-oneonone-action-issues). A 1:1 is
// sensitive and the tracker is read by everyone with work.read, so only what core/worklink names
// leaves this module: a title the person writes for those readers (never copied from the action
// item or the notes), the assignee's account, a due date, a priority and a random reference.

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/dodwmd/companyinacan/core/worklink"
)

// WorkTracker is the work module as the people service uses it (worklink.Client). Without one
// the tracker is not connected: action items stay in the 1:1 and are closed by hand.
type WorkTracker interface {
	Create(ctx context.Context, in worklink.CreateRequest) (*worklink.CreateResponse, error)
	Status(ctx context.Context, refs []string) (map[string]worklink.Issue, error)
}

// States of an action item's issue.
const (
	WorkLinked       = "linked"       // the tracker answered: the fields are current
	WorkPending      = "pending"      // asked for, not confirmed; asking again cannot make two
	WorkGone         = "gone"         // the tracker no longer has it
	WorkUnavailable  = "unavailable"  // the tracker did not answer
	WorkDisconnected = "disconnected" // the tracker is not connected (any more)
)

// ActionWork is the live state of the issue of an action item. Everything but State is set only
// while State is linked.
type ActionWork struct {
	State    string `json:"state"`
	Status   string `json:"status,omitempty"`
	Category string `json:"category,omitempty"`
	Priority string `json:"priority,omitempty"`
	DueDate  string `json:"due_date,omitempty"`
}

// ActionIssueInput is a request to make an issue of an action item. A nil AssigneeID or DueDate
// takes the item's own; an empty DueDate means none.
type ActionIssueInput struct {
	Title      string  `json:"title"`
	AssigneeID *string `json:"assignee_id"`
	DueDate    *string `json:"due_date"`
	Priority   string  `json:"priority"`
}

var actionPriorities = []string{"P1", "P2", "P3"}

const maxIssueTitle = 200

// What one person may ask of the tracker in a minute (the tracker's own default limit is 600 for
// the whole module).
const (
	trackerReadBurst   = 30
	trackerCreateBurst = 10
)

const actionCols = `id, meeting_id, text, assignee_id, due_date, status, work_issue_id, work_ref, held_ref, work_refused, asked_assignee, asked_due`

func scanAction(sc interface{ Scan(...any) error }, it *ActionItem) error {
	return sc.Scan(&it.ID, &it.MeetingID, &it.Text, &it.AssigneeID, &it.DueDate, &it.Status, &it.WorkIssueID, &it.workRef,
		&it.heldRef, &it.refused, &it.askedAssignee, &it.askedDue)
}

func (s *Service) action(ctx context.Context, id string) (*ActionItem, error) {
	it := &ActionItem{}
	err := scanAction(s.db.QueryRowContext(ctx, `SELECT `+actionCols+` FROM action_items WHERE id = ?`, id), it)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return it, err
}

// refreshWork asks the tracker how the issues of the items stand. The tracker is the authority on
// whether a linked item is done, so the answer is written back: it is what a follow-up list shows
// while the tracker cannot be reached. A failure to ask is a state of the items, never an error of
// the page. who is the person asking, who has their own allowance of questions. An issue the
// tracker no longer has is reported without its key: after a restore of the tracker the key may
// name another issue.
func (s *Service) refreshWork(ctx context.Context, who string, items []*ActionItem) error {
	var refs []string
	for _, it := range items {
		if it.workRef != "" {
			refs = append(refs, it.workRef)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	var found map[string]worklink.Issue
	state := WorkDisconnected
	if s.work != nil {
		var err error
		if !s.trackerReads.allow(who) {
			state = WorkUnavailable
		} else if found, err = s.work.Status(ctx, refs); err != nil {
			state = WorkUnavailable
		} else {
			state = ""
		}
	}
	for _, it := range items {
		if it.workRef == "" {
			continue
		}
		got, ok := found[it.workRef]
		// Refused: the tracker made nothing, so there is nothing to report unless it turns out
		// to have an issue after all.
		if it.refused && it.WorkIssueID == "" && !ok {
			continue
		}
		if state != "" {
			it.Work = &ActionWork{State: state}
			continue
		}
		switch {
		case !ok && it.WorkIssueID == "":
			it.Work = &ActionWork{State: WorkPending}
			continue
		case !ok || got.Gone || !issueIDRe.MatchString(got.Key):
			it.Work, it.WorkIssueID = &ActionWork{State: WorkGone}, ""
			continue
		}
		it.Work = &ActionWork{State: WorkLinked, Status: got.Status, Category: got.Category, Priority: got.Priority, DueDate: got.DueDate}
		status := "open"
		if got.Category == "done" {
			status = "done"
		}
		if status == it.Status && got.Key == it.WorkIssueID {
			continue
		}
		// An issue found for a request whose answer was lost was made with what that request asked.
		if _, err := s.db.ExecContext(ctx, `UPDATE action_items SET status = ?, work_issue_id = ?, work_refused = 0,
			assignee_id = CASE WHEN work_issue_id = '' AND asked_assignee != '' THEN asked_assignee ELSE assignee_id END,
			due_date = CASE WHEN work_issue_id = '' AND asked_assignee != '' THEN asked_due ELSE due_date END
			WHERE id = ? AND work_ref = ?`, status, got.Key, it.ID, it.workRef); err != nil {
			return err
		}
		if it.WorkIssueID == "" && it.askedAssignee != "" {
			it.AssigneeID, it.DueDate = it.askedAssignee, it.askedDue
		}
		it.Status, it.WorkIssueID = status, got.Key
	}
	return nil
}

// CreateActionIssue makes a work issue of an open action item. Either participant of the series,
// by the live reporting line. It is safe to repeat: the item gets one reference before the first
// call, and the tracker makes one issue per reference. created is false when there already was
// one.
func (s *Service) CreateActionIssue(ctx context.Context, a Actor, actionID string, in ActionIssueInput) (it *ActionItem, created bool, err error) {
	if it, err = s.action(ctx, actionID); err != nil {
		return nil, false, err
	}
	// Authorise before saying anything about the item or the tracker.
	series, _, err := s.meetingWrite(ctx, a, it.MeetingID)
	if err != nil {
		return nil, false, err
	}
	if it.workRef != "" && it.WorkIssueID != "" {
		return it, false, s.refreshWork(ctx, a.PersonID, []*ActionItem{it})
	}
	if s.work == nil {
		return nil, false, conflict("the work tracker is not connected")
	}
	if it.WorkIssueID != "" {
		return nil, false, conflict("this action item is already linked to %s", it.WorkIssueID)
	}
	if it.Status == "done" {
		return nil, false, conflict("this action item is done")
	}
	title := strings.TrimSpace(in.Title)
	if err := validText("title", title, maxIssueTitle, true); err != nil {
		return nil, false, err
	}
	if strings.ContainsFunc(title, unicode.IsControl) {
		return nil, false, invalid("title must be a single line")
	}
	assignee, due, priority := it.AssigneeID, it.DueDate, in.Priority
	if in.AssigneeID != nil {
		assignee = *in.AssigneeID
	}
	if in.DueDate != nil {
		due = *in.DueDate
	}
	if priority == "" {
		priority = "P2"
	}
	if assignee != series.ManagerID && assignee != series.ReportID {
		return nil, false, invalid("assignee_id must be the manager or the report of this series")
	}
	if due != "" {
		if err := validDate(due); err != nil {
			return nil, false, err
		}
	}
	if !slices.Contains(actionPriorities, priority) {
		return nil, false, invalid("priority must be P1, P2 or P3")
	}
	if !s.trackerCreates.allow(a.PersonID) {
		return nil, false, conflict("you have asked for many work issues in a short time: try again in a minute")
	}
	// A request that was never confirmed may have made the issue: look before asking again, so that
	// what the item records is what that issue was made with.
	if it.workRef != "" {
		asked := *it
		if err := s.refreshWork(ctx, a.PersonID, []*ActionItem{&asked}); err != nil {
			return nil, false, err
		}
		if asked.Work != nil {
			switch asked.Work.State {
			case WorkLinked:
				return &asked, false, s.auditWrite(ctx, a, "write", "meeting:"+it.MeetingID, []string{"actions", "work_issue"})
			case WorkUnavailable:
				return nil, false, worklink.ErrUnavailable
			}
		}
	}
	// A replaced manager can no longer open the 1:1, so cannot be given something from it.
	if assignee == series.ManagerID {
		var manager sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT manager_id FROM people WHERE id = ?`, series.ReportID).Scan(&manager); err != nil {
			return nil, false, err
		}
		if manager.String != series.ManagerID {
			return nil, false, conflict("the assignee is no longer the report's manager and cannot open this 1:1")
		}
	}
	var account sql.NullString
	var status Status
	if err := s.db.QueryRowContext(ctx, `SELECT sso_subject, status FROM people WHERE id = ?`, assignee).Scan(&account, &status); err != nil {
		return nil, false, err
	}
	if status == StFormer || status == StCandidate {
		return nil, false, conflict("the assignee is not a current member of staff")
	}
	if account.String == "" {
		return nil, false, conflict("the assignee has no linked account, so the tracker cannot assign the issue: HR can link one in the directory")
	}

	// The reference is stored before the call: whatever happens to the call, the next one uses it.
	if _, err := s.db.ExecContext(ctx, `UPDATE action_items SET work_ref = CASE WHEN work_ref = '' THEN ? ELSE work_ref END,
		work_refused = 0, asked_assignee = ?, asked_due = ? WHERE id = ? AND work_issue_id = ''`, newID("ref"), assignee, due, actionID); err != nil {
		return nil, false, err
	}
	if it, err = s.action(ctx, actionID); err != nil {
		return nil, false, err
	}
	if it.workRef == "" { // linked by hand in the meantime
		return nil, false, conflict("this action item changed, try again")
	}
	if err := s.auditWrite(ctx, a, "write", "meeting:"+it.MeetingID, []string{"actions", "work_issue"}); err != nil {
		return nil, false, err
	}
	res, err := s.work.Create(ctx, worklink.CreateRequest{Ref: it.workRef, Title: title, Assignee: account.String, DueDate: due, Priority: priority})
	switch {
	case errors.Is(err, worklink.ErrUnavailable):
		return nil, false, err
	case errors.Is(err, worklink.ErrNotConfigured), errors.Is(err, worklink.ErrProject), errors.Is(err, worklink.ErrRejected):
		// A definite answer: nothing was made. The reference is kept all the same.
		if _, uerr := s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE action_items SET work_refused = 1 WHERE id = ? AND work_ref = ? AND work_issue_id = ''`, actionID, it.workRef); uerr != nil {
			return nil, false, uerr
		}
		return nil, false, conflict("%s", err.Error())
	case err != nil:
		return nil, false, conflict("%s", err.Error())
	case !issueIDRe.MatchString(res.Key):
		return nil, false, worklink.ErrUnavailable
	}
	// The issue exists now: record it even if the caller has gone away.
	wctx := context.WithoutCancel(ctx)
	q, args := `UPDATE action_items SET work_issue_id = ? WHERE id = ? AND work_ref = ?`, []any{res.Key, actionID, it.workRef}
	if res.Created {
		q = `UPDATE action_items SET work_issue_id = ?, assignee_id = ?, due_date = ? WHERE id = ? AND work_ref = ?`
		args = []any{res.Key, assignee, due, actionID, it.workRef}
	}
	written, err := s.db.ExecContext(wctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	n, err := written.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if it, err = s.action(wctx, actionID); err != nil {
		return nil, false, err // erased while the tracker was working
	}
	if n == 0 {
		return nil, false, conflict("%s was made, but this action item was linked by hand meanwhile: remove that link to follow it", res.Key)
	}
	it.Work = &ActionWork{State: WorkLinked, Status: res.Status, Category: res.Category, Priority: res.Priority, DueDate: res.DueDate}
	return it, res.Created, nil
}
