package equity

// The equity of people who leave (specs/080-equity-leavers). The people module's events say who is
// leaving or has left. They are only ever written to the leavers tables: nothing here, and nothing an
// event starts, terminates, forfeits or changes the vesting of a grant. An authorised person is shown
// what would vest and lapse at the leaving date, and records the termination grant by grant, through the
// same path and the same rules as POST /v1/grants/{id}/terminate.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
)

// Events of the people module that equity hears (manifest `subscribes`).
const (
	evStatusChanged = "person.status_changed.v1"
	evOffboarded    = "person.offboarded.v1"
	evPersonErased  = "person.erased.v1"
	peopleSource    = "people"
)

// States of a leaver.
const (
	LeaverLeaving = "leaving" // offboarding; the last day is not known yet
	LeaverLeft    = "left"
	LeaverStayed  = "stayed" // offboarding called off, or rehired
	LeaverErased  = "erased" // erased in the directory: no date is kept
)

// What the person looking at a grant of a leaver can do about it.
const (
	LeaverTerminate        = "terminate"          // record the termination on the date shown
	LeaverActivateOrCancel = "activate_or_cancel" // approved, not accepted yet: it cannot be terminated
	LeaverCancel           = "cancel"             // never in force, or leaving before vesting starts
	LeaverCorrect          = "correct"            // too far back to record: cancel and re-grant
	LeaverEnterDate        = "enter_date"         // no leaving date to compute with
	LeaverRecorded         = "recorded"           // a termination is on record already
)

// Warnings about a grant of a leaver.
const (
	WarnPendingExercise = "pending_exercise"
	WarnExercisedUnvest = "exercised_exceeds_vested" // exercised or requested more than vested by the date
	WarnDeadlinePassed  = "deadline_passed"
	WarnFutureDate      = "future_date"
	WarnAcceleration    = "acceleration_after_leaving"
	WarnDateDiffers     = "date_differs"     // the recorded date is not the directory's
	WarnStayed          = "recorded_stayed"  // a termination is on record, and the person stayed
	WarnBeforeVestStart = "before_vesting"   // leaving before vesting starts
	WarnSAR             = "sar_not_modelled" // SAR settlement is not modelled
	WarnPaidExercise    = "paid_exercise"    // paid, not issued: for cause and cancelling are refused
)

const maxLeavers = 200

// LeaverGrant is one grant of a leaver, with what the leaving date would mean for it. The figures
// are for a termination that is not for cause; ForCauseForfeits is what one for cause would take.
type LeaverGrant struct {
	GrantID       string `json:"grant_id"`
	EntityID      string `json:"entity_id"`
	StakeholderID string `json:"stakeholder_id"`
	Type          string `json:"type"`
	Status        string `json:"status"`
	Action        string `json:"action"`
	GrantDate     string `json:"grant_date"`
	VestStart     string `json:"vesting_start"`
	Quantity      Qty    `json:"quantity"`
	Exercised     Qty    `json:"exercised"`
	Reserved      Qty    `json:"reserved"` // in open exercise requests
	// PaidUnissued is the part of Reserved whose payment is recorded. It survives a termination;
	// one for cause, and cancelling the grant, are refused until it is issued or refunded.
	PaidUnissued Qty `json:"paid_unissued"`
	// TerminationDate is the leaving date the figures assume: the proposed one, or the recorded one.
	// AsOf is the day they are computed for: today, or that date when it is later. A recorded
	// acceleration that applies after leaving therefore counts, as it will once the date is recorded.
	// Both are empty (and there are no figures) without a date, and for a grant never approved.
	TerminationDate  string   `json:"termination_date,omitempty"`
	AsOf             string   `json:"as_of,omitempty"`
	Vested           Qty      `json:"vested"`
	Lapsing          Qty      `json:"lapsing"`               // unvested at the date
	VestedOpen       Qty      `json:"vested_unexercised"`    // vested, not exercised and not paid for
	ExerciseBy       string   `json:"exercise_by,omitempty"` // proposed last day to exercise VestedOpen
	ForCauseForfeits Qty      `json:"for_cause_forfeits"`
	RecordedOn       string   `json:"recorded_termination_date,omitempty"`
	ForCause         bool     `json:"recorded_for_cause"`
	Warnings         []string `json:"warnings"`
	// GrantRevision stands for everything recorded about the grant that the figures rest on:
	// exercises, milestones and acceleration events. Confirming names it.
	GrantRevision string `json:"grant_revision"`
	// OtherPersonNeeded: the caller made, approved or holds this grant, so cannot terminate it.
	OtherPersonNeeded bool `json:"other_person_needed"`
}

// Leaver is a person who is leaving or has left and holds grants.
type Leaver struct {
	PartyID   string `json:"party_id"`
	State     string `json:"state"`
	LeavingOn string `json:"leaving_on,omitempty"` // from the directory
	// Revision moves when the directory says something new. Confirming and dismissing name it.
	Revision  int64         `json:"revision"`
	Dismissed bool          `json:"dismissed"`
	Grants    []LeaverGrant `json:"grants"`
	Notice    string        `json:"notice"`
}

// LeaverList is the leavers with something left to do. Truncated: there are more.
type LeaverList struct {
	Items     []Leaver `json:"items"`
	Truncated bool     `json:"truncated"`
}

// ---- events ----------------------------------------------------------------------------------

type leaverEvent struct {
	party, state, leavingOn, on string
	rehired                     bool // the event says the person was former before it
}

// personEvent reads what a people event means here. ok is false for anything else, and for a
// malformed event: asking for it again would not mend it.
func personEvent(ev modclient.Event) (leaverEvent, bool) {
	var d struct {
		PartyID       string `json:"party_id"`
		From          string `json:"from"`
		To            string `json:"to"`
		EffectiveDate string `json:"effective_date"`
		ErasedOn      string `json:"erased_on"`
	}
	if ev.ID == "" || ev.Source != peopleSource || json.Unmarshal(ev.Data, &d) != nil || !personIDRe.MatchString(d.PartyID) {
		return leaverEvent{}, false
	}
	out := leaverEvent{party: d.PartyID, on: d.EffectiveDate}
	switch ev.Type {
	case evOffboarded:
		out.state, out.leavingOn = LeaverLeft, d.EffectiveDate
	case evStatusChanged:
		switch {
		case d.To == "offboarding":
			out.state = LeaverLeaving // the date is when offboarding began, not the last day
		case d.To == "former":
			out.state, out.leavingOn = LeaverLeft, d.EffectiveDate
		case (d.To == "active" || d.To == "onboarding") && (d.From == "offboarding" || d.From == "former"):
			out.state, out.rehired = LeaverStayed, d.From == "former"
		default:
			return leaverEvent{}, false
		}
	case evPersonErased:
		out.state, out.on = LeaverErased, d.ErasedOn
	default:
		return leaverEvent{}, false
	}
	if _, err := parseDate(out.on); err != nil {
		return leaverEvent{}, false
	}
	return out, true
}

// applyPersonEvent records what a people event says. It writes the leavers tables and the audit
// trail only. Redelivered and out-of-date events change nothing; an error asks for redelivery.
func (s *Service) applyPersonEvent(ctx context.Context, ev modclient.Event) error {
	e, ok := personEvent(ev)
	if !ok {
		return nil
	}
	now, at := s.now().Unix(), ev.Time.Unix()
	return s.tx(ctx, func(ctx context.Context, tx *sqlTx) error {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO leaver_events (event_id, party_id, received_at) VALUES (?,?,?)`, ev.ID, e.party, now)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		var state, leavingOn, statusOn string
		var eventAt int64
		err = tx.QueryRowContext(ctx, `SELECT state, leaving_on, status_on, event_at FROM leavers WHERE party_id = ?`, e.party).Scan(&state, &leavingOn, &statusOn, &eventAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `INSERT INTO leavers (party_id, state, leaving_on, status_on, event_at, updated_at) VALUES (?,?,?,?,?,?)`,
				e.party, e.state, e.leavingOn, e.on, at, now)
		case err != nil:
		case state == LeaverErased:
			return nil // nothing brings an erased person's date back
		case e.state == LeaverErased:
			// A dismissal stands: an erasure asks nothing new of anybody.
			_, err = tx.ExecContext(ctx, `UPDATE leavers SET state = ?, leaving_on = '', status_on = ?, event_at = ?, revision = revision + 1, updated_at = ? WHERE party_id = ?`,
				e.state, e.on, at, now, e.party)
		case e.on < statusOn || (e.on == statusOn && at < eventAt):
			return nil // older than what is on record
		case state == LeaverLeft && e.state != LeaverLeft && !e.rehired:
			return nil // "former" is only left by a rehire: this was published late
		case state == e.state && leavingOn == e.leavingOn:
			_, err = tx.ExecContext(ctx, `UPDATE leavers SET status_on = ?, event_at = ?, updated_at = ? WHERE party_id = ?`, e.on, at, now, e.party)
			return err // nothing new: a dismissal stands
		default:
			_, err = tx.ExecContext(ctx, `UPDATE leavers SET state = ?, leaving_on = ?, status_on = ?, event_at = ?, updated_at = ?, revision = revision + 1, dismissed_by = NULL, dismissed_at = NULL WHERE party_id = ?`,
				e.state, e.leavingOn, e.on, at, now, e.party)
		}
		if err != nil {
			return err
		}
		return s.auditIn(ctx, tx, Actor{Subject: "can-core"}, "leaver."+e.state, "person:"+e.party, nil)
	})
}

// ---- reading ---------------------------------------------------------------------------------

// leaverOpen is true of a leavers row l with something left for a person to do: a grant in force or
// on its way without a termination or, for somebody who stayed, a termination on record that has not
// been undone by cancelling the grant.
const leaverOpen = `EXISTS (SELECT 1 FROM grants g JOIN stakeholders s ON s.id = g.stakeholder_id WHERE s.person_id = l.party_id AND (
	(l.state != 'stayed' AND g.status IN ('draft', 'pending_approval', 'approved', 'active') AND IFNULL(g.termination_date, '') = '') OR
	(l.state = 'stayed' AND IFNULL(g.termination_date, '') != '' AND g.status != 'cancelled')))`

const leaverCols = `l.party_id, l.state, l.leaving_on, l.revision, l.dismissed_at IS NOT NULL`

func scanLeaver(sc interface{ Scan(...any) error }) (Leaver, error) {
	l := Leaver{Grants: []LeaverGrant{}, Notice: Notice}
	err := sc.Scan(&l.PartyID, &l.State, &l.LeavingOn, &l.Revision, &l.Dismissed)
	return l, err
}

// Leavers lists the leavers whose grants still need a person: the dismissed ones instead when
// dismissed is true. Whoever may terminate grants (hr, admin) may read it; every grant shown is
// audited first.
func (s *Service) Leavers(ctx context.Context, a Actor, dismissed bool) (*LeaverList, error) {
	if err := s.authorize(ctx, a, ActGrantAdminister, Fact{}, "leavers"); err != nil {
		return nil, err
	}
	ctx, cancel := readCtx(ctx)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT `+leaverCols+` FROM leavers l WHERE (l.dismissed_at IS NOT NULL) = ? AND `+leaverOpen+
		` ORDER BY l.status_on, l.party_id LIMIT ?`, dismissed, maxLeavers+1)
	if err != nil {
		return nil, err
	}
	out := &LeaverList{Items: []Leaver{}}
	for rows.Next() {
		l, err := scanLeaver(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out.Items = append(out.Items, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(out.Items) > maxLeavers {
		out.Items, out.Truncated = out.Items[:maxLeavers], true
	}
	var shown []LeaverGrant
	for i := range out.Items {
		l := &out.Items[i]
		if l.Grants, err = s.leaverGrants(ctx, a, *l, l.LeavingOn); err != nil {
			return nil, err
		}
		shown = append(shown, l.Grants...)
	}
	if err := s.auditLeaverGrants(ctx, a, shown); err != nil {
		return nil, err
	}
	return out, nil
}

// Leaver is one leaver with the figures for the date on, or for the directory's leaving date when
// on is empty. It records nothing about any grant.
func (s *Service) Leaver(ctx context.Context, a Actor, party, on string) (*Leaver, error) {
	if !personIDRe.MatchString(party) {
		return nil, ErrNotFound
	}
	if err := s.authorize(ctx, a, ActGrantAdminister, Fact{}, "person:"+party); err != nil {
		return nil, err
	}
	if on != "" {
		if _, err := parseDate(on); err != nil {
			return nil, err
		}
	}
	ctx, cancel := readCtx(ctx)
	defer cancel()
	l, err := scanLeaver(s.db.QueryRowContext(ctx, `SELECT `+leaverCols+` FROM leavers l WHERE l.party_id = ?`, party))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if on == "" {
		on = l.LeavingOn
	}
	if l.Grants, err = s.leaverGrants(ctx, a, l, on); err != nil {
		return nil, err
	}
	if err := s.auditLeaverGrants(ctx, a, l.Grants); err != nil {
		return nil, err
	}
	return &l, nil
}

func (s *Service) auditLeaverGrants(ctx context.Context, a Actor, gs []LeaverGrant) error {
	if len(gs) == 0 {
		return nil
	}
	resources := make([]string, 0, len(gs))
	for _, g := range gs {
		resources = append(resources, "grant:"+g.GrantID)
	}
	return s.auditReadMany(ctx, a, "read", resources, []string{FieldGrantTerms})
}

// leaverGrants computes the grants of a leaver for the leaving date on. The caller audits.
func (s *Service) leaverGrants(ctx context.Context, a Actor, l Leaver, on string) ([]LeaverGrant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+grantCols+` FROM grants g WHERE g.stakeholder_id IN (SELECT id FROM stakeholders WHERE person_id = ?)
		AND (g.status IN ('draft', 'pending_approval', 'approved', 'active') OR (IFNULL(g.termination_date, '') != '' AND g.status != 'cancelled'))
		ORDER BY g.grant_date, g.id LIMIT 500`, l.PartyID)
	if err != nil {
		return nil, err
	}
	var gs []*grantRow
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		gs = append(gs, g)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := make([]LeaverGrant, 0, len(gs))
	for _, g := range gs {
		// somebody who stayed has no grant to act on except one that carries a termination
		if l.State == LeaverStayed && g.TerminationDate == "" {
			continue
		}
		v, err := s.leaverGrant(ctx, g, l, on)
		if err != nil {
			return nil, err
		}
		err = s.guardGrantee(ctx, s.db, a, g)
		if err == nil {
			err = s.secondActor(a, g)
		}
		if err != nil && !errors.Is(err, ErrSeparation) {
			return nil, err
		}
		v.OtherPersonNeeded = errors.Is(err, ErrSeparation)
		out = append(out, v)
	}
	return out, nil
}

// leaverGrant computes one grant for the leaving date on. It writes nothing.
func (s *Service) leaverGrant(ctx context.Context, g *grantRow, l Leaver, on string) (LeaverGrant, error) {
	v := LeaverGrant{GrantID: g.ID, EntityID: g.EntityID, StakeholderID: g.StakeholderID, Type: g.Type, Status: g.Status,
		GrantDate: g.GrantDate, VestStart: g.VestStart, Quantity: g.Quantity, Exercised: g.Exercised,
		RecordedOn: g.TerminationDate, ForCause: g.ForCause, Warnings: []string{}}
	var err error
	// read before anything the figures rest on: a change in between refuses the confirmation
	if v.GrantRevision, err = grantRevision(ctx, s.db, g); err != nil {
		return v, err
	}
	if v.Reserved, err = s.pendingExerciseQty(ctx, s.db, g.ID); err != nil {
		return v, err
	}
	if v.PaidUnissued, err = paidQty(ctx, s.db, g.ID); err != nil {
		return v, err
	}
	warn := func(w string) { v.Warnings = append(v.Warnings, w) }
	if v.PaidUnissued > 0 {
		warn(WarnPaidExercise)
	}
	today := s.today()
	recorded := g.TerminationDate != ""
	switch {
	case recorded:
		v.Action, on = LeaverRecorded, g.TerminationDate
		if l.State == LeaverStayed {
			warn(WarnStayed)
		} else if l.LeavingOn != "" && l.LeavingOn != on {
			warn(WarnDateDiffers)
		}
	case g.Status == GrantDraft || g.Status == GrantPending:
		v.Action = LeaverCancel
		return v, nil
	case g.Status == GrantApproved:
		v.Action = LeaverActivateOrCancel
	case on == "":
		v.Action = LeaverEnterDate
	case on < g.VestStart:
		v.Action = LeaverCancel
	case on < s.now().UTC().AddDate(0, 0, -maxBackdateDays).Format(dateLayout):
		v.Action = LeaverCorrect
	default:
		v.Action = LeaverTerminate
	}
	if on == "" {
		return v, nil
	}
	// exactly what the vesting view answers once the date is recorded
	v.TerminationDate, v.AsOf = on, max(on, today)
	in, err := s.vestInputFor(ctx, s.db, &g.Grant, v.AsOf)
	if err != nil {
		return v, err
	}
	in.Termination = on
	if v.Vested, err = Vested(in); err != nil {
		return v, err
	}
	if g.ForCause {
		v.Vested = min(v.Vested, g.Exercised) // forfeited
	}
	v.Lapsing = g.Quantity - v.Vested
	v.VestedOpen = max(v.Vested-g.Exercised-v.PaidUnissued, 0)
	if !recorded {
		v.ForCauseForfeits = g.Quantity - g.Exercised - v.PaidUnissued
		if on > today {
			warn(WarnFutureDate)
		}
	}
	if on < g.VestStart {
		warn(WarnBeforeVestStart)
	}
	if v.VestedOpen > 0 {
		term := g.Grant
		term.TerminationDate = on
		v.ExerciseBy = windowEnd(&term)
		if v.ExerciseBy < today {
			warn(WarnDeadlinePassed)
		}
		if g.Type == "SAR" {
			warn(WarnSAR)
		}
	}
	if v.Reserved > 0 {
		warn(WarnPendingExercise)
	}
	if g.Exercised+v.Reserved > v.Vested {
		warn(WarnExercisedUnvest)
	}
	for _, c := range g.Schedule.Acceleration {
		if c.AppliesAfterTermination {
			warn(WarnAcceleration)
			break
		}
	}
	return v, nil
}

// grantRevision is a digest of what is recorded about a grant that changes what a termination would
// mean. Terms are frozen once a grant leaves draft, so they are not in it.
func grantRevision(ctx context.Context, q querier, g *grantRow) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%d\n", g.ID, g.Status, g.TerminationDate, g.Exercised)
	rows, err := q.QueryContext(ctx, `SELECT 'x', id, status, quantity FROM exercises WHERE grant_id = ?1
		UNION ALL SELECT 'm', tranche_idx, achieved_on, 0 FROM grant_milestones WHERE grant_id = ?1
		UNION ALL SELECT 'a', trigger, occurred_on, 0 FROM grant_accel_events WHERE grant_id = ?1
		ORDER BY 1, 2`, g.ID)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var kind, key, value string
		var n int64
		if err := rows.Scan(&kind, &key, &value, &n); err != nil {
			_ = rows.Close()
			return "", err
		}
		fmt.Fprintf(h, "%s|%s|%s|%d\n", kind, key, value, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// ---- what a person does ----------------------------------------------------------------------

// leaverAt reads the record and checks that it is still what the caller looked at.
func leaverAt(ctx context.Context, q querier, party string, revision int64) (Leaver, error) {
	l, err := scanLeaver(q.QueryRowContext(ctx, `SELECT `+leaverCols+` FROM leavers l WHERE l.party_id = ?`, party))
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	if err == nil && l.Revision != revision {
		return l, conflict("the directory has said something new about this person: look at the record again")
	}
	return l, err
}

// ConfirmLeaverTermination records the termination of one grant of a leaver, on the date the caller
// gives, which need not be the directory's. It is TerminateGrant, with its authorisation and
// separation of duties, and is refused if the leaver record (revision) or the grant's exercises,
// milestones or acceleration events (grantRev) changed since they were read.
func (s *Service) ConfirmLeaverTermination(ctx context.Context, a Actor, party, grantID, on string, forCause bool, revision int64, grantRev string) (*Grant, error) {
	return s.terminateGrant(ctx, a, grantID, on, forCause, func(ctx context.Context, tx *sqlTx, g *grantRow) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM stakeholders WHERE id = ? AND person_id = ?`, g.StakeholderID, party).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		l, err := leaverAt(ctx, tx, party, revision)
		if err != nil {
			return err
		}
		if l.State == LeaverStayed {
			return conflict("this person stayed: nothing is confirmed from the leaver record")
		}
		if l.Dismissed {
			return conflict("this leaver was dismissed: reopen it first")
		}
		now, err := grantRevision(ctx, tx, g)
		if err != nil {
			return err
		}
		if now != grantRev {
			return conflict("something was recorded about this grant since you looked: look at the figures again")
		}
		return nil
	})
}

// DismissLeaver takes a leaver off the list (reopen false), or puts them back (reopen true). It
// changes no grant. A newer event with another state or date puts them back by itself. Nobody
// dismisses their own record.
func (s *Service) DismissLeaver(ctx context.Context, a Actor, party string, revision int64, reopen bool) error {
	if !personIDRe.MatchString(party) {
		return ErrNotFound
	}
	if err := s.authorize(ctx, a, ActGrantAdminister, Fact{}, "person:"+party); err != nil {
		return err
	}
	if !sodOK(a, party) {
		return ErrSeparation
	}
	action := "leaver.dismiss"
	var by, at any = canonSubject(a.Subject), s.now().Unix()
	if reopen {
		action, by, at = "leaver.reopen", nil, nil
	}
	return s.txAudit(ctx, a, action, "person:"+party, nil, func(ctx context.Context, tx *sqlTx) error {
		if _, err := leaverAt(ctx, tx, party, revision); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE leavers SET dismissed_by = ?, dismissed_at = ?, updated_at = ? WHERE party_id = ?`, by, at, s.now().Unix(), party)
		return err
	})
}

// pruneLeavers drops old event ids (redelivery ends long before, and the order rules still hold) and,
// after the stakeholder retention period, records about people who hold nothing here.
func (s *Service) pruneLeavers(ctx context.Context) error {
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM leaver_events WHERE received_at < ?`, now.Add(-90*24*time.Hour).Unix()); err != nil {
		return err
	}
	rule, ok := s.retention[ClassStakeholder]
	if !ok || rule.Legal {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM leavers WHERE updated_at <= ? AND party_id NOT IN (SELECT person_id FROM stakeholders WHERE person_id IS NOT NULL)`,
		now.AddDate(0, 0, -rule.Days).Unix())
	return err
}
