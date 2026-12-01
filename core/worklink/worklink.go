// Package worklink is the connection between the people module and the work tracker for 1:1
// action items (specs/072-oneonone-action-issues): the wire types of the two routes the tracker
// serves to that one credential, and the client the people module uses.
//
// Everything that crosses is listed here. A 1:1 is sensitive and the tracker is read by everyone
// with work.read, so there is no field for notes, agenda, the action item's own text, a meeting,
// a series or the other participant.
package worklink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Paths of the tracker's routes.
const (
	PathCreate = "/v1/action-items"
	PathStatus = "/v1/action-items/status"
)

// MaxRefs is the most references one status request may name.
const MaxRefs = 100

// RefRe is the shape of a reference: random, chosen by the caller, meaningless to the tracker.
var RefRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// CreateRequest asks for one issue. Ref makes it idempotent for good: a repeat with the same
// reference answers with the issue already made, whatever else it says.
type CreateRequest struct {
	Ref      string `json:"ref"`
	Title    string `json:"title"`              // written by the person for the tracker's readers
	Assignee string `json:"assignee"`           // the account (sso_subject) the issue is assigned to
	DueDate  string `json:"due_date,omitempty"` // YYYY-MM-DD
	Priority string `json:"priority"`
}

// Issue is what the tracker says about an issue made through this connection. No title, text,
// assignee or project name: only what a follow-up needs.
type Issue struct {
	Ref      string `json:"ref"`
	Key      string `json:"key,omitempty"`
	Status   string `json:"status,omitempty"`
	Category string `json:"category,omitempty"` // todo, in_progress or done
	Priority string `json:"priority,omitempty"`
	DueDate  string `json:"due_date,omitempty"`
	Gone     bool   `json:"gone,omitempty"` // it was made and has since been deleted
}

// CreateResponse is the answer to a create.
type CreateResponse struct {
	Issue
	Created bool `json:"created"` // false: the reference already had an issue
}

// StatusRequest names the references to report on.
type StatusRequest struct {
	Refs []string `json:"refs"`
}

// StatusResponse lists those the tracker knows; an unknown reference is left out.
type StatusResponse struct {
	Items []Issue `json:"items"`
}

// Error codes of a refused create.
const (
	CodeNotConfigured = "not_configured"      // the tracker has no project for these issues
	CodeProject       = "project_unavailable" // that project does not exist or is archived
	CodeGone          = "gone"                // the issue of this reference was deleted
)

// Errors of Client. None carries anything that was sent or received.
var (
	// ErrUnavailable: it is not known whether anything was done. Safe to repeat.
	ErrUnavailable   = errors.New("the work tracker could not be reached")
	ErrNotConfigured = errors.New("the work tracker has no project for 1:1 action items (modules.work.settings.action_items_project)")
	ErrProject       = errors.New("the work tracker's project for 1:1 action items does not exist or is archived")
	ErrGone          = errors.New("the issue made for this action was deleted from the work tracker")
	ErrRejected      = errors.New("the work tracker refused the issue (check the title, assignee and due date)")
)

// Client talks to the tracker with the credential can-core copies to the people module.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client // nil: no redirects are followed
	Timeout time.Duration
}

const maxResponse = 1 << 20

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second // a page waits for this
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return ErrUnavailable
	}
	if resp.StatusCode/100 == 2 {
		if json.Unmarshal(body, out) != nil {
			return ErrUnavailable
		}
		return nil
	}
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	switch {
	case e.Code == CodeNotConfigured:
		return ErrNotConfigured
	case e.Code == CodeProject:
		return ErrProject
	case e.Code == CodeGone:
		return ErrGone
	case resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusBadRequest:
		return ErrRejected
	}
	return fmt.Errorf("%w (HTTP %d)", ErrUnavailable, resp.StatusCode)
}

// Create makes the issue of a reference, or returns the one it already has.
func (c *Client) Create(ctx context.Context, in CreateRequest) (*CreateResponse, error) {
	var out CreateResponse
	if err := c.post(ctx, PathCreate, in, &out); err != nil {
		return nil, err
	}
	if out.Ref != in.Ref || out.Key == "" {
		return nil, ErrUnavailable
	}
	return &out, nil
}

// Status reports on the references, by reference. Those the tracker does not know are absent.
func (c *Client) Status(ctx context.Context, refs []string) (map[string]Issue, error) {
	out := map[string]Issue{}
	for len(refs) > 0 {
		n := min(len(refs), MaxRefs)
		var res StatusResponse
		if err := c.post(ctx, PathStatus, StatusRequest{Refs: refs[:n]}, &res); err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			out[it.Ref] = it
		}
		refs = refs[n:]
	}
	return out, nil
}
