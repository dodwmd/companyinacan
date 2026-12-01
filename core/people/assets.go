package people

// Equipment and asset register (specs/083-assets): the company's laptops, phones, licences and the
// like, who holds each and who held it before. The register records facts a person enters; nothing
// here assigns, returns or revokes anything by itself.

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// AssetCategories lists the kinds of item the register knows.
var AssetCategories = []string{"laptop", "phone", "tablet", "monitor", "licence", "access", "other"}

// Asset states, derived from the item and its assignments.
const (
	AssetAvailable = "available"
	AssetAssigned  = "assigned"
	AssetRetired   = "retired"
)

// How an assignment ended.
const (
	OutcomeReturned    = "returned"
	OutcomeNotReturned = "not_returned" // lost, stolen or written off; the item is retired
)

const (
	assetPageSize = 100
	maxLeavers    = 200
	maxUnlinked   = 200
)

var assetIDRe = regexp.MustCompile(`^ast_[0-9a-f]{24}$`)

// AssetInput records a new item.
type AssetInput struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	Tag      string `json:"tag"`
	Serial   string `json:"serial"`
}

// Asset is one item of the register.
type Asset struct {
	ID        string `json:"id"`
	Category  string `json:"category"`
	Name      string `json:"name"`
	Tag       string `json:"tag,omitempty"`
	Serial    string `json:"serial,omitempty"`
	State     string `json:"state"`
	RetiredOn string `json:"retired_on,omitempty"`
	// The open assignment, if any. HolderID is empty when the holder has since been erased.
	AssignmentID string       `json:"assignment_id,omitempty"`
	HolderID     string       `json:"holder_id,omitempty"`
	AssignedOn   string       `json:"assigned_on,omitempty"`
	History      []Assignment `json:"history,omitempty"`
}

// Assignment is one period during which somebody held an item.
type Assignment struct {
	ID         string `json:"id"`
	AssetID    string `json:"asset_id"`
	PersonID   string `json:"person_id,omitempty"`
	AssignedOn string `json:"assigned_on"`
	AssignedBy string `json:"assigned_by"`
	ReturnedOn string `json:"returned_on,omitempty"`
	ReturnedBy string `json:"returned_by,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
}

// PersonAsset is an item as shown to or about one person: nothing about anybody else.
type PersonAsset struct {
	AssignmentID string `json:"assignment_id"`
	AssetID      string `json:"asset_id"`
	Category     string `json:"category"`
	Name         string `json:"name"`
	Tag          string `json:"tag,omitempty"`
	Serial       string `json:"serial,omitempty"`
	AssignedOn   string `json:"assigned_on"`
	ReturnedOn   string `json:"returned_on,omitempty"`
	Outcome      string `json:"outcome,omitempty"`
}

// PersonAssets is what a person holds and held.
type PersonAssets struct {
	Held []PersonAsset `json:"held"`
	Past []PersonAsset `json:"past"`
}

// Leaver is somebody who is leaving or has left, with what they still hold beside their
// offboarding checklist.
type Leaver struct {
	PersonID string        `json:"person_id"`
	Status   Status        `json:"status"`
	EndDate  string        `json:"end_date,omitempty"`
	Held     []PersonAsset `json:"held"`
	Tasks    []Task        `json:"offboarding_tasks"`
}

// LeaverReport lists leavers, and the items whose holder has been erased and which were never
// recorded as returned.
type LeaverReport struct {
	Leavers   []Leaver `json:"leavers"`
	Unlinked  []Asset  `json:"unlinked"`
	Truncated bool     `json:"truncated"`
}

// CanManageAssets reports whether the actor keeps the register. It audits nothing: the UI asks it to
// decide what to show.
func (s *Service) CanManageAssets(a Actor) bool { return Decide(a, ActAssetManage, Fact{}) }

func (s *Service) manageAssets(ctx context.Context, a Actor, action, resource string) error {
	if !Decide(a, ActAssetManage, Fact{}) {
		s.auditDeny(ctx, a, action, resource, nil)
		return ErrForbidden
	}
	return nil
}

// assetAccess guards a single item: to anyone who does not keep the register it does not exist.
func (s *Service) assetAccess(ctx context.Context, a Actor, action, id string) error {
	if !assetIDRe.MatchString(id) {
		return ErrNotFound
	}
	if err := s.manageAssets(ctx, a, action, "asset:"+id); err != nil {
		return ErrNotFound
	}
	return nil
}

const assetCols = `a.id, a.category, a.name, a.tag, a.serial, a.retired_on, COALESCE(o.id,''), COALESCE(o.person_id,''), COALESCE(o.assigned_on,'')`

const assetFrom = ` FROM assets a LEFT JOIN asset_assignments o ON o.asset_id = a.id AND o.returned_on = ''`

func scanAsset(sc interface{ Scan(...any) error }, extra ...any) (Asset, error) {
	var x Asset
	err := sc.Scan(append([]any{&x.ID, &x.Category, &x.Name, &x.Tag, &x.Serial, &x.RetiredOn, &x.AssignmentID, &x.HolderID, &x.AssignedOn}, extra...)...)
	switch {
	case x.RetiredOn != "":
		x.State = AssetRetired
	case x.AssignmentID != "":
		x.State = AssetAssigned
	default:
		x.State = AssetAvailable
	}
	return x, err
}

func readAsset(ctx context.Context, q querier, id string) (*Asset, error) {
	x, err := scanAsset(q.QueryRowContext(ctx, `SELECT `+assetCols+assetFrom+` WHERE a.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &x, nil
}

// CreateAsset records an item. hr or admin only.
func (s *Service) CreateAsset(ctx context.Context, a Actor, in AssetInput) (*Asset, error) {
	if err := s.manageAssets(ctx, a, "create", "asset"); err != nil {
		return nil, err
	}
	in.Name, in.Tag, in.Serial = strings.TrimSpace(in.Name), strings.TrimSpace(in.Tag), strings.TrimSpace(in.Serial)
	if !slices.Contains(AssetCategories, in.Category) {
		return nil, invalid("category must be one of %s", strings.Join(AssetCategories, ", "))
	}
	if err := validLine("name", in.Name, 100, true); err != nil {
		return nil, err
	}
	if err := validLine("tag", in.Tag, 60, false); err != nil {
		return nil, err
	}
	if err := validLine("serial", in.Serial, 100, false); err != nil {
		return nil, err
	}
	id := newID("ast")
	err := s.tx(ctx, func(tx *sqlTx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO assets (id, category, name, tag, serial, created_at, created_by) VALUES (?,?,?,?,?,?,?)`,
			id, in.Category, in.Name, in.Tag, in.Serial, s.now().Unix(), a.auditID()); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return conflict("another item already has that tag")
			}
			return err
		}
		return s.auditIn(ctx, tx, a, "create", "asset:"+id, nil)
	})
	if err != nil {
		return nil, err
	}
	return &Asset{ID: id, Category: in.Category, Name: in.Name, Tag: in.Tag, Serial: in.Serial, State: AssetAvailable}, nil
}

// ListAssets lists the register in the order items were recorded. hr or admin only. next is 0 on
// the last page.
func (s *Service) ListAssets(ctx context.Context, a Actor, after int64, limit int) (out []Asset, next int64, err error) {
	if err := s.manageAssets(ctx, a, "read", "asset"); err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > assetPageSize {
		limit = assetPageSize
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+assetCols+`, a.seq`+assetFrom+` WHERE a.seq > ? ORDER BY a.seq LIMIT ?`, after, limit+1)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out = []Asset{}
	var last int64
	for rows.Next() {
		var seq int64
		x, err := scanAsset(rows, &seq)
		if err != nil {
			return nil, 0, err
		}
		if len(out) == limit {
			next = last
			break
		}
		out, last = append(out, x), seq
	}
	return out, next, rows.Err()
}

// GetAsset returns an item with its assignment history. hr or admin only.
func (s *Service) GetAsset(ctx context.Context, a Actor, id string) (*Asset, error) {
	if err := s.assetAccess(ctx, a, "read", id); err != nil {
		return nil, err
	}
	x, err := readAsset(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, asset_id, COALESCE(person_id,''), assigned_on, assigned_by, returned_on, returned_by, outcome
		FROM asset_assignments WHERE asset_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	x.History = []Assignment{}
	for rows.Next() {
		var h Assignment
		if err := rows.Scan(&h.ID, &h.AssetID, &h.PersonID, &h.AssignedOn, &h.AssignedBy, &h.ReturnedOn, &h.ReturnedBy, &h.Outcome); err != nil {
			return nil, err
		}
		x.History = append(x.History, h)
	}
	return x, rows.Err()
}

// assetDate is the date of an assignment, return or retirement: today unless given, never in the
// future and never before the item's history so far.
func (s *Service) assetDate(ctx context.Context, q querier, assetID, date string) (string, error) {
	if date == "" {
		date = s.today()
	}
	if err := validDate(date); err != nil {
		return "", err
	}
	if date > s.today() {
		return "", invalid("the date cannot be in the future")
	}
	var last string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(MAX(assigned_on, returned_on)), '') FROM asset_assignments WHERE asset_id = ?`, assetID).Scan(&last); err != nil {
		return "", err
	}
	if date < last {
		return "", invalid("the date cannot be before %s, the latest entry for this item", last)
	}
	return date, nil
}

// AssignAsset hands an available item to somebody in the directory who is onboarding, active, on
// leave or offboarding. hr or admin only.
func (s *Service) AssignAsset(ctx context.Context, a Actor, id, personID, date string) (*Asset, error) {
	if err := s.assetAccess(ctx, a, "assign", id); err != nil {
		return nil, err
	}
	var out *Asset
	err := s.tx(ctx, func(tx *sqlTx) error {
		x, err := readAsset(ctx, tx, id)
		if err != nil {
			return err
		}
		switch x.State {
		case AssetRetired:
			return conflict("the item is retired")
		case AssetAssigned:
			return conflict("the item is already assigned; record its return first")
		}
		var status string
		var erased sql.NullInt64
		err = tx.QueryRowContext(ctx, `SELECT status, erased_at FROM people WHERE id = ?`, personID).Scan(&status, &erased)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid("no such person")
		}
		if err != nil {
			return err
		}
		if st := Status(status); erased.Valid || st == StCandidate || st == StFormer {
			return conflict("items cannot be assigned to a %s record", status)
		}
		day, err := s.assetDate(ctx, tx, id, date)
		if err != nil {
			return err
		}
		asg := newID("asg")
		if _, err := tx.ExecContext(ctx, `INSERT INTO asset_assignments (id, asset_id, person_id, assigned_on, assigned_by) VALUES (?,?,?,?,?)`,
			asg, id, personID, day, a.auditID()); err != nil {
			return err
		}
		if err := s.auditIn(ctx, tx, a, "assign", "asset:"+id, nil); err != nil {
			return err
		}
		x.State, x.AssignmentID, x.HolderID, x.AssignedOn = AssetAssigned, asg, personID, day
		out = x
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) closeAssignment(ctx context.Context, tx *sqlTx, a Actor, assignmentID, day, outcome string) error {
	_, err := tx.ExecContext(ctx, `UPDATE asset_assignments SET returned_on = ?, returned_by = ?, outcome = ? WHERE id = ? AND returned_on = ''`,
		day, a.auditID(), outcome, assignmentID)
	return err
}

// ReturnAsset records that the item came back. assignmentID names the assignment the caller means,
// so that a stale page cannot end a newer one. hr or admin only.
func (s *Service) ReturnAsset(ctx context.Context, a Actor, id, assignmentID, date string) (*Asset, error) {
	if err := s.assetAccess(ctx, a, "return", id); err != nil {
		return nil, err
	}
	var out *Asset
	err := s.tx(ctx, func(tx *sqlTx) error {
		x, err := readAsset(ctx, tx, id)
		if err != nil {
			return err
		}
		if x.AssignmentID == "" || x.AssignmentID != assignmentID {
			return conflict("that assignment is not open; look at the item again")
		}
		day, err := s.assetDate(ctx, tx, id, date)
		if err != nil {
			return err
		}
		if err := s.closeAssignment(ctx, tx, a, assignmentID, day, OutcomeReturned); err != nil {
			return err
		}
		if err := s.auditIn(ctx, tx, a, "return", "asset:"+id, nil); err != nil {
			return err
		}
		x.State, x.AssignmentID, x.HolderID, x.AssignedOn = AssetAvailable, "", "", ""
		out = x
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RetireAsset takes an item out of use for good. An item somebody still holds is retired only when
// the caller names the open assignment as never coming back (lost, stolen, written off). hr or
// admin only.
func (s *Service) RetireAsset(ctx context.Context, a Actor, id, notReturned, date string) (*Asset, error) {
	if err := s.assetAccess(ctx, a, "retire", id); err != nil {
		return nil, err
	}
	var out *Asset
	err := s.tx(ctx, func(tx *sqlTx) error {
		x, err := readAsset(ctx, tx, id)
		if err != nil {
			return err
		}
		if x.State == AssetRetired {
			return conflict("the item is already retired")
		}
		if x.AssignmentID != notReturned {
			if notReturned == "" {
				return conflict("the item is assigned; record its return, or retire it as not returned")
			}
			return conflict("that assignment is not open; look at the item again")
		}
		day, err := s.assetDate(ctx, tx, id, date)
		if err != nil {
			return err
		}
		var fields []string
		if notReturned != "" {
			if err := s.closeAssignment(ctx, tx, a, notReturned, day, OutcomeNotReturned); err != nil {
				return err
			}
			fields = []string{OutcomeNotReturned}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE assets SET retired_on = ?, retired_by = ? WHERE id = ?`, day, a.auditID(), id); err != nil {
			return err
		}
		if err := s.auditIn(ctx, tx, a, "retire", "asset:"+id, fields); err != nil {
			return err
		}
		x.State, x.RetiredOn, x.AssignmentID, x.HolderID, x.AssignedOn = AssetRetired, day, "", "", ""
		out = x
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) assetsOf(ctx context.Context, personID string) (*PersonAssets, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, a.id, a.category, a.name, a.tag, a.serial, o.assigned_on, o.returned_on, o.outcome
		FROM asset_assignments o JOIN assets a ON a.id = o.asset_id WHERE o.person_id = ? ORDER BY o.seq`, personID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := &PersonAssets{Held: []PersonAsset{}, Past: []PersonAsset{}}
	for rows.Next() {
		var p PersonAsset
		if err := rows.Scan(&p.AssignmentID, &p.AssetID, &p.Category, &p.Name, &p.Tag, &p.Serial, &p.AssignedOn, &p.ReturnedOn, &p.Outcome); err != nil {
			return nil, err
		}
		if p.ReturnedOn == "" {
			out.Held = append(out.Held, p)
		} else {
			out.Past = append(out.Past, p)
		}
	}
	return out, rows.Err()
}

// AssetsOfPerson lists what a person holds and held: for the person themself, hr and admin, not for
// their manager.
func (s *Service) AssetsOfPerson(ctx context.Context, a Actor, personID string) (*PersonAssets, error) {
	f, _, err := s.personFact(ctx, a, personID)
	if err != nil {
		return nil, err
	}
	if !Decide(a, ActAssetRead, f) {
		s.auditDeny(ctx, a, "read", "assets:"+personID, nil)
		return nil, ErrForbidden
	}
	return s.assetsOf(ctx, personID)
}

// AssetLeavers lists the former people who still hold something, then the people who are
// offboarding, each with what they hold and their offboarding checklist. hr or admin only.
func (s *Service) AssetLeavers(ctx context.Context, a Actor) (*LeaverReport, error) {
	if err := s.manageAssets(ctx, a, "read", "asset-leavers"); err != nil {
		return nil, err
	}
	rep := &LeaverReport{Leavers: []Leaver{}, Unlinked: []Asset{}}
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.status, p.end_date FROM people p WHERE p.erased_at IS NULL AND (p.status = ? OR (p.status = ?
		AND EXISTS (SELECT 1 FROM asset_assignments o WHERE o.person_id = p.id AND o.returned_on = '')))
		ORDER BY CASE WHEN p.status = ? THEN 0 ELSE 1 END, p.seq LIMIT ?`, string(StOffboarding), string(StFormer), string(StFormer), maxLeavers+1)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var l Leaver
		if err := rows.Scan(&l.PersonID, &l.Status, &l.EndDate); err != nil {
			_ = rows.Close()
			return nil, err
		}
		rep.Leavers = append(rep.Leavers, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(rep.Leavers) > maxLeavers {
		rep.Leavers, rep.Truncated = rep.Leavers[:maxLeavers], true
	}
	for i := range rep.Leavers {
		l := &rep.Leavers[i]
		pa, err := s.assetsOf(ctx, l.PersonID)
		if err != nil {
			return nil, err
		}
		l.Held = pa.Held
		if l.Tasks, err = s.offboardingTasks(ctx, l.PersonID); err != nil {
			return nil, err
		}
	}
	urows, err := s.db.QueryContext(ctx, `SELECT `+assetCols+assetFrom+` WHERE o.id IS NOT NULL AND o.person_id IS NULL ORDER BY a.seq LIMIT ?`, maxUnlinked+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = urows.Close() }()
	for urows.Next() {
		x, err := scanAsset(urows)
		if err != nil {
			return nil, err
		}
		rep.Unlinked = append(rep.Unlinked, x)
	}
	if len(rep.Unlinked) > maxUnlinked {
		rep.Unlinked, rep.Truncated = rep.Unlinked[:maxUnlinked], true
	}
	return rep, urows.Err()
}

func (s *Service) offboardingTasks(ctx context.Context, personID string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskCols+` FROM checklist_tasks t JOIN checklists c ON c.id = t.checklist_id
		WHERE c.person_id = ? AND c.kind = 'offboarding' ORDER BY c.created_at, c.id, t.ord`, personID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
