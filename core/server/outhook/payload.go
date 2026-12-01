package outhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/dodwmd/companyinacan/core/server/events"
	"github.com/dodwmd/companyinacan/core/server/store"
)

// MaxPayloadBytes bounds a request body. The allow-listed fields are far smaller.
const MaxPayloadBytes = 16 << 10

// check says whether a decoded value (string, bool or json.Number) may leave the server.
type check func(any) bool

func pattern(re string) check {
	r := regexp.MustCompile(re)
	return func(v any) bool { s, ok := v.(string); return ok && r.MatchString(s) }
}

func oneOf(values ...string) check {
	return func(v any) bool { s, ok := v.(string); return ok && slices.Contains(values, s) }
}

func integer(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	i, err := n.Int64()
	return err == nil && i >= 0
}

func boolean(v any) bool { _, ok := v.(bool); return ok }

func timestamp(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

var (
	date     = pattern(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	currency = pattern(`^[A-Z]{3}$`)
	number   = pattern(`^[A-Z]{1,6}-[0-9]{5,}$`)
	project  = pattern(`^[A-Z][A-Z0-9]{1,9}$`)
	issueKey = pattern(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]{0,9}$`)
	// A project's workflow may name its statuses anything, a person included: only the names of
	// the default workflow (work.DefaultWorkflow) are sent.
	status   = oneOf("todo", "in_progress", "in_review", "done", "cancelled")
	priority = oneOf("P0", "P1", "P2", "P3")
)

type rule struct {
	// source is the only publisher whose event of this type is sent: a module may declare that it
	// publishes any type, and its data must not pass under another module's rule.
	source string
	fields map[string]check
}

// allowed is everything that can leave this server through a webhook: the event types and, of
// each, the data fields and the shape their values must have. A field or type that is not here is
// never sent. Nothing here names a person or holds free text: no names, addresses, titles, party
// ids or actors, and no events of sign-in, people, performance, feedback, equity, board votes,
// applications or approvals.
var allowed = map[string]rule{
	"lead.created.v1": {"forms", map[string]check{
		"lead_id": pattern(`^ld_[0-9a-f]{24}$`), "form_id": pattern(`^[a-z][a-z0-9-]{0,40}$`), "submitted_at": timestamp}},
	"invoice.sent.v1": {"finance", map[string]check{
		"invoice_id": integer, "number": number, "kind": oneOf("invoice", "credit_note"), "currency": currency, "total_minor": integer, "due_date": date, "sent_at": timestamp}},
	"invoice.paid.v1": {"finance", map[string]check{
		"invoice_id": integer, "number": number, "currency": currency, "total_minor": integer, "paid_minor": integer, "paid_at": timestamp}},
	"invoice.overdue.v1": {"finance", map[string]check{
		"invoice_id": integer, "due_date": date, "days_overdue": integer, "count": integer}},
	"contract.signed.v1":   {"finance", map[string]check{"contract_id": integer, "version": integer, "signed_at": timestamp}},
	"contract.declined.v1": {"finance", map[string]check{"contract_id": integer, "version": integer}},
	"work.issue.created.v1": {"work", map[string]check{
		"issue_key": issueKey, "project": project, "type": oneOf("epic", "story", "task", "bug", "subtask"), "priority": priority, "status": status, "created_at": timestamp}},
	"work.issue.updated.v1": {"work", map[string]check{"issue_key": issueKey, "project": project, "version": integer, "updated_at": timestamp}},
	"work.issue.transitioned.v1": {"work", map[string]check{
		"issue_key": issueKey, "project": project, "from": status, "to": status, "to_category": oneOf("todo", "active", "done"), "transitioned_at": timestamp}},
	"work.issue.priority_changed.v1": {"work", map[string]check{
		"issue_key": issueKey, "project": project, "from": priority, "to": priority, "version": integer, "changed_at": timestamp}},
	"job.opened.v1": {"jobs", map[string]check{
		"job_id": pattern(`^job_[0-9a-f]{16}$`), "employment_type": oneOf("full_time", "part_time", "contract", "temporary", "intern", "volunteer", "other"),
		"remote": oneOf("onsite", "hybrid", "remote"), "reopened": boolean, "opened_at": timestamp}},
}

// EventType is one type that can be subscribed to, with the data fields that are sent.
type EventType struct {
	Type   string   `json:"type"`
	Source string   `json:"source"`
	Fields []string `json:"fields"`
}

// EventTypes lists the types that can be subscribed to, by name.
func EventTypes() []EventType {
	out := make([]EventType, 0, len(allowed))
	for t, r := range allowed {
		e := EventType{Type: t, Source: r.source}
		for f := range r.fields {
			e.Fields = append(e.Fields, f)
		}
		sort.Strings(e.Fields)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

// Payload is the request body for a stored event: the envelope with only the allow-listed fields.
func Payload(e store.Event) ([]byte, error) {
	r, ok := allowed[e.Type]
	if !ok || e.Source != r.source {
		return nil, errors.New("this event may not be sent outside")
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(e.DataJSON)))
	dec.UseNumber()
	var in map[string]any
	if err := dec.Decode(&in); err != nil {
		return nil, errors.New("the event data cannot be read")
	}
	out := map[string]any{}
	for name, ok := range r.fields {
		if v, present := in[name]; present && ok(v) {
			out[name] = v
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, errors.New("the event data cannot be written")
	}
	env := events.FromStored(e)
	env.Data = data
	body := env.JSON()
	if len(body) > MaxPayloadBytes {
		return nil, errors.New("the payload is too large")
	}
	return body, nil
}
