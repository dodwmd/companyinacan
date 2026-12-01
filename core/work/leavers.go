package work

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/dodwmd/companyinacan/core/modclient"
)

// Open work of people who left (specs/079-hire-leave). The people module's person.offboarded.v1
// says that a person left and gives a reference to the account that was linked to them. The tracker
// keeps only that, and lists the unresolved issues assigned to that account so that an
// administrator can reassign them. Nothing about an issue is changed by an event.

const (
	eventOffboarded = "person.offboarded.v1"
	eventErased     = "person.erased.v1"
	peopleSource    = "people"
)

var (
	partyRe      = regexp.MustCompile(`^pers_[0-9a-f]{24}$`)
	subjectRefRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// subjectRef is the reference to an account that person.offboarded.v1 carries. It must equal
// people.SubjectRef (tested).
func subjectRef(subject string) string {
	h := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(h[:16])
}

// Leaver is one person who left and still has unresolved issues assigned.
type Leaver struct {
	PartyID string        `json:"party_id"`
	Person  string        `json:"person"` // the identifier the issues are assigned to
	LeftOn  string        `json:"left_on"`
	Open    int           `json:"open"`
	Issues  []ReportIssue `json:"issues"`
}

// Leavers is the report. Truncated means not every issue is named; the counts are complete.
type Leavers struct {
	Items     []Leaver `json:"items"`
	Truncated bool     `json:"truncated"`
}

// CanEventHandler handles the events can-core delivers to this module (manifest `subscribes`).
// Only the people module's own events count. An error asks for redelivery, so a malformed event is
// dropped.
func (s *Store) CanEventHandler() func(context.Context, modclient.Event) error {
	return func(ctx context.Context, ev modclient.Event) error {
		if ev.Source != peopleSource || (ev.Type != eventOffboarded && ev.Type != eventErased) {
			return nil
		}
		var d struct {
			PartyID       string `json:"party_id"`
			SubjectRef    string `json:"subject_ref"`
			EffectiveDate string `json:"effective_date"`
		}
		if err := json.Unmarshal(ev.Data, &d); err != nil || !partyRe.MatchString(d.PartyID) {
			return nil
		}
		if ev.Type == eventErased {
			// Kept as an empty row even for a person not seen before: an offboarding delivered
			// after the erasure must not record them.
			_, err := s.db.ExecContext(ctx, `INSERT INTO leavers (party_id, received_at) VALUES (?, ?)
				ON CONFLICT (party_id) DO UPDATE SET subject_ref = '', left_on = '', erase_ref = ''`, d.PartyID, ts(s.now()))
			return err
		}
		// Without a linked account nothing here can be matched to the person: nothing is kept.
		if _, err := time.Parse(time.DateOnly, d.EffectiveDate); err != nil || !subjectRefRe.MatchString(d.SubjectRef) {
			return nil
		}
		return s.recordLeaver(ctx, d.PartyID, d.SubjectRef, d.EffectiveDate)
	}
}

// recordLeaver keeps a leaver whose account the tracker knows, under any of the places it holds an
// identifier. For an account it holds nothing of, nothing is kept: there is no work to list, and an
// erasure could not be replayed on the record.
func (s *Store) recordLeaver(ctx context.Context, partyID, ref, leftOn string) error {
	// One transaction, so that an erasure cannot fall between the search and the insert.
	return s.inTx(ctx, func(tx *sql.Tx) error {
		identity, err := findIdentity(ctx, tx, func(v string) bool { return subjectRef(v) == ref })
		if err != nil || identity == "" {
			return err
		}
		// The first event wins, so a redelivery neither repeats nor undoes a dismissal.
		_, err = tx.ExecContext(ctx, `INSERT INTO leavers (party_id, subject_ref, left_on, erase_ref, received_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (party_id) DO NOTHING`, partyID, ref, leftOn, erasureSubject(identity), ts(s.now()))
		return err
	})
}

// purgeLeaver replays an erasure on a restored database in which the identifier is left only as
// leaver records. The result is nil when there are none.
func (s *Store) purgeLeaver(ctx context.Context, subject string, erasedAt time.Time) (*ErasureResult, error) {
	var out *ErasureResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE leavers SET subject_ref = '', left_on = '', erase_ref = '' WHERE erase_ref = ?`, subject)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if erasedAt.IsZero() {
			erasedAt = s.now()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO erasures (subject, class, created_at) VALUES (?, ?, ?)
			ON CONFLICT (subject, class) DO UPDATE SET created_at = MAX(created_at, excluded.created_at), scrubbed = 0`, subject, ClassPerson, ts(erasedAt)); err != nil {
			return err
		}
		out = &ErasureResult{Subject: subject, Changed: map[string]int{"leavers": int(n)}}
		return s.audit(ctx, tx, replayActor, "person.erase", subject, out.Changed)
	})
	if err != nil {
		return nil, err
	}
	return out, s.ResumeScrub(ctx)
}

// leaverRefs maps the account references on record to their newest row.
func (s *Store) leaverRefs(ctx context.Context) (map[string]Leaver, error) {
	rs, err := s.rdb.QueryContext(ctx, `SELECT subject_ref, party_id, left_on FROM leavers WHERE subject_ref <> '' ORDER BY left_on, received_at, party_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	out := map[string]Leaver{}
	for rs.Next() {
		var ref string
		var l Leaver
		if err := rs.Scan(&ref, &l.PartyID, &l.LeftOn); err != nil {
			return nil, err
		}
		out[ref] = l
	}
	return out, rs.Err()
}

// Leavers lists the unresolved issues still assigned to people who left, in the unarchived projects
// the caller may see. work.admin only: who has left is not for every user of the tracker.
func (s *Store) Leavers(ctx context.Context, a *Principal) (*Leavers, error) {
	if !a.Can(PermAdmin) {
		return nil, ErrForbidden
	}
	refs, err := s.leaverRefs(ctx)
	if err != nil {
		return nil, err
	}
	out := &Leavers{Items: []Leaver{}}
	if len(refs) == 0 {
		return out, nil
	}
	found := map[string]*Leaver{} // by identifier
	named := 0
	err = s.eachOpen(ctx, a, "", ` AND i.assignee IS NOT NULL`, `i.priority, i.rank, i.id`, func(r *reportRow, _ *reportProject) {
		who := *r.Assignee
		l := found[who]
		if l == nil {
			rec, ok := refs[subjectRef(who)]
			if !ok {
				return
			}
			rec.Person, rec.Issues = who, []ReportIssue{}
			l = &rec
			found[who] = l
		}
		l.Open++
		if named == reportItems {
			out.Truncated = true
			return
		}
		named++
		l.Issues = append(l.Issues, r.ReportIssue)
	})
	if err != nil {
		return nil, err
	}
	for _, l := range found {
		out.Items = append(out.Items, *l)
	}
	slices.SortFunc(out.Items, func(x, y Leaver) int { return cmp.Or(cmp.Compare(x.LeftOn, y.LeftOn), cmp.Compare(x.Person, y.Person)) })
	return out, nil
}

// DismissLeaver takes a person off the report for good: the account is still in use (it was given
// to somebody else, say), or their issues are to stay as they are. work.admin with a token that is
// not limited to projects, since it hides them in every project. Repeating it is fine.
func (s *Store) DismissLeaver(ctx context.Context, a *Principal, partyID string) error {
	if !a.Can(PermAdmin) || !a.Unscoped() {
		return ErrForbidden
	}
	if !partyRe.MatchString(partyID) {
		return ErrNotFound
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var ref string
		err := tx.QueryRowContext(ctx, `SELECT subject_ref FROM leavers WHERE party_id = ?`, partyID).Scan(&ref)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || ref == "" {
			return err
		}
		// Every record of the account, or an older one would put it back on the report.
		if _, err := tx.ExecContext(ctx, `UPDATE leavers SET subject_ref = '', left_on = '', erase_ref = '' WHERE subject_ref = ?`, ref); err != nil {
			return err
		}
		return s.audit(ctx, tx, a.Subject, "leaver.dismiss", partyID, nil)
	})
}
