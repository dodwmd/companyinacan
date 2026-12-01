package work

// Issues made from the people module's 1:1 action items (specs/072-oneonone-action-issues). The
// people module holds one credential that works on these two routes and nowhere else: it can make
// a task in the one project the operator named, and ask about the issues it made. It cannot read,
// list, search or change anything.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/dodwmd/companyinacan/core/worklink"
)

// actionItemsSubject is the reporter of those issues. It is deliberately not either participant:
// who reported to whom is not the tracker's business. No token and no erasure may use it.
const actionItemsSubject = "can:people"

// ActionItemsConfig configures the connection of the people module.
type ActionItemsConfig struct {
	// Project is the key of the project those issues go into; empty turns creating off. Everyone
	// who can read the tracker can read them.
	Project string `yaml:"project"`
}

var (
	errNoActionProject = errors.New("no project is configured for action items")
	errActionProject   = errors.New("the project for action items does not exist or is archived")
	errActionGone      = errors.New("the issue of this reference was deleted")
)

// Priorities an action item may ask for. P0 alerts the managers and is declared in the tracker.
var actionPriorities = []string{"P1", "P2", "P3"}

func actionIssue(ref string, r *issueRow) worklink.Issue {
	out := worklink.Issue{Ref: ref, Key: r.Key, Status: r.Status, Category: r.StatusCategory, Priority: r.Priority}
	if r.DueDate != nil {
		out.DueDate = *r.DueDate
	}
	return out
}

// CreateActionIssue makes a task for the reference in project, once: the check and the insert
// share a transaction, and the reference is remembered after the issue is gone.
func (s *Store) CreateActionIssue(ctx context.Context, project string, in worklink.CreateRequest) (*worklink.CreateResponse, error) {
	if !worklink.RefRe.MatchString(in.Ref) {
		return nil, invalid("ref", "has an invalid format")
	}
	a := &Principal{Subject: actionItemsSubject, Kind: KindService, Permissions: []string{PermWrite}, Projects: []string{project}}
	var out *worklink.CreateResponse
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var id sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT issue_id FROM action_links WHERE ref = ?`, in.Ref).Scan(&id)
		switch {
		case err == nil && !id.Valid:
			return errActionGone
		case err == nil:
			r, err := s.loadIssueByID(ctx, tx, id.Int64)
			if err != nil {
				return err
			}
			out = &worklink.CreateResponse{Issue: actionIssue(in.Ref, r)}
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if project == "" {
			return errNoActionProject
		}
		if !validSubject(in.Assignee) || in.Assignee == actionItemsSubject || pseudonymRe.MatchString(in.Assignee) {
			return invalid("assignee", "must be a person's identifier")
		}
		if !slices.Contains(actionPriorities, in.Priority) {
			return invalid("priority", "must be P1, P2 or P3")
		}
		issue := CreateIssue{Type: "task", Title: in.Title, Priority: in.Priority, Assignee: &in.Assignee}
		if in.DueDate != "" {
			issue.DueDate = &in.DueDate
		}
		if err := issue.validate(); err != nil {
			return err
		}
		proj, err := s.writableProject(ctx, tx, a, project)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) {
			return errActionProject
		}
		if err != nil {
			return err
		}
		created, err := s.createInTx(ctx, tx, a, proj, &issue)
		if err != nil {
			return err
		}
		r, err := s.loadIssue(ctx, tx, a, created.Key)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO action_links (ref, issue_id, created_at) VALUES (?, ?, ?)`, in.Ref, r.id, ts(s.now())); err != nil {
			return err
		}
		out = &worklink.CreateResponse{Issue: actionIssue(in.Ref, r), Created: true}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out.Created {
		issuesCreated.With().Inc()
	}
	return out, nil
}

// ActionIssues reports on the issues made for the references; unknown ones are left out.
func (s *Store) ActionIssues(ctx context.Context, refs []string) ([]worklink.Issue, error) {
	if len(refs) > worklink.MaxRefs {
		return nil, invalid("refs", "at most %d", worklink.MaxRefs)
	}
	out := []worklink.Issue{}
	for _, ref := range refs {
		if !worklink.RefRe.MatchString(ref) {
			return nil, invalid("refs", "a reference has an invalid format")
		}
		var id sql.NullInt64
		err := s.rdb.QueryRowContext(ctx, `SELECT issue_id FROM action_links WHERE ref = ?`, ref).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !id.Valid {
			out = append(out, worklink.Issue{Ref: ref, Gone: true})
			continue
		}
		r, err := s.loadIssueByID(ctx, s.rdb, id.Int64)
		if errors.Is(err, sql.ErrNoRows) {
			out = append(out, worklink.Issue{Ref: ref, Gone: true})
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, actionIssue(ref, r))
	}
	return out, nil
}

// linkGuard admits the people module's credential and nothing else: not the administrator's token,
// not a person's. Failures count against the same limiter as every other failed authentication.
func (a *api) linkGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := BearerToken(r)
		h := sha256.Sum256([]byte(tok))
		if !ok || a.linkHash == nil || subtle.ConstantTimeCompare(h[:], a.linkHash[:]) != 1 {
			ip := clientIP(r, a.trustProxy)
			if ok, wait := a.failures.allow(ip); !ok {
				select {
				case <-time.After(a.penalty):
				case <-r.Context().Done():
				}
				tooMany(w, wait)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="can-work"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "a valid bearer token is required")
			return
		}
		// Asking how issues stand (every view of a meeting) and making them have separate
		// allowances, so that reading cannot use up creating. Which person is asking stays in the
		// people module, which limits each of them.
		kind := "read"
		if r.URL.Path == worklink.PathCreate {
			kind = "create"
		}
		if ok, wait := a.limiter.allow("subject:" + actionItemsSubject + ":" + kind); !ok {
			tooMany(w, wait)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, a.maxBody)
		next(w, r)
	}
}

func (a *api) createActionIssue(w http.ResponseWriter, r *http.Request) {
	var in worklink.CreateRequest
	if !decodeJSON(w, r, &in) {
		return
	}
	out, err := a.store.CreateActionIssue(r.Context(), a.actionProject, in)
	switch {
	case errors.Is(err, errNoActionProject):
		writeError(w, http.StatusConflict, worklink.CodeNotConfigured, err.Error())
	case errors.Is(err, errActionProject):
		writeError(w, http.StatusConflict, worklink.CodeProject, err.Error())
	case errors.Is(err, errActionGone):
		writeError(w, http.StatusGone, worklink.CodeGone, err.Error())
	case err != nil:
		a.fail(w, err)
	case out.Created:
		writeJSON(w, http.StatusCreated, out)
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

func (a *api) actionIssueStatus(w http.ResponseWriter, r *http.Request) {
	var in worklink.StatusRequest
	if !decodeJSON(w, r, &in) {
		return
	}
	items, err := a.store.ActionIssues(r.Context(), in.Refs)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, worklink.StatusResponse{Items: items})
}
