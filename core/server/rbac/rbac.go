// Package rbac is can-core's role-based access control (SPEC §3.7, epic E11a).
//
// Modules declare permissions and default role grants in module.yaml (`permissions`, `roles`);
// the operator assigns roles to subjects and may override a role's grants. Subjects are strings:
// "user:<admin username>" for people who sign in to the admin UI and "party:<id>" for everyone
// else. Roles come from the manifests of enabled modules plus the built-in roles below; the
// built-in `owner` role is the break-glass role and holds every permission.
//
// Check is what modules call (through the module API) and what the admin UI enforces. It fails
// closed: any error, unknown subject, unknown permission or unscoped question about a scoped
// grant answers "no". Answers are cached per subject for DefaultTTL; every change made through
// this package invalidates the cache at once, a change made by re-registering a module becomes
// visible within the TTL.
package rbac

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// Owner is the break-glass role: every permission, cannot be edited, never left without a holder.
const Owner = "owner"

// Wildcard is the permission of the owner role.
const Wildcard = "*"

// Override effects.
const (
	EffectGrant  = "grant"
	EffectRevoke = "revoke"
	EffectReset  = "reset" // removes the override, restoring the manifest default
)

// Platform permissions enforced by can-core itself.
const (
	PermView          = "platform.view"       // module list, events, leads, dashboard
	PermAudit         = "platform.audit"      // read, verify and export the audit log
	PermManage        = "rbac.manage"         // assign roles, override grants
	PermApprovalAdmin = "approvals.admin"     // see and cancel any approval request
	PermNotifyAdmin   = "notifications.admin" // delivery log of everyone's notifications
	PermOperate       = "platform.operate"    // requeue deliveries, change lead status, change modules and their settings
	PermSetup         = "platform.setup"      // onboarding wizard: company identity, domain, email relay (owner only by default)
	PermPurge         = "platform.purge"      // destroy a disabled module's data (owner only by default)
	PermExport        = "platform.export"     // download all company data (owner only by default)
	PermWebhooks      = "platform.webhooks"   // send company events to outside addresses (owner only by default)
)

// builtin roles besides owner. Least privilege: a new admin user holds none of them.
var builtin = map[string][]string{
	Owner:      {Wildcard},
	"operator": {PermView, PermOperate, PermAudit, PermApprovalAdmin, PermNotifyAdmin},
	"auditor":  {PermView, PermAudit},
}

// DefaultTTL bounds how long a cached answer lives.
const DefaultTTL = 30 * time.Second

const maxCacheEntries = 2048

// Errors.
var (
	ErrUnknownRole = errors.New("unknown role")
	ErrLastOwner   = errors.New("the last owner cannot be removed")
	ErrInvalid     = errors.New("invalid argument")
	// ErrForbidden is returned when the actor may not make the change (owner changes need an owner,
	// nobody grants themselves a role).
	ErrForbidden = errors.New("not allowed to make this change")
)

// CLIActor is the audit actor of `can-core admin roles`, the break-glass path inside the pod: it
// may do what owners do, because it exists for installations that have no working owner.
//
// The value is not a possible admin username (usernames cannot contain ':'), and the privilege only
// exists on a Service built with Options.BreakGlass, which only the CLI does: an admin user who
// happens to carry any name never gets it.
const CLIActor = "can-core:cli"

var (
	subjectRe = regexp.MustCompile(`^(user|party):[A-Za-z0-9_.@-]{1,64}$`)
	roleRe    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}(:[a-z][a-z0-9-]{0,39})?$`)
	scopeRe   = regexp.MustCompile(`^[A-Za-z0-9_./:-]{1,128}(/\*)?$`)
	permRe    = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9-]+)+$`)
)

// ValidSubject reports whether s is a well-formed subject.
func ValidSubject(s string) bool { return subjectRe.MatchString(s) }

// Appender is the audit write interface (audit.Log satisfies it).
type Appender interface {
	AppendTx(ctx context.Context, tx *sql.Tx, e audit.Entry) (audit.Record, error)
}

// Options configure a Service.
type Options struct {
	Now func() time.Time
	TTL time.Duration
	// BreakGlass lets the CLIActor change owners and assign roles without being an owner. Only the
	// `can-core admin roles` command sets it.
	BreakGlass bool
}

// Assignment is one role held by a subject.
type Assignment struct {
	Subject   string    `json:"subject"`
	Role      string    `json:"role"`
	Scope     string    `json:"scope,omitempty"`
	GrantedBy string    `json:"granted_by"`
	GrantedAt time.Time `json:"granted_at"`
}

// QualifyRole names a module's role: roles are namespaced by the declaring module ("work:viewer"),
// so two modules that both define "viewer" define two roles. Built-in roles stay unqualified. A role
// that already carries a module prefix is returned as it is.
func QualifyRole(module, role string) string {
	if role == "" || strings.Contains(role, ":") || config.IsBuiltinRole(role) {
		return role
	}
	return module + ":" + role
}

// Role is a role with its effective permissions.
type Role struct {
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	Sources     []string `json:"sources"` // module ids and "builtin"
	Overrides   []string `json:"overrides,omitempty"`
}

// Service is the RBAC service.
type Service struct {
	db    *store.DB
	audit Appender
	now   func() time.Time
	ttl   time.Duration
	opt   Options

	mu     sync.Mutex
	dataV  int64                      // PRAGMA data_version when the caches were filled
	roles  map[string]map[string]bool // role -> permissions, nil when stale
	rolesT time.Time
	rolesS map[string][]string // role -> sources
	subj   map[string]subjEntry
}

type subjEntry struct {
	at      time.Time
	assigns []Assignment
}

// New returns a Service.
func New(db *store.DB, a Appender, opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.TTL == 0 {
		opt.TTL = DefaultTTL
	}
	return &Service{db: db, audit: a, now: opt.Now, ttl: opt.TTL, opt: opt, subj: map[string]subjEntry{}}
}

// Invalidate drops every cached answer.
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.roles, s.subj = nil, map[string]subjEntry{}
	s.mu.Unlock()
}

// withheld lists role grants a module manifest may carry that can-core must not honour. finance up
// to this change gave its employee role finance.write, meant for finance's own own_only tokens; a
// can-core personal access token or launch ticket is never own-only, so it was full write access to
// every party and project. Installed modules keep their recorded manifest until upgraded, hence
// the rule here as well as in the manifest. An operator's explicit override still applies.
var withheld = map[[3]string]bool{{"finance", "employee", "finance.write"}: true}

// loadRoles builds the role table from builtin roles, enabled modules' manifests and overrides.
// Only a built-in or an enabled module makes a role exist: an override left behind by a disabled or
// removed module gives nothing and does not make its role known.
func (s *Service) loadRoles(ctx context.Context) (map[string]map[string]bool, map[string][]string, error) {
	roles, sources, err := s.baseRoles(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT role, permission, effect FROM rbac_overrides ORDER BY role, permission LIMIT 5000`)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r, p, eff string
		if err := rows.Scan(&r, &p, &eff); err != nil {
			return nil, nil, err
		}
		if r == Owner || roles[r] == nil {
			continue
		}
		if eff != EffectGrant {
			delete(roles[r], p)
			continue
		}
		roles[r][p] = true
		if !slices.Contains(sources[r], "operator") {
			sources[r] = append(sources[r], "operator")
		}
	}
	return roles, sources, rows.Err()
}

// baseRoles is the role table before the operator's overrides.
func (s *Service) baseRoles(ctx context.Context) (map[string]map[string]bool, map[string][]string, error) {
	roles := map[string]map[string]bool{}
	sources := map[string][]string{}
	add := func(role, perm, src string) {
		if roles[role] == nil {
			roles[role] = map[string]bool{}
		}
		roles[role][perm] = true
		seen := false
		for _, x := range sources[role] {
			seen = seen || x == src
		}
		if !seen {
			sources[role] = append(sources[role], src)
		}
	}
	for r, ps := range builtin {
		for _, p := range ps {
			add(r, p, "builtin")
		}
	}
	mods, err := s.db.ListModules(ctx)
	if err != nil {
		return nil, nil, err
	}
	// A permission declared by two enabled modules belongs to neither: the registry
	// refuses such a pair, and if one exists anyway (rows written around it) the contested name
	// grants nothing rather than letting one module hand out another's permission.
	permOwners := map[string]int{}
	for _, m := range mods {
		if m.State != store.StateEnabled {
			continue
		}
		for _, p := range m.Manifest.Permissions {
			permOwners[p]++
		}
	}
	for _, m := range mods {
		if m.State != store.StateEnabled {
			continue
		}
		declared := map[string]bool{}
		for _, p := range m.Manifest.Permissions {
			declared[p] = true
		}
		for name, ps := range m.Manifest.Roles {
			if config.IsBuiltinRole(name) {
				continue // module roles never merge into built-in roles
			}
			r := QualifyRole(m.ID, name) // and never into another module's role of the same name
			if roles[r] == nil {
				roles[r] = map[string]bool{}
				sources[r] = append(sources[r], m.ID)
			}
			for _, p := range ps {
				// Defence in depth behind validate and the registry: a role grants only
				// permissions its own manifest declares, never platform ones.
				if declared[p] && !config.IsReservedPermission(p) && permOwners[p] == 1 && !withheld[[3]string{m.ID, name, p}] {
					add(r, p, m.ID)
				}
			}
		}
	}
	return roles, sources, nil
}

// sync drops every cache when another connection (the CLI, `can apply`) changed the database since
// the caches were filled: PRAGMA data_version changes exactly then, so revocations made outside
// this process are seen at once, not after the TTL.
func (s *Service) sync(ctx context.Context) error {
	var v int64
	if err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
		return err
	}
	s.mu.Lock()
	if v != s.dataV {
		s.dataV = v
		s.roles, s.subj = nil, map[string]subjEntry{}
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) roleTable(ctx context.Context) (map[string]map[string]bool, map[string][]string, error) {
	if err := s.sync(ctx); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	if s.roles != nil && s.now().Sub(s.rolesT) < s.ttl {
		r, src := s.roles, s.rolesS
		s.mu.Unlock()
		return r, src, nil
	}
	s.mu.Unlock()
	r, src, err := s.loadRoles(ctx)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	s.roles, s.rolesS, s.rolesT = r, src, s.now()
	s.mu.Unlock()
	return r, src, nil
}

func (s *Service) assignments(ctx context.Context, subject string) ([]Assignment, error) {
	if err := s.sync(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if e, ok := s.subj[subject]; ok && s.now().Sub(e.at) < s.ttl {
		s.mu.Unlock()
		return e.assigns, nil
	}
	s.mu.Unlock()
	as, err := s.queryAssignments(ctx, `WHERE subject=?`, subject)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if len(s.subj) >= maxCacheEntries {
		s.subj = map[string]subjEntry{}
	}
	s.subj[subject] = subjEntry{at: s.now(), assigns: as}
	s.mu.Unlock()
	return as, nil
}

func (s *Service) queryAssignments(ctx context.Context, where string, args ...any) ([]Assignment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT subject, role, scope, granted_by, granted_at FROM rbac_assignments `+where+` ORDER BY subject, role, scope LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Assignment
	for rows.Next() {
		var a Assignment
		var at int64
		if err := rows.Scan(&a.Subject, &a.Role, &a.Scope, &a.GrantedBy, &at); err != nil {
			return nil, err
		}
		a.GrantedAt = time.Unix(at, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

func scopeMatches(scope, resource string) bool {
	switch {
	case scope == "":
		return true
	case resource == "":
		return false
	case strings.HasSuffix(scope, "/*"):
		return strings.HasPrefix(resource, strings.TrimSuffix(scope, "*")) && len(resource) > len(scope)-1
	default:
		return resource == scope
	}
}

// Check answers whether subject holds permission on resource (empty resource = unscoped question).
// Errors deny.
func (s *Service) Check(ctx context.Context, subject, permission, resource string) (bool, error) {
	if subject == "" || permission == "" {
		return false, nil
	}
	as, err := s.assignments(ctx, subject)
	if err != nil {
		return false, err
	}
	if len(as) == 0 {
		return false, nil
	}
	roles, _, err := s.roleTable(ctx)
	if err != nil {
		return false, err
	}
	for _, a := range as {
		if !scopeMatches(a.Scope, resource) {
			continue
		}
		if ps := roles[a.Role]; ps[Wildcard] || ps[permission] {
			return true, nil
		}
	}
	return false, nil
}

// HasRole reports whether subject holds the role without a scope. Scoped assignments answer
// resource questions in Check only; approver resolution and notification fan-out use this.
func (s *Service) HasRole(ctx context.Context, subject, role string) (bool, error) {
	as, err := s.assignments(ctx, subject)
	if err != nil {
		return false, err
	}
	for _, a := range as {
		if a.Role == role && a.Scope == "" {
			return true, nil
		}
	}
	return false, nil
}

// SubjectsWithRole lists up to limit subjects holding the role without a scope, in subject order.
func (s *Service) SubjectsWithRole(ctx context.Context, role string, limit int) ([]string, error) {
	if limit < 1 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT subject FROM rbac_assignments WHERE role=? AND scope='' ORDER BY subject LIMIT ?`, role, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var x string
		if err := rows.Scan(&x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SubjectAssignments lists the roles of one subject.
func (s *Service) SubjectAssignments(ctx context.Context, subject string) ([]Assignment, error) {
	return s.assignments(ctx, subject)
}

// Roles lists every role with its effective permissions.
func (s *Service) Roles(ctx context.Context) ([]Role, error) {
	roles, sources, err := s.roleTable(ctx)
	if err != nil {
		return nil, err
	}
	ov, err := s.overrides(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Role, 0, len(roles))
	for name, ps := range roles {
		r := Role{Name: name, Permissions: []string{}, Sources: append([]string{}, sources[name]...), Overrides: ov[name]}
		for p := range ps {
			r.Permissions = append(r.Permissions, p)
		}
		sort.Strings(r.Permissions)
		sort.Strings(r.Sources)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Service) overrides(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT role, effect || ' ' || permission FROM rbac_overrides ORDER BY role, permission LIMIT 5000`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var r, o string
		if err := rows.Scan(&r, &o); err != nil {
			return nil, err
		}
		out[r] = append(out[r], o)
	}
	return out, rows.Err()
}

func (s *Service) roleExists(ctx context.Context, role string) error {
	roles, _, err := s.roleTable(ctx)
	if err != nil {
		return err
	}
	if _, ok := roles[role]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownRole, role)
	}
	return nil
}

// Grant assigns role to subject (idempotent). scope is "" for everything or a resource prefix
// ending in /*.
func (s *Service) Grant(ctx context.Context, actor, subject, role, scope string) error {
	if !subjectRe.MatchString(subject) || !roleRe.MatchString(role) || (scope != "" && !scopeRe.MatchString(scope)) {
		return ErrInvalid
	}
	if role == Owner && scope != "" {
		return fmt.Errorf("%w: the owner role cannot be scoped", ErrInvalid)
	}
	if err := s.roleExists(ctx, role); err != nil {
		return err
	}
	// Read before the transaction: the single database connection cannot be used beside it.
	roles, _, err := s.roleTable(ctx)
	if err != nil {
		return err
	}
	approvers, err := s.approvalRoles(ctx)
	if err != nil && !s.breakGlass(actor) { // an unreadable policy never blocks the recovery path
		return err
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if !s.breakGlass(actor) && subject == "user:"+actor {
			return fmt.Errorf("%w: nobody assigns roles to themselves", ErrForbidden)
		}
		if role == Owner {
			if err := s.requireOwner(ctx, tx, actor); err != nil {
				return err
			}
		}
		if err := s.mayManage(ctx, tx, actor, subject); err != nil {
			return err
		}
		if err := s.holdsAll(ctx, tx, roles, approvers, actor, role, scope); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO rbac_assignments(subject, role, scope, granted_by, granted_at) VALUES (?,?,?,?,?)`,
			subject, role, scope, actor, s.db.Now().Unix())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		// Later set-up links go to the stored address. One that somebody else chose is forgotten when
		// the account gains a role.
		if name, ok := strings.CutPrefix(subject, "user:"); ok {
			cleared, err := store.ClearForeignEmail(ctx, tx, name, actor)
			if err != nil {
				return err
			}
			if cleared {
				if _, err := s.audit.AppendTx(ctx, tx, audit.Entry{Actor: actor, Action: "users.email.cleared", Target: subject}); err != nil {
					return err
				}
			}
		}
		_, err = s.audit.AppendTx(ctx, tx, audit.Entry{Actor: actor, Action: "rbac.grant", Target: subject, Detail: map[string]any{"role": role, "scope": scope}})
		return err
	})
	s.Invalidate()
	return err
}

func (s *Service) breakGlass(actor string) bool { return s.opt.BreakGlass && actor == CLIActor }

// requireOwner fails unless the actor is an unscoped owner (read inside the transaction, so
// concurrent changes cannot slip between the check and the write). The CLI actor passes: it is the
// recovery path for installations without a working owner.
func (s *Service) requireOwner(ctx context.Context, tx *sql.Tx, actor string) error {
	if s.breakGlass(actor) {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rbac_assignments WHERE subject=? AND role=? AND scope=''`, "user:"+actor, Owner).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: only an owner changes owners", ErrForbidden)
	}
	return nil
}

// mayManage refuses a change to an owner by anyone but an owner.
func (s *Service) mayManage(ctx context.Context, tx *sql.Tx, actor, subject string) error {
	owner, err := store.HoldsOwner(ctx, tx, subject)
	if err != nil || !owner {
		return err
	}
	return s.requireOwner(ctx, tx, actor)
}

// holdsAll fails unless the actor holds, on scope, every permission of role: nobody hands out more
// than they hold. Owners hold everything.
func (s *Service) holdsAll(ctx context.Context, tx *sql.Tx, roles map[string]map[string]bool, approvers roleNames, actor, role, scope string) error {
	if s.breakGlass(actor) {
		return nil
	}
	mine, err := assignmentsTx(ctx, tx, "user:"+actor)
	if err != nil {
		return err
	}
	if !covered(roles, approvers, mine, Assignment{Role: role, Scope: scope}) {
		return fmt.Errorf("%w: the role grants permissions you do not hold yourself", ErrForbidden)
	}
	return nil
}

func assignmentsTx(ctx context.Context, tx *sql.Tx, subject string) ([]Assignment, error) {
	rows, err := tx.QueryContext(ctx, `SELECT subject, role, scope FROM rbac_assignments WHERE subject=? LIMIT 2000`, subject)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Assignment
	for rows.Next() {
		var a Assignment
		if err := rows.Scan(&a.Subject, &a.Role, &a.Scope); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// scopeCovers reports whether an assignment on scope have reaches everything one on want does.
func scopeCovers(have, want string) bool {
	if have == "" || have == want {
		return true
	}
	return want != "" && strings.HasSuffix(have, "/*") && strings.HasPrefix(want, strings.TrimSuffix(have, "*"))
}

// roleNames are the roles that approvals name as approvers: full names, and bare names that match a
// role of any module.
type roleNames struct{ full, bare map[string]bool }

func (n roleNames) has(role string) bool {
	if n.full[role] {
		return true
	}
	_, short, found := strings.Cut(role, ":")
	if !found {
		short = role
	}
	return n.bare[short]
}

// approvalRoles reads who may approve by role: the company's policies, the policies of pending
// requests and the modules' default chains. A bare name in a policy means a role of the module of
// the request, which a policy alone does not say, so it counts for every module.
func (s *Service) approvalRoles(ctx context.Context) (roleNames, error) {
	n := roleNames{full: map[string]bool{}, bare: map[string]bool{}}
	rows, err := s.db.QueryContext(ctx, `SELECT policy_json FROM approval_policies
		UNION SELECT policy_json FROM approval_requests WHERE status='pending'`)
	if err != nil {
		return n, err
	}
	defer func() { _ = rows.Close() }()
	var policies []string
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return n, err
		}
		policies = append(policies, js)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return n, err
	}
	add := func(as []config.Approver) {
		for _, a := range as {
			switch {
			case a.Role == "":
			case strings.Contains(a.Role, ":"):
				n.full[a.Role] = true
			default:
				n.bare[a.Role] = true
			}
		}
	}
	for _, js := range policies {
		var p config.ApprovalPolicy
		if err := json.Unmarshal([]byte(js), &p); err != nil {
			return n, fmt.Errorf("reading an approval policy: %w", err) // fail closed
		}
		for _, st := range p.Steps {
			add(st.Approvers)
			add(st.Fallback)
		}
		add(p.EscalateTo)
	}
	mods, err := s.db.ListModules(ctx)
	if err != nil {
		return n, err
	}
	for _, m := range mods {
		for _, a := range m.Manifest.Approvals {
			for _, step := range a.DefaultChain {
				for _, c := range strings.Split(step, "|") { // `a|b`: b is a's fallback
					if c != "manager" && c != Owner { // owner is never assigned this way
						n.full[QualifyRole(m.ID, c)] = true
					}
				}
			}
		}
	}
	return n, nil
}

// covered reports whether the holder of mine already has everything want gives. Holding the same
// role covers it. Otherwise a role that no enabled module defines (its permissions are unknown, and
// return when the module does) is never covered, nor is an unscoped role that approvals name (it
// carries authority its permissions do not show); any other role needs each of its permissions.
func covered(roles map[string]map[string]bool, approvers roleNames, mine []Assignment, want Assignment) bool {
	for _, m := range mine {
		if m.Role == Owner && m.Scope == "" {
			return true
		}
	}
	if want.Role == Owner {
		return false
	}
	for _, m := range mine {
		if m.Role == want.Role && scopeCovers(m.Scope, want.Scope) {
			return true
		}
	}
	perms, known := roles[want.Role]
	if !known || (want.Scope == "" && approvers.has(want.Role)) {
		return false
	}
	for p := range perms {
		ok := false
		for _, m := range mine {
			if scopeCovers(m.Scope, want.Scope) && (roles[m.Role][Wildcard] || roles[m.Role][p]) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// Covers reports whether actor (a user name) holds everything target (a subject) holds, so that
// taking over target's sign-in would give actor nothing new. Only an owner covers an owner.
func (s *Service) Covers(ctx context.Context, actor, target string) (bool, error) {
	roles, _, err := s.roleTable(ctx)
	if err != nil {
		return false, err
	}
	approvers, err := s.approvalRoles(ctx)
	if err != nil {
		return false, err
	}
	mine, err := s.queryAssignments(ctx, `WHERE subject=?`, "user:"+actor)
	if err != nil {
		return false, err
	}
	theirs, err := s.queryAssignments(ctx, `WHERE subject=?`, target)
	if err != nil {
		return false, err
	}
	for _, a := range theirs {
		if !covered(roles, approvers, mine, a) {
			return false, nil
		}
	}
	return true, nil
}

// CanGrant reports whether actor (a user name) holds everything role gives (unscoped), for pages
// that offer only the roles a person could assign.
func (s *Service) CanGrant(ctx context.Context, actor, role string) (bool, error) {
	roles, _, err := s.roleTable(ctx)
	if err != nil {
		return false, err
	}
	approvers, err := s.approvalRoles(ctx)
	if err != nil {
		return false, err
	}
	mine, err := s.queryAssignments(ctx, `WHERE subject=?`, "user:"+actor)
	if err != nil {
		return false, err
	}
	return covered(roles, approvers, mine, Assignment{Role: role}), nil
}

// Revoke removes an assignment. Only an owner changes an owner, and the last owner who can sign in
// cannot be removed. In the same transaction the subject's personal access tokens, module sessions
// and (unless they removed their own role) admin sessions end.
func (s *Service) Revoke(ctx context.Context, actor, subject, role, scope string) error {
	if !subjectRe.MatchString(subject) || !roleRe.MatchString(role) {
		return ErrInvalid
	}
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := s.mayManage(ctx, tx, actor, subject); err != nil {
			return err
		}
		if role == Owner {
			if err := s.requireOwner(ctx, tx, actor); err != nil {
				return err
			}
			var mine int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rbac_assignments WHERE role=? AND scope=? AND subject=?`, Owner, scope, subject).Scan(&mine); err != nil {
				return err
			}
			if mine > 0 {
				if err := keepsAnOwner(ctx, tx, subject); err != nil {
					return err
				}
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM rbac_assignments WHERE subject=? AND role=? AND scope=?`, subject, role, scope)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		if err := store.EndAccess(ctx, tx, subject, s.db.Now(), subject == "user:"+actor); err != nil {
			return err
		}
		_, err = s.audit.AppendTx(ctx, tx, audit.Entry{Actor: actor, Action: "rbac.revoke", Target: subject, Detail: map[string]any{"role": role, "scope": scope}})
		return err
	})
	s.Invalidate()
	return err
}

// keepsAnOwner fails when taking owner from subject would leave nobody who is one: no other owner
// assignment at all, or subject can sign in and no other owner can.
func keepsAnOwner(ctx context.Context, tx *sql.Tx, subject string) error {
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT subject) FROM rbac_assignments WHERE role=? AND scope='' AND subject<>?`, Owner, subject).Scan(&others); err != nil {
		return err
	}
	if others == 0 {
		return ErrLastOwner
	}
	usable, err := store.IsUsable(ctx, tx, strings.TrimPrefix(subject, "user:"))
	if err != nil || !usable {
		return err
	}
	other, err := store.OtherUsableOwner(ctx, tx, subject)
	if err == nil && !other {
		return ErrLastOwner
	}
	return err
}

// Override changes one grant of a role relative to the manifest defaults.
func (s *Service) Override(ctx context.Context, actor, role, permission, effect string) error {
	if role == Owner {
		return fmt.Errorf("%w: the owner role cannot be edited", ErrInvalid)
	}
	if !roleRe.MatchString(role) || !permRe.MatchString(permission) || (effect != EffectGrant && effect != EffectRevoke && effect != EffectReset) {
		return ErrInvalid
	}
	if err := s.roleExists(ctx, role); err != nil {
		return err
	}
	base, _, err := s.baseRoles(ctx)
	if err != nil {
		return err
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := s.requireOwner(ctx, tx, actor); err != nil {
			return err
		}
		// A change that takes the permission from the role ends the access of those who hold it.
		var was string
		if err := tx.QueryRowContext(ctx, `SELECT effect FROM rbac_overrides WHERE role=? AND permission=?`, role, permission).Scan(&was); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		had := was == EffectGrant || (was == "" && base[role][permission])
		will := effect == EffectGrant || (effect == EffectReset && base[role][permission])
		takes := had && !will
		var err error
		if effect == EffectReset {
			_, err = tx.ExecContext(ctx, `DELETE FROM rbac_overrides WHERE role=? AND permission=?`, role, permission)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO rbac_overrides(role, permission, effect, set_by, set_at) VALUES (?,?,?,?,?)
				ON CONFLICT(role, permission) DO UPDATE SET effect=excluded.effect, set_by=excluded.set_by, set_at=excluded.set_at`,
				role, permission, effect, actor, s.db.Now().Unix())
		}
		if err != nil {
			return err
		}
		if takes {
			if err := s.endHolders(ctx, tx, actor, role); err != nil {
				return err
			}
		}
		_, err = s.audit.AppendTx(ctx, tx, audit.Entry{Actor: actor, Action: "rbac.override", Target: role, Detail: map[string]any{"permission": permission, "effect": effect}})
		return err
	})
	s.Invalidate()
	return err
}

// endHolders ends the tokens and sessions of everyone who holds role; the actor stays signed in.
func (s *Service) endHolders(ctx context.Context, tx *sql.Tx, actor, role string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT subject FROM rbac_assignments WHERE role=? LIMIT 5000`, role)
	if err != nil {
		return err
	}
	var holders []string
	for rows.Next() {
		var x string
		if err := rows.Scan(&x); err != nil {
			_ = rows.Close()
			return err
		}
		holders = append(holders, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, x := range holders {
		if err := store.EndAccess(ctx, tx, x, s.db.Now(), x == "user:"+actor); err != nil {
			return err
		}
	}
	return nil
}

// UserView is an admin user with their assignments.
type UserView struct {
	Username    string       `json:"username"`
	Subject     string       `json:"subject"`
	Assignments []Assignment `json:"assignments"`
}

// Users lists up to limit admin users with their role assignments (two queries, no per-user loop).
func (s *Service) Users(ctx context.Context, limit int) ([]UserView, error) {
	if limit < 1 || limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `SELECT username FROM admin_users ORDER BY username LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	var out []UserView
	idx := map[string]int{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			_ = rows.Close()
			return nil, err
		}
		idx["user:"+u] = len(out)
		out = append(out, UserView{Username: u, Subject: "user:" + u, Assignments: []Assignment{}})
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	as, err := s.queryAssignments(ctx, `WHERE subject LIKE 'user:%'`)
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		if i, ok := idx[a.Subject]; ok {
			out[i].Assignments = append(out[i].Assignments, a)
		}
	}
	return out, nil
}

// SSOActor is the actor of role changes made by the sign-in sync (epic E11b). Assignments it makes
// carry granted_by = SSOActor, which is what lets a later sync remove exactly those and nothing an
// administrator assigned by hand.
const SSOActor = "sso"

// SSOSyncResult is what one sync changed.
type SSOSyncResult struct {
	Before, After []string // sso-granted roles before and after
	Added         []string
	Removed       []string
	// Skipped are wanted roles that were not assigned (unknown role, or owner without allowOwner);
	// Kept are roles that should have been removed but were not (the last owner).
	Skipped, Kept []string
}

// SyncSSORoles makes the unscoped roles granted by the sign-in sync for subject equal to want. It
// only ever touches assignments with granted_by = SSOActor. Roles that do not exist (a module that
// is not installed) are skipped, owner is only assigned when allowOwner is set (the operator's
// confirm_owner_mapping), and the last owner is never removed. One audit entry with before and
// after is written in the same transaction when anything changed.
func (s *Service) SyncSSORoles(ctx context.Context, subject string, want []string, allowOwner bool) (SSOSyncResult, error) {
	var res SSOSyncResult
	if !subjectRe.MatchString(subject) {
		return res, ErrInvalid
	}
	wanted := map[string]bool{}
	for _, r := range want {
		if roleRe.MatchString(r) {
			wanted[r] = true
		}
	}
	known, _, err := s.roleTable(ctx)
	if err != nil {
		return res, err
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT role FROM rbac_assignments WHERE subject=? AND scope='' AND granted_by=? ORDER BY role`, subject, SSOActor)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				_ = rows.Close()
				return err
			}
			have[r] = true
			res.Before = append(res.Before, r)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range sortedKeys(wanted) {
			if have[r] {
				continue
			}
			if _, ok := known[r]; !ok || (r == Owner && !allowOwner) {
				res.Skipped = append(res.Skipped, r)
				continue
			}
			ins, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO rbac_assignments(subject, role, scope, granted_by, granted_at) VALUES (?,?,?,?,?)`, subject, r, "", SSOActor, s.db.Now().Unix())
			if err != nil {
				return err
			}
			if n, _ := ins.RowsAffected(); n > 0 {
				res.Added = append(res.Added, r)
			}
		}
		for _, r := range sortedKeys(have) {
			if wanted[r] && (r != Owner || allowOwner) {
				continue
			}
			if r == Owner {
				if err := keepsAnOwner(ctx, tx, subject); errors.Is(err, ErrLastOwner) {
					res.Kept = append(res.Kept, r)
					continue
				} else if err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM rbac_assignments WHERE subject=? AND role=? AND scope='' AND granted_by=?`, subject, r, SSOActor); err != nil {
				return err
			}
			res.Removed = append(res.Removed, r)
		}
		if len(res.Removed) > 0 {
			if err := store.EndAccess(ctx, tx, subject, s.db.Now(), false); err != nil {
				return err
			}
		}
		have2 := map[string]bool{}
		for r := range have {
			have2[r] = true
		}
		for _, r := range res.Added {
			have2[r] = true
		}
		for _, r := range res.Removed {
			delete(have2, r)
		}
		res.After = sortedKeys(have2)
		if len(res.Added) == 0 && len(res.Removed) == 0 && len(res.Skipped) == 0 && len(res.Kept) == 0 {
			return nil
		}
		_, err = s.audit.AppendTx(ctx, tx, audit.Entry{Actor: SSOActor, Action: "rbac.sso_sync", Target: subject, Detail: map[string]any{
			"before": nonNil(res.Before), "after": nonNil(res.After), "added": nonNil(res.Added), "removed": nonNil(res.Removed),
			"skipped": nonNil(res.Skipped), "kept": nonNil(res.Kept),
		}})
		return err
	})
	s.Invalidate()
	return res, err
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
