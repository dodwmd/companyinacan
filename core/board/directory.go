package board

// The link between a sign-in and a person (specs/077-board-directory-link). With the people
// module's directory the caller's person is the one whose sso_subject is exactly the caller's
// subject; nothing else says who somebody is. The pattern and the credential are equity's
// (specs/051-holder-identity, specs/057-module-capability-wiring).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Directory is the people module's `directory` capability as board and entity use it. Both calls
// fail closed: an error means "cannot know", never "no".
type Directory interface {
	// PersonForSubject is the id of the person whose sso_subject is exactly subject and who has not
	// been erased, "" if there is none.
	PersonForSubject(ctx context.Context, subject string) (string, error)
	// PersonExists reports whether the id names a person who has not been erased.
	PersonExists(ctx context.Context, id string) (bool, error)
}

// Errors of the directory link.
var (
	ErrIdentityRequired    = errors.New("this action needs an account linked to a person in the directory (people: sso_subject)")
	ErrIdentityUnavailable = errors.New("the people directory cannot be reached, so the caller or person cannot be verified")
)

// HTTPDirectory talks to the people module's directory API, with the read-only identity lookup
// token can-core copies to this module (CAN_PEOPLE_LOOKUP_TOKEN) or one with the hr role there.
type HTTPDirectory struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

type dirPerson struct {
	ID         string `json:"id"`
	SSOSubject string `json:"sso_subject"`
	Erased     bool   `json:"erased"`
}

const (
	maxDirResponse = 1 << 20
	dirTimeout     = 5 * time.Second
)

var errDirectory = errors.New("the people directory gave no usable answer")

// get returns the body of a 200 or 404 answer; anything else is an error. Redirects are not
// followed: the credential goes to the configured address only.
func (d *HTTPDirectory) get(ctx context.Context, path string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, dirTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(d.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, 0, errDirectory
	}
	req.Header.Set("Authorization", "Bearer "+d.Token)
	req.Header.Set("Accept", "application/json")
	client := d.HTTP
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: unreachable", errDirectory)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return nil, 0, fmt.Errorf("%w: HTTP %d", errDirectory, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDirResponse))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: unreadable", errDirectory)
	}
	return b, resp.StatusCode, nil
}

// PersonForSubject implements Directory. The record must carry exactly the subject asked for, byte
// for byte, so a people module that ignores the filter, hides sso_subject from this token or folds
// case is an error and never a match. An erased person is nobody.
func (d *HTTPDirectory) PersonForSubject(ctx context.Context, subject string) (string, error) {
	b, status, err := d.get(ctx, "/v1/people?limit=2&sso_subject="+url.QueryEscape(subject))
	if err != nil {
		return "", err
	}
	var out struct {
		Items []dirPerson `json:"items"`
	}
	if status != http.StatusOK || json.Unmarshal(b, &out) != nil || out.Items == nil || len(out.Items) > 1 {
		return "", errDirectory
	}
	if len(out.Items) == 0 {
		return "", nil
	}
	p := out.Items[0]
	if p.SSOSubject != subject || !personIDRe.MatchString(p.ID) {
		return "", errDirectory
	}
	if p.Erased {
		return "", nil
	}
	return p.ID, nil
}

// PersonExists implements Directory.
func (d *HTTPDirectory) PersonExists(ctx context.Context, id string) (bool, error) {
	if !personIDRe.MatchString(id) {
		return false, nil
	}
	b, status, err := d.get(ctx, "/v1/people/"+id)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	var p dirPerson
	if json.Unmarshal(b, &p) != nil || p.ID != id {
		return false, errDirectory
	}
	return !p.Erased, nil
}

// subjectCache keeps answers about callers briefly: the directory limits requests per token.
// Errors are never cached.
type subjectCache struct {
	mu sync.Mutex
	m  map[string]subjectEntry
}

type subjectEntry struct {
	person  string
	expires time.Time
}

const (
	subjectTTL      = 15 * time.Second
	maxSubjectCache = 1024
)

// personFor asks the directory which person the subject is. With fresh it does not use a cached
// answer. A failed question forgets what was known.
func (s *Service) personFor(ctx context.Context, subject string, fresh bool) (string, error) {
	now := s.now()
	s.subjects.mu.Lock()
	e, ok := s.subjects.m[subject]
	s.subjects.mu.Unlock()
	if ok && !fresh && now.Before(e.expires) {
		return e.person, nil
	}
	person, err := s.directory.PersonForSubject(ctx, subject)
	s.subjects.mu.Lock()
	defer s.subjects.mu.Unlock()
	if err != nil {
		delete(s.subjects.m, subject)
		return "", err
	}
	if s.subjects.m == nil || len(s.subjects.m) >= maxSubjectCache {
		s.subjects.m = map[string]subjectEntry{}
	}
	s.subjects.m[subject] = subjectEntry{person: person, expires: now.Add(subjectTTL)}
	return person, nil
}

// ResolveActor turns an authenticated Principal into an Actor. Roles were filtered by the
// authenticator; a caller with no known role is blocked by the policy layer. With a directory the
// caller's person is the one the directory links to the subject, whatever the credential claimed:
// a claim that disagrees leaves the caller unlinked, and a service account is no person.
func (s *Service) ResolveActor(ctx context.Context, p *Principal) (Actor, error) {
	return s.resolveActor(ctx, p, false)
}

// ResolveActorFresh is ResolveActor without a cached directory answer, for the step-up before
// something that cannot be undone.
func (s *Service) ResolveActorFresh(ctx context.Context, p *Principal) (Actor, error) {
	return s.resolveActor(ctx, p, true)
}

func (s *Service) resolveActor(ctx context.Context, p *Principal, fresh bool) (Actor, error) {
	a := Actor{Subject: p.Subject, Roles: p.Roles, PersonID: p.PersonID, CanCore: p.CanCore}
	if s.directory == nil {
		return a, nil
	}
	a.PersonID, a.NeedPerson = "", true
	if p.Service || p.Subject == "" {
		return a, nil
	}
	pid, err := s.personFor(ctx, p.Subject, fresh)
	if err != nil {
		a.DirectoryDown = true // reads by role still work; everything about a person is refused
		return a, nil
	}
	if p.PersonID == "" || p.PersonID == pid {
		a.PersonID = pid
	}
	return a, nil
}

// reachable refuses a step that rests on the caller's person while the directory cannot say who the
// caller is. It is asked before any record is looked at, so it tells nothing about one.
func (a Actor) reachable() error {
	if a.DirectoryDown {
		return ErrIdentityUnavailable
	}
	return nil
}

// verifyPersonID checks a person id given for a record that gives that person rights here. Without
// a directory there is nothing to check it against.
func (s *Service) verifyPersonID(ctx context.Context, id string) error {
	if s.directory == nil {
		return nil
	}
	ok, err := s.directory.PersonExists(ctx, id)
	if err != nil {
		return ErrIdentityUnavailable
	}
	if !ok {
		return invalid("person_id is not a person in the directory")
	}
	return nil
}
