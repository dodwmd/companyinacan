package board

// can-core's personal access tokens and launch tickets carry permissions, not role names. This file
// turns them into the manifest roles of modules/board and modules/entity for the web UI
// (specs/075-board-entity-ui). A set of permissions never gains more than the role it was assigned:
// where two roles cannot be told apart, or one role's permissions are contained in those of a role
// that sees less, nothing wider is granted.

import (
	"context"
	"net/http"
	"regexp"
	"slices"

	"github.com/dodwmd/companyinacan/core/modclient"
)

// The two modules this binary serves.
const (
	ModuleBoard  = "board"
	ModuleEntity = "entity"
)

var canSubjectRe = regexp.MustCompile(`^user:[A-Za-z0-9_.@-]{1,64}$`)

type canRole struct {
	role string
	need []string
	// never lists permissions that show the holder was given another, narrower role.
	never []string
}

// canRoles are the roles a can-core credential can carry, per module. `admin` and `integration` are
// not here: they are service roles and come from the static tokens only (knownRoles).
//
// board: officer, observer and employee are not here either: they see nothing without a directory
// person id, which no can-core credential carries. A director is, so that the sign-in can say why
// there is nothing to see. audit-viewer sees every body, so a director, whose permissions contain the
// audit-viewer's, never gains it.
//
// entity: officers and directors have identical permissions (read, attest, sensitive-read), so a
// credential cannot say which it is. An officer sees every entity and a director only their own, so
// neither is granted, and neither is audit-viewer, whose permissions are a subset of theirs.
var canRoles = map[string][]canRole{
	ModuleBoard: {
		{role: RoleDirector, need: []string{"board.read", "board.write", "board.vote", "board.approve", "board.sensitive-read", "board.self-read"}},
		{role: RoleSecretary, need: []string{"board.read", "board.write", "board.minutes", "board.sensitive-read", "board.self-read"}},
		{role: RoleAuditViewer, need: []string{"board.read", "board.sensitive-read"}, never: []string{"board.write", "board.vote", "board.approve"}},
	},
	ModuleEntity: {
		{role: RoleSecretary, need: []string{"entity.read", "entity.write", "entity.sensitive-read"}},
		{role: RoleAuditViewer, need: []string{"entity.read", "entity.sensitive-read"}, never: []string{"entity.attest", "entity.write"}},
	},
}

// rolesFromPermissions maps can-core permissions to this module's roles.
func rolesFromPermissions(module string, perms []string) []string {
	has := func(p string) bool { return slices.Contains(perms, p) }
	var roles []string
	for _, r := range canRoles[module] {
		if !slices.ContainsFunc(r.need, func(p string) bool { return !has(p) }) && !slices.ContainsFunc(r.never, has) {
			roles = append(roles, r.role)
		}
	}
	return roles
}

// personalPrincipal maps what can-core says about a person to a Principal. It never has a person id.
func personalPrincipal(module, subject string, perms []string) (*Principal, bool) {
	roles := rolesFromPermissions(module, perms)
	if len(roles) == 0 || !canSubjectRe.MatchString(subject) {
		return nil, false
	}
	return &Principal{Subject: subject, Roles: roles}, true
}

// CanAuth authenticates the personal access tokens can-core issues by asking can-core's token
// introspection who they belong to. Only the web UI uses it. Any doubt is "unauthenticated".
type CanAuth struct {
	In     *modclient.Introspector
	Module string
}

// Authenticate implements Authenticator.
func (a *CanAuth) Authenticate(r *http.Request) (*Principal, error) {
	return a.authenticate(r, a.In.Lookup)
}

// AuthenticateFresh is introspection without the cache.
func (a *CanAuth) AuthenticateFresh(r *http.Request) (*Principal, error) {
	return a.authenticate(r, a.In.Fresh)
}

func (a *CanAuth) authenticate(r *http.Request, lookup func(context.Context, string) (modclient.Identity, error)) (*Principal, error) {
	tok, ok := bearer(r)
	if !ok {
		return nil, ErrUnauthenticated
	}
	id, err := lookup(r.Context(), tok)
	if err != nil || !id.Active || id.Kind != "user" || !canSubjectRe.MatchString(id.Subject) {
		return nil, ErrUnauthenticated
	}
	p, ok := personalPrincipal(a.Module, id.Subject, id.Permissions)
	if !ok {
		return nil, ErrUnauthenticated
	}
	return p, nil
}
