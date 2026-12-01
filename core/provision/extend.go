package provision

// A person can leave again while the leaver of an earlier time is still live, or be given access
// back (by hand, and linked) while one runs. That run is never cancelled, replaced or put back:
// it is given the removal steps it does not have, so access can only go sooner and more of it.

import (
	"context"
	"database/sql"
	"errors"
)

// removal identifies what a leaver step takes away.
type removal struct{ op, connector, arg string }

func removalOf(op, connector, arg string) removal {
	if arg == argUnlinked {
		arg = ""
	}
	return removal{op, connector, arg}
}

// stillPlanned are the removals a run has yet to make. A dead or rejected step counts (a person
// retries it), except for a new offboarding, which tries again by itself.
func stillPlanned(rows []stepRow, newOffboarding bool) map[removal]bool {
	out := map[removal]bool{}
	for _, s := range rows {
		switch s.State {
		case StepDead, StepRejected:
			if newOffboarding {
				continue
			}
		case StepPending, StepRunning, StepAwaiting:
		default:
			continue
		}
		out[removalOf(s.Op, s.Connector, s.Arg)] = true
	}
	return out
}

// accessUncovered reports whether an account or group is on record that nothing planned removes.
func (e *Engine) accessUncovered(ctx context.Context, party string, planned map[removal]bool) (bool, error) {
	accts, err := e.Store.activeAccounts(ctx, party)
	if err != nil {
		return false, err
	}
	applied, err := e.Store.appliedGroups(ctx, party)
	if err != nil {
		return false, err
	}
	for _, c := range e.Conns.Names() {
		if planned[removal{opDisableAccount, c, ""}] {
			continue
		}
		if _, ok := accts[c]; ok {
			return true, nil
		}
		for _, g := range applied[c] {
			if !planned[removal{opRemoveGroup, c, g}] {
				return true, nil
			}
		}
	}
	return false, nil
}

// extendLeaver appends to a live leaver the removal steps it does not have. A new offboarding gets
// every step again that the run has already finished with; any other trigger only what covers an
// account or group on record. finished reports that the run closed before it could be extended.
func (e *Engine) extendLeaver(ctx context.Context, id string, req StartRequest) (finished bool, err error) {
	run, rows, err := e.Store.getRunRows(ctx, id)
	if err != nil || run.DryRun || req.DryRun || e.Policy.DryRun {
		return false, err
	}
	if !req.newOffboarding {
		// nothing uncovered: no need to ask the directory anything
		if more, err := e.accessUncovered(ctx, run.PartyID, stillPlanned(rows, false)); err != nil || !more {
			return false, err
		}
	}
	_, in, plan, _, err := e.buildPlan(ctx, req)
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		return false, nil // the directory does not say they are leaving: the run stays as released
	}
	if err != nil {
		return false, err
	}
	err = e.Store.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// everything about the run is read again here: it may have been released or finished
		var state, date string
		var urgent bool
		if err := tx.QueryRowContext(ctx, `SELECT state, urgent, effective_date FROM runs WHERE id=?`, id).Scan(&state, &urgent, &date); err != nil {
			return err
		}
		if terminalRun(state) {
			finished = true
			return nil
		}
		now, last, err := stepsIn(ctx, tx, id)
		if err != nil {
			return err
		}
		planned := stillPlanned(now, req.newOffboarding)
		disabling := map[string]bool{}
		added := 0
		for _, s := range plan {
			k := removalOf(s.Op, s.Connector, s.Arg)
			_, active := in.Accounts[s.Connector]
			want := false
			switch s.Op {
			case opDisableAccount:
				want = req.newOffboarding || active
				disabling[s.Connector] = want && !planned[k]
			case opRemoveGroup:
				want = true
			case opRevokeCore:
				want = req.newOffboarding
			case opDeleteAccount:
				want = disabling[s.Connector]
			}
			if !want || planned[k] {
				continue
			}
			// never later than the date the run already has
			if d, err := e.dayStart(date); date != "" && err == nil {
				if s.Op == opDeleteAccount {
					s.notBefore = min(s.notBefore, d.AddDate(0, 0, e.Policy.DeleteAfterDays).Unix())
				} else {
					s.notBefore = min(s.notBefore, d.Unix())
				}
			}
			if urgent && s.Op != opDeleteAccount {
				s.notBefore = 0
			}
			added++
			if _, err := tx.ExecContext(ctx, `INSERT INTO steps(run_id,ord,op,connector,arg,state,sensitive,optional,comp_op,not_before) VALUES (?,?,?,?,?,?,?,?,?,?)`,
				id, last+added, s.Op, s.Connector, s.Arg, StepPending, b2i(s.Sensitive), b2i(s.Optional), s.CompOp, s.notBefore); err != nil {
				return err
			}
		}
		if added == 0 {
			return nil
		}
		// whoever asked may not approve what the run does; an initiator it already has stays
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET initiator=CASE WHEN initiator='' THEN ? ELSE initiator END,
			state=CASE state WHEN 'scheduled' THEN 'pending' ELSE state END, wake_at=0, updated_at=? WHERE id=?`, req.Initiator, e.now().Unix(), id); err != nil {
			return err
		}
		e.kick()
		return e.Store.audit(ctx, tx, firstNonEmpty(req.Initiator, "event:"+req.Trigger), "run.extend", id, map[string]any{"steps": added})
	})
	return finished, err
}

// stepsIn reads a run's steps inside tx and returns the highest step number.
func stepsIn(ctx context.Context, tx *sql.Tx, id string) ([]stepRow, int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+stepCols+` FROM steps WHERE run_id=? ORDER BY ord`, id)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []stepRow
	last := 0
	for rows.Next() {
		s, err := scanStep(rows)
		if err != nil {
			return nil, 0, err
		}
		out, last = append(out, s), s.Ord
	}
	return out, last, rows.Err()
}
