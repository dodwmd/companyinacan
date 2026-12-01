package board

// can-core's personal access tokens and launch tickets carry permissions, not role names. This file
// turns them into roles of modules/board and modules/entity for the web UI
// (specs/075-board-entity-ui).
//
// A role is only ever inferred from permissions a credential HOLDS, and only where one of them is
// declared by that role alone. Nothing is inferred from a permission being absent: a person can
// narrow their own token and an operator can revoke permissions from a role, and neither may ever
// give more than before.

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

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
	need []string // all of them
}

// canRoles are the roles a can-core credential can carry, per module. Every entry needs a permission
// that only this role declares in the module manifest (board.vote and board.approve, board.minutes,
// entity.write, entity.officer, entity.director), so no part of another role's permissions adds up
// to it. Whoever grants those permissions together makes somebody that role: board.minutes or
// entity.write with the rest of the list is a secretary.
//
// Not here, on purpose:
//   - admin and integration are service roles and come from the static tokens only (knownRoles);
//   - audit-viewer sees every body and entity, and its permissions are part of the director's, the
//     secretary's and (entity) the officer's: it has no permission of its own to be recognised by;
//   - board officer, observer and employee have none of their own either.
//
// A director is here although without a person it sees nothing: the sign-in can then say why.
var canRoles = map[string][]canRole{
	ModuleBoard: {
		{role: RoleDirector, need: []string{"board.read", "board.write", "board.vote", "board.approve", "board.sensitive-read", "board.self-read"}},
		{role: RoleSecretary, need: []string{"board.read", "board.write", "board.minutes", "board.sensitive-read", "board.self-read"}},
	},
	ModuleEntity: {
		{role: RoleSecretary, need: []string{"entity.read", "entity.write", "entity.sensitive-read"}},
		{role: RoleOfficer, need: []string{"entity.read", "entity.attest", "entity.sensitive-read", "entity.officer"}},
		{role: RoleDirector, need: []string{"entity.read", "entity.attest", "entity.sensitive-read", "entity.director"}},
	},
}

// rolesFromPermissions maps can-core permissions to this module's roles. More permissions never give
// fewer roles, and fewer never give more.
func rolesFromPermissions(module string, perms []string) []string {
	var roles []string
	for _, r := range canRoles[module] {
		if !slices.ContainsFunc(r.need, func(p string) bool { return !slices.Contains(perms, p) }) {
			roles = append(roles, r.role)
		}
	}
	return roles
}

// refusal records, for one sign-in request, that the credential was a real person's but opens nothing
// here, so the page can say that instead of "try again". It grants nothing.
type refusal struct{ noRole bool }

type refusalKey struct{}

func noteNoRole(ctx context.Context) {
	if r, ok := ctx.Value(refusalKey{}).(*refusal); ok {
		r.noRole = true
	}
}

// personalPrincipal maps what can-core says about a person to a Principal. It never has a person id:
// only the directory adds one (specs/077-board-directory-link).
func personalPrincipal(module, subject string, perms []string) (*Principal, bool) {
	roles := rolesFromPermissions(module, perms)
	if len(roles) == 0 || !canSubjectRe.MatchString(subject) {
		return nil, false
	}
	return &Principal{Subject: subject, Roles: roles, CanCore: true}, true
}

// withoutCanTokens keeps can-core's personal access tokens from an external introspection endpoint.
type withoutCanTokens struct{ in *IntrospectAuthenticator }

// Authenticate implements Authenticator.
func (a withoutCanTokens) Authenticate(r *http.Request) (*Principal, error) {
	if isCanToken(r) {
		return nil, ErrUnauthenticated
	}
	return a.in.Authenticate(r)
}

// AuthenticateFresh implements freshAuthenticator.
func (a withoutCanTokens) AuthenticateFresh(r *http.Request) (*Principal, error) {
	if isCanToken(r) {
		return nil, ErrUnauthenticated
	}
	return a.in.AuthenticateFresh(r)
}

// isCanToken goes by the prefix alone: a mistyped or cut token is still can-core's.
func isCanToken(r *http.Request) bool {
	tok, ok := bearer(r)
	return ok && strings.HasPrefix(tok, modclient.TokenPrefix)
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
		noteNoRole(r.Context())
		return nil, ErrUnauthenticated
	}
	return p, nil
}
