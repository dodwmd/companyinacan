package people

// Company policies and their acknowledgement (specs/084-policies). A policy has immutable
// versions; each version names its audience (everyone, or teams and departments). Who is asked
// follows the live directory, for the newest version only. An acknowledgement is the person's own
// act on one exact content hash and cannot be changed afterwards. Not legal advice: whether such a
// record proves anything is for the operator's adviser to say.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dodwmd/companyinacan/core/modapproval"
)

const (
	maxPolicyBody    = 60_000 // bytes
	defaultDueDays   = 14
	maxDueDays       = 365
	maxAudienceUnits = 100
)

// Acknowledgement states of one person and version.
const (
	AckPending      = "pending"
	AckOverdue      = "overdue"
	AckAcknowledged = "acknowledged"
)

// PolicyInput publishes a policy or a new version of one.
type PolicyInput struct {
	Title         string   `json:"title"`
	Body          string   `json:"body"` // plain text
	Everyone      bool     `json:"everyone"`
	TeamIDs       []string `json:"team_ids,omitempty"`
	DepartmentIDs []string `json:"department_ids,omitempty"`
	DueDays       *int     `json:"due_days,omitempty"` // days to acknowledge, from being asked; 14
	// BaseVersion is the version the new one replaces; required for a new version, so that two
	// publications cannot silently overwrite each other.
	BaseVersion int `json:"base_version,omitempty"`
}

// PolicyVersion is one published text and its audience.
type PolicyVersion struct {
	ID            string   `json:"id"`
	PolicyID      string   `json:"policy_id"`
	Version       int      `json:"version"`
	Title         string   `json:"title"`
	Body          string   `json:"body,omitempty"`
	SHA256        string   `json:"sha256"`
	Everyone      bool     `json:"everyone"`
	TeamIDs       []string `json:"team_ids,omitempty"`
	DepartmentIDs []string `json:"department_ids,omitempty"`
	DueDays       int      `json:"due_days"`
	PublishedAt   string   `json:"published_at"`
	Current       bool     `json:"current"` // the newest version of a policy that is not archived
	Archived      bool     `json:"archived"`
	// What the caller has to do with it, when anything.
	MyStatus string `json:"my_status,omitempty"`
	MyDueOn  string `json:"my_due_date,omitempty"`
	MyAckAt  string `json:"my_acknowledged_at,omitempty"`
}

// PolicySummary is a policy in the HR list: its newest version and how far it has got.
type PolicySummary struct {
	PolicyID     string `json:"policy_id"`
	VersionID    string `json:"version_id"`
	Version      int    `json:"version"`
	Title        string `json:"title"`
	Archived     bool   `json:"archived"`
	Required     int    `json:"required"`
	Acknowledged int    `json:"acknowledged"`
	Overdue      int    `json:"overdue"`
}

// MyPolicy is one version the caller is asked to acknowledge, or has acknowledged.
type MyPolicy struct {
	PolicyID       string `json:"policy_id"`
	VersionID      string `json:"version_id"`
	Version        int    `json:"version"`
	Title          string `json:"title"`
	Status         string `json:"status"` // pending | overdue | acknowledged
	DueDate        string `json:"due_date"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
}

// PolicyAck is the evidence: who acknowledged which content, and when.
type PolicyAck struct {
	ID             string `json:"id"`
	VersionID      string `json:"version_id"`
	PersonID       string `json:"person_id"`
	SHA256         string `json:"sha256"`
	AcknowledgedAt string `json:"acknowledged_at"`
}

// PolicyReportRow is one person in the completion view of a version.
type PolicyReportRow struct {
	PersonID       string `json:"person_id"`
	Status         string `json:"status"`
	DueDate        string `json:"due_date"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	// Required is false for someone who acknowledged but is no longer asked (moved, left, or the
	// version was replaced).
	Required bool `json:"required"`
}

// PolicyReport is the completion and evidence view of one version.
type PolicyReport struct {
	Version      PolicyVersion `json:"version"`
	Required     int           `json:"required"`
	Acknowledged int           `json:"acknowledged"` // of the required
	Overdue      int           `json:"overdue"`
	// ContentIntact: the stored text still has the hash recorded at publication.
	ContentIntact bool              `json:"content_intact"`
	People        []PolicyReportRow `json:"people"`
}

// PolicyOverdue is one acknowledgement that is late.
type PolicyOverdue struct {
	PolicyID  string `json:"policy_id"`
	VersionID string `json:"version_id"`
	Title     string `json:"title"`
	PersonID  string `json:"person_id"`
	DueDate   string `json:"due_date"`
}

// PolicyHash is the content hash of a policy version: SHA-256 of the title, a newline and the body.
func PolicyHash(title, body string) string {
	h := sha256.Sum256([]byte(title + "\n" + body))
	return hex.EncodeToString(h[:])
}

func (in *PolicyInput) validate() (due int, err error) {
	in.Body = strings.ReplaceAll(strings.ReplaceAll(in.Body, "\r\n", "\n"), "\r", "\n")
	in.Title = strings.TrimSpace(in.Title)
	if err := validLine("title", in.Title, 200, true); err != nil {
		return 0, err
	}
	if len(in.Body) > maxPolicyBody {
		return 0, invalid("body is too long (max %d bytes)", maxPolicyBody)
	}
	if err := validText("body", in.Body, maxPolicyBody, true); err != nil {
		return 0, err
	}
	for _, l := range []*[]string{&in.TeamIDs, &in.DepartmentIDs} {
		slices.Sort(*l)
		*l = slices.Compact(*l)
	}
	n := len(in.TeamIDs) + len(in.DepartmentIDs)
	switch {
	case in.Everyone && n > 0:
		return 0, invalid("choose either everyone or named teams and departments")
	case !in.Everyone && n == 0:
		return 0, invalid("choose who must acknowledge: everyone, or at least one team or department")
	case n > maxAudienceUnits:
		return 0, invalid("at most %d teams and departments", maxAudienceUnits)
	}
	due = defaultDueDays
	if in.DueDays != nil {
		due = *in.DueDays
	}
	if due < 0 || due > maxDueDays {
		return 0, invalid("due_days must be between 0 and %d", maxDueDays)
	}
	return due, nil
}

// CreatePolicy publishes version 1 of a new policy. hr or admin.
func (s *Service) CreatePolicy(ctx context.Context, a Actor, in PolicyInput) (*PolicyVersion, error) {
	if !Decide(a, ActPolicyManage, Fact{}) {
		s.auditDeny(ctx, a, "create", "policy", nil)
		return nil, ErrForbidden
	}
	due, err := in.validate()
	if err != nil {
		return nil, err
	}
	id := newID("pol")
	var vid string
	err = s.tx(ctx, func(tx *sqlTx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO policies (id, created_by, created_at) VALUES (?,?,?)`, id, a.auditID(), s.now().Unix()); err != nil {
			return err
		}
		vid, err = s.insertVersion(ctx, tx, a, id, 1, due, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.version(ctx, s.db, vid)
}

// PublishPolicyVersion publishes the next version: everybody in its audience is asked again. hr or admin.
func (s *Service) PublishPolicyVersion(ctx context.Context, a Actor, policyID string, in PolicyInput) (*PolicyVersion, error) {
	if !Decide(a, ActPolicyManage, Fact{}) {
		s.auditDeny(ctx, a, "create", "policy:"+policyID, nil)
		return nil, ErrForbidden
	}
	due, err := in.validate()
	if err != nil {
		return nil, err
	}
	var vid string
	err = s.tx(ctx, func(tx *sqlTx) error {
		var last int
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT MAX(v.version), p.archived_at IS NOT NULL FROM policies p JOIN policy_versions v ON v.policy_id = p.id WHERE p.id = ? GROUP BY p.id`, policyID).Scan(&last, &archived)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if archived {
			return conflict("the policy is archived")
		}
		if in.BaseVersion != last {
			return conflict("base_version must be the newest version, %d", last)
		}
		vid, err = s.insertVersion(ctx, tx, a, policyID, last+1, due, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.version(ctx, s.db, vid)
}

func (s *Service) insertVersion(ctx context.Context, tx *sqlTx, a Actor, policyID string, n, due int, in PolicyInput) (string, error) {
	vid, hash := newID("pver"), PolicyHash(in.Title, in.Body)
	if _, err := tx.ExecContext(ctx, `INSERT INTO policy_versions (id, policy_id, version, title, body, sha256, everyone, due_days, published_by, published_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		vid, policyID, n, in.Title, in.Body, hash, in.Everyone, due, a.auditID(), s.now().Unix()); err != nil {
		return "", err
	}
	for _, g := range []struct {
		kind, table string
		ids         []string
	}{{"team", "teams", in.TeamIDs}, {"department", "departments", in.DepartmentIDs}} {
		for _, id := range g.ids {
			if err := s.orgRef(ctx, tx, g.table, id); err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO policy_audiences (version_id, kind, unit_id) VALUES (?,?,?)`, vid, g.kind, id); err != nil {
				return "", err
			}
		}
	}
	if err := s.auditIn(ctx, tx, a, "publish", "policy-version:"+vid, []string{"sha256:" + hash}); err != nil {
		return "", err
	}
	return vid, s.syncPolicies(ctx, tx)
}

// ArchivePolicy withdraws a policy: nobody is asked any more; the evidence stays. hr or admin.
func (s *Service) ArchivePolicy(ctx context.Context, a Actor, policyID string) error {
	if !Decide(a, ActPolicyManage, Fact{}) {
		s.auditDeny(ctx, a, "write", "policy:"+policyID, nil)
		return ErrForbidden
	}
	return s.tx(ctx, func(tx *sqlTx) error {
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM policies WHERE id = ?`, policyID).Scan(&archived)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || archived {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE policies SET archived_at = ?, archived_by = ? WHERE id = ?`, s.now().Unix(), a.auditID(), policyID); err != nil {
			return err
		}
		if err := s.auditIn(ctx, tx, a, "archive", "policy:"+policyID, nil); err != nil {
			return err
		}
		return s.syncPolicies(ctx, tx)
	})
}

// ---- who is asked --------------------------------------------------------------------------

// currentVersion holds for version v when it is the newest of a policy that is not archived.
const currentVersion = `v.version = (SELECT MAX(version) FROM policy_versions WHERE policy_id = v.policy_id)
 AND EXISTS (SELECT 1 FROM policies pol WHERE pol.id = v.policy_id AND pol.archived_at IS NULL)`

// asked holds when person p is staff and in the audience of version v. A department takes in the
// people recorded in it and the people of its teams.
const asked = `p.erased_at IS NULL AND p.status IN ('onboarding', 'active', 'leave', 'offboarding') AND (v.everyone = 1
 OR EXISTS (SELECT 1 FROM policy_audiences au WHERE au.version_id = v.id AND (
   (au.kind = 'team' AND au.unit_id = p.team_id) OR
   (au.kind = 'department' AND (au.unit_id = p.department_id OR au.unit_id = (SELECT department_id FROM teams WHERE id = p.team_id))))))`

// syncPolicies brings the assignments in line with the directory: it drops those of replaced or
// archived versions and of people no longer asked, adds the missing ones (due due_days from today)
// and queues a notice for each new one. Acknowledgements are never touched.
func (s *Service) syncPolicies(ctx context.Context, tx *sqlTx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM policy_assignments WHERE NOT EXISTS (SELECT 1 FROM policy_versions v JOIN people p ON p.id = policy_assignments.person_id
		WHERE v.id = policy_assignments.version_id AND `+currentVersion+` AND `+asked+`)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.id, v.policy_id, v.due_days, p.id, COALESCE(p.sso_subject, ''),
		EXISTS (SELECT 1 FROM policy_acks k WHERE k.version_id = v.id AND k.person_id = p.id)
		FROM policy_versions v JOIN people p WHERE `+currentVersion+` AND `+asked+`
		AND NOT EXISTS (SELECT 1 FROM policy_assignments x WHERE x.version_id = v.id AND x.person_id = p.id)
		ORDER BY v.seq, p.seq`)
	if err != nil {
		return err
	}
	type add struct {
		version, policy, person, account string
		due                              int
		acked                            bool
	}
	var adds []add
	for rows.Next() {
		var x add
		if err := rows.Scan(&x.version, &x.policy, &x.due, &x.person, &x.account, &x.acked); err != nil {
			_ = rows.Close()
			return err
		}
		adds = append(adds, x)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range adds {
		due := s.now().UTC().AddDate(0, 0, x.due).Format(dateLayout)
		if _, err := tx.ExecContext(ctx, `INSERT INTO policy_assignments (version_id, person_id, assigned_on, due_on) VALUES (?,?,?,?)`, x.version, x.person, s.today(), due); err != nil {
			return err
		}
		if !x.acked {
			if err := s.notifyPolicy(ctx, tx, EventPolicyAckRequested, x.policy, x.version, x.person, x.account); err != nil {
				return err
			}
		}
	}
	return nil
}

// notifyPolicy queues a notice for a person with an account; without one there is nobody to tell.
// The event carries ids and the account only, never the title.
func (s *Service) notifyPolicy(ctx context.Context, tx *sqlTx, typ, policy, version, person, account string) error {
	if !modapproval.IsAccount(account) {
		return nil
	}
	return s.enqueue(ctx, tx, typ, map[string]any{"policy_id": policy, "version_id": version, "person_id": person, "account": account})
}

func (s *Service) refreshPolicies(ctx context.Context) error {
	return s.tx(ctx, func(tx *sqlTx) error { return s.syncPolicies(ctx, tx) })
}

// SweepPolicies updates who is asked and queues one notice, once, for each acknowledgement that
// has become overdue. It returns how many it queued notices about.
func (s *Service) SweepPolicies(ctx context.Context) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx *sqlTx) error {
		if err := s.syncPolicies(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT v.id, v.policy_id, p.id, COALESCE(p.sso_subject, '') FROM policy_assignments x
			JOIN policy_versions v ON v.id = x.version_id JOIN people p ON p.id = x.person_id
			WHERE x.overdue_told = 0 AND x.due_on < ? AND NOT EXISTS (SELECT 1 FROM policy_acks k WHERE k.version_id = x.version_id AND k.person_id = x.person_id)`, s.today())
		if err != nil {
			return err
		}
		type late struct{ version, policy, person, account string }
		var ls []late
		for rows.Next() {
			var l late
			if err := rows.Scan(&l.version, &l.policy, &l.person, &l.account); err != nil {
				_ = rows.Close()
				return err
			}
			ls = append(ls, l)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range ls {
			if err := s.notifyPolicy(ctx, tx, EventPolicyAckOverdue, l.policy, l.version, l.person, l.account); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE policy_assignments SET overdue_told = 1 WHERE version_id = ? AND person_id = ?`, l.version, l.person); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ---- reading and acknowledging -------------------------------------------------------------

func rfc3339(unix int64) string { return time.Unix(unix, 0).UTC().Format(time.RFC3339) }

func (s *Service) ackStatus(due string, acked bool) string {
	switch {
	case acked:
		return AckAcknowledged
	case due < s.today():
		return AckOverdue
	}
	return AckPending
}

// MyPolicies lists what the caller is asked to acknowledge (current versions) and everything they
// have acknowledged, open ones first by due date.
func (s *Service) MyPolicies(ctx context.Context, a Actor) ([]MyPolicy, error) {
	if !Decide(a, ActPolicyRead, Fact{Assigned: true}) || !a.HasPerson {
		return nil, ErrForbidden
	}
	if err := s.refreshPolicies(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.policy_id, v.id, v.version, v.title, COALESCE(k.due_on, x.due_on), COALESCE(k.acked_at, 0)
		FROM policy_versions v
		LEFT JOIN policy_assignments x ON x.version_id = v.id AND x.person_id = ?
		LEFT JOIN policy_acks k ON k.version_id = v.id AND k.person_id = ?
		WHERE x.person_id IS NOT NULL OR k.person_id IS NOT NULL
		ORDER BY k.acked_at IS NOT NULL, COALESCE(k.due_on, x.due_on), v.title, v.version DESC`, a.PersonID, a.PersonID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []MyPolicy{}
	for rows.Next() {
		var m MyPolicy
		var at int64
		if err := rows.Scan(&m.PolicyID, &m.VersionID, &m.Version, &m.Title, &m.DueDate, &at); err != nil {
			return nil, err
		}
		m.Status = s.ackStatus(m.DueDate, at > 0)
		if at > 0 {
			m.AcknowledgedAt = rfc3339(at)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// version loads a version with its audience, without any authorisation.
func (s *Service) version(ctx context.Context, q querier, id string) (*PolicyVersion, error) {
	var v PolicyVersion
	var at int64
	err := q.QueryRowContext(ctx, `SELECT v.id, v.policy_id, v.version, v.title, v.body, v.sha256, v.everyone, v.due_days, v.published_at,
		(`+currentVersion+`), EXISTS (SELECT 1 FROM policies pa WHERE pa.id = v.policy_id AND pa.archived_at IS NOT NULL)
		FROM policy_versions v WHERE v.id = ?`, id).Scan(&v.ID, &v.PolicyID, &v.Version, &v.Title, &v.Body, &v.SHA256, &v.Everyone, &v.DueDays, &at, &v.Current, &v.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.PublishedAt = rfc3339(at)
	rows, err := q.QueryContext(ctx, `SELECT kind, unit_id FROM policy_audiences WHERE version_id = ? ORDER BY kind, unit_id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind, unit string
		if err := rows.Scan(&kind, &unit); err != nil {
			return nil, err
		}
		if kind == "team" {
			v.TeamIDs = append(v.TeamIDs, unit)
		} else {
			v.DepartmentIDs = append(v.DepartmentIDs, unit)
		}
	}
	return &v, rows.Err()
}

// mine fills in what the version asks of the caller and reports whether it concerns them at all.
func (s *Service) mine(ctx context.Context, a Actor, v *PolicyVersion) (bool, error) {
	if !a.HasPerson {
		return false, nil
	}
	var due sql.NullString
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(k.due_on, x.due_on), k.acked_at FROM policy_versions v
		LEFT JOIN policy_assignments x ON x.version_id = v.id AND x.person_id = ?
		LEFT JOIN policy_acks k ON k.version_id = v.id AND k.person_id = ? WHERE v.id = ?`, a.PersonID, a.PersonID, v.ID).Scan(&due, &at)
	if err != nil || !due.Valid {
		return false, err
	}
	v.MyStatus, v.MyDueOn = s.ackStatus(due.String, at.Valid), due.String
	if at.Valid {
		v.MyAckAt = rfc3339(at.Int64)
	}
	return true, nil
}

// GetPolicyVersion returns a version's text: to the people it is asked of or who acknowledged it,
// and to hr and admin. For anyone else it does not exist.
func (s *Service) GetPolicyVersion(ctx context.Context, a Actor, id string) (*PolicyVersion, error) {
	if !a.Active() {
		return nil, ErrNotFound
	}
	if err := s.refreshPolicies(ctx); err != nil {
		return nil, err
	}
	v, err := s.version(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	concerned, err := s.mine(ctx, a, v)
	if err != nil {
		return nil, err
	}
	if !Decide(a, ActPolicyRead, Fact{Assigned: concerned}) {
		s.auditDeny(ctx, a, "read", "policy-version:"+id, nil)
		return nil, ErrNotFound
	}
	return v, nil
}

// AcknowledgePolicy records that the caller acknowledged the version whose content hash they name.
// Only for oneself: nobody, hr included, can acknowledge for another person. Repeating it returns
// the first record.
func (s *Service) AcknowledgePolicy(ctx context.Context, a Actor, versionID, contentHash string) (*PolicyAck, error) {
	if !a.HasPerson || !Decide(a, ActPolicyAck, Fact{Assigned: true}) {
		s.auditDeny(ctx, a, "acknowledge", "policy-version:"+versionID, nil)
		return nil, ErrForbidden
	}
	ack := &PolicyAck{VersionID: versionID, PersonID: a.PersonID}
	err := s.tx(ctx, func(tx *sqlTx) error {
		if err := s.syncPolicies(ctx, tx); err != nil {
			return err
		}
		var at int64
		err := tx.QueryRowContext(ctx, `SELECT id, sha256, acked_at FROM policy_acks WHERE version_id = ? AND person_id = ?`, versionID, a.PersonID).Scan(&ack.ID, &ack.SHA256, &at)
		if err == nil {
			if contentHash != ack.SHA256 {
				return conflict("the content hash does not match the version")
			}
			ack.AcknowledgedAt = rfc3339(at)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var due, hash, title, body string
		err = tx.QueryRowContext(ctx, `SELECT x.due_on, v.sha256, v.title, v.body FROM policy_assignments x JOIN policy_versions v ON v.id = x.version_id
			WHERE x.version_id = ? AND x.person_id = ?`, versionID, a.PersonID).Scan(&due, &hash, &title, &body)
		if errors.Is(err, sql.ErrNoRows) {
			// Replaced while they were reading: say so, but only to somebody asked about the policy.
			var newer int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM policy_assignments x JOIN policy_versions n ON n.id = x.version_id
				JOIN policy_versions o ON o.policy_id = n.policy_id WHERE o.id = ? AND x.person_id = ?`, versionID, a.PersonID).Scan(&newer); err != nil {
				return err
			}
			if newer > 0 {
				return conflict("a newer version has been published: read and acknowledge that one")
			}
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if contentHash != hash || PolicyHash(title, body) != hash {
			return conflict("the content hash does not match the version")
		}
		now := s.now().Unix()
		ack.ID, ack.SHA256, ack.AcknowledgedAt = newID("pack"), hash, rfc3339(now)
		if _, err := tx.ExecContext(ctx, `INSERT INTO policy_acks (id, version_id, person_id, sha256, due_on, acked_at) VALUES (?,?,?,?,?,?)`,
			ack.ID, versionID, a.PersonID, hash, due, now); err != nil {
			return err
		}
		return s.auditIn(ctx, tx, a, "acknowledge", "policy-version:"+versionID, []string{"sha256:" + hash})
	})
	if err != nil {
		return nil, err
	}
	return ack, nil
}

// ---- hr views ------------------------------------------------------------------------------

// ListPolicies lists every policy with the completion of its newest version. hr or admin.
func (s *Service) ListPolicies(ctx context.Context, a Actor) ([]PolicySummary, error) {
	if !Decide(a, ActPolicyReport, Fact{}) {
		return nil, ErrForbidden
	}
	if err := s.refreshPolicies(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.policy_id, v.id, v.version, v.title, pol.archived_at IS NOT NULL,
		(SELECT COUNT(*) FROM policy_assignments x WHERE x.version_id = v.id),
		(SELECT COUNT(*) FROM policy_assignments x JOIN policy_acks k ON k.version_id = x.version_id AND k.person_id = x.person_id WHERE x.version_id = v.id),
		(SELECT COUNT(*) FROM policy_assignments x WHERE x.version_id = v.id AND x.due_on < ?
			AND NOT EXISTS (SELECT 1 FROM policy_acks k WHERE k.version_id = x.version_id AND k.person_id = x.person_id))
		FROM policy_versions v JOIN policies pol ON pol.id = v.policy_id
		WHERE v.version = (SELECT MAX(version) FROM policy_versions WHERE policy_id = v.policy_id)
		ORDER BY pol.archived_at IS NOT NULL, v.title, v.policy_id`, s.today())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PolicySummary{}
	for rows.Next() {
		var p PolicySummary
		if err := rows.Scan(&p.PolicyID, &p.VersionID, &p.Version, &p.Title, &p.Archived, &p.Required, &p.Acknowledged, &p.Overdue); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PolicyVersions returns every version of a policy, newest first. hr or admin.
func (s *Service) PolicyVersions(ctx context.Context, a Actor, policyID string) ([]PolicyVersion, error) {
	if !Decide(a, ActPolicyReport, Fact{}) {
		return nil, ErrForbidden
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM policy_versions WHERE policy_id = ? ORDER BY version DESC`, policyID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, ErrNotFound
	}
	out := make([]PolicyVersion, 0, len(ids))
	for _, id := range ids {
		v, err := s.version(ctx, s.db, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// PolicyCompletion is the completion and evidence view of a version. For a replaced or archived
// version it holds the acknowledgements only: who was asked is not kept. hr or admin; audited.
func (s *Service) PolicyCompletion(ctx context.Context, a Actor, versionID string) (*PolicyReport, error) {
	if !Decide(a, ActPolicyReport, Fact{}) {
		s.auditDeny(ctx, a, "read", "policy-report:"+versionID, nil)
		return nil, ErrForbidden
	}
	if err := s.refreshPolicies(ctx); err != nil {
		return nil, err
	}
	v, err := s.version(ctx, s.db, versionID)
	if err != nil {
		return nil, err
	}
	rep := &PolicyReport{ContentIntact: PolicyHash(v.Title, v.Body) == v.SHA256, People: []PolicyReportRow{}}
	v.Body = ""
	rep.Version = *v
	// Open ones first, then by due date; people in the order they were recorded.
	rows, err := s.db.QueryContext(ctx, `SELECT r.person_id, r.due_on, r.acked_at, r.sha256, r.required FROM (
		SELECT x.person_id AS person_id, x.due_on AS due_on, COALESCE(k.acked_at, 0) AS acked_at, COALESCE(k.sha256, '') AS sha256, 1 AS required
		FROM policy_assignments x LEFT JOIN policy_acks k ON k.version_id = x.version_id AND k.person_id = x.person_id WHERE x.version_id = ?
		UNION ALL SELECT k.person_id, k.due_on, k.acked_at, k.sha256, 0 FROM policy_acks k
		WHERE k.version_id = ? AND NOT EXISTS (SELECT 1 FROM policy_assignments x WHERE x.version_id = k.version_id AND x.person_id = k.person_id)
	) r JOIN people p ON p.id = r.person_id ORDER BY r.acked_at, r.due_on, p.seq`, versionID, versionID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r PolicyReportRow
		var at int64
		if err := rows.Scan(&r.PersonID, &r.DueDate, &at, &r.SHA256, &r.Required); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.Status = s.ackStatus(r.DueDate, at > 0)
		if at > 0 {
			r.AcknowledgedAt = rfc3339(at)
		}
		if r.Required {
			rep.Required++
			switch r.Status {
			case AckAcknowledged:
				rep.Acknowledged++
			case AckOverdue:
				rep.Overdue++
			}
		}
		rep.People = append(rep.People, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.auditRead(ctx, a, "policy-report:"+versionID, nil); err != nil {
		return nil, err
	}
	return rep, nil
}

// OverduePolicies lists every late acknowledgement, longest overdue first. hr or admin.
func (s *Service) OverduePolicies(ctx context.Context, a Actor) ([]PolicyOverdue, error) {
	if !Decide(a, ActPolicyReport, Fact{}) {
		s.auditDeny(ctx, a, "read", "policy-overdue", nil)
		return nil, ErrForbidden
	}
	if err := s.refreshPolicies(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.policy_id, v.id, v.title, x.person_id, x.due_on FROM policy_assignments x JOIN policy_versions v ON v.id = x.version_id
		WHERE x.due_on < ? AND NOT EXISTS (SELECT 1 FROM policy_acks k WHERE k.version_id = x.version_id AND k.person_id = x.person_id)
		ORDER BY x.due_on, v.title, (SELECT seq FROM people WHERE id = x.person_id)`, s.today())
	if err != nil {
		return nil, err
	}
	out := []PolicyOverdue{}
	for rows.Next() {
		var o PolicyOverdue
		if err := rows.Scan(&o.PolicyID, &o.VersionID, &o.Title, &o.PersonID, &o.DueDate); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, o)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.auditRead(ctx, a, "policy-overdue", nil); err != nil {
		return nil, err
	}
	return out, nil
}

// CanManagePolicies reports whether the actor may publish policies and see who has acknowledged
// them; the UI draws the links to those pages only then.
func (s *Service) CanManagePolicies(a Actor) bool {
	return Decide(a, ActPolicyManage, Fact{}) && Decide(a, ActPolicyReport, Fact{})
}
