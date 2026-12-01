package companyexport

// company.yaml is meant to hold no secret, but it can hold credentials all the same: webhook URLs,
// and whatever anybody put into the module settings and provider options, which are open objects.
// No list of what credentials look like is complete, so this is an allow-list: a value leaves with
// an export only when its place in the schema (schemas/company.v1.schema.json) is known not to be
// secret. Everything else, including everything this version does not know, is redacted. That
// applies to the document and to the admin UI's recorded edits of it (company_changes.patch_json).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const redacted = "REDACTED"

type kind int

const (
	kValue    kind = iota // a scalar that is no secret
	kURL                  // a URL, without user information, query and fragment
	kEndpoint             // the scheme and host of a URL
	kHost                 // a host name or address
	kRef                  // env:NAME or file:PATH, where a secret is read from
	kObject               // known fields
	kNamed                // a map of names the schema defines the values of
	kOpen                 // a map of anything: its keys are kept, its values are not
	kList
)

// shape says what of the value at one place of company.yaml may leave. A nil shape: nothing.
type shape struct {
	kind   kind
	fields map[string]*shape // kObject
	elem   *shape            // kNamed, kList; nil keeps the names and redacts the values
}

type fields = map[string]*shape

func obj(f fields) *shape   { return &shape{kind: kObject, fields: f} }
func named(e *shape) *shape { return &shape{kind: kNamed, elem: e} }
func list(e *shape) *shape  { return &shape{kind: kList, elem: e} }

// values adds the space-separated names as plain values.
func values(names string, more fields) *shape {
	if more == nil {
		more = fields{}
	}
	for _, n := range strings.Fields(names) {
		more[n] = value
	}
	return obj(more)
}

var (
	value     = &shape{kind: kValue}
	link      = &shape{kind: kURL}
	ref       = &shape{kind: kRef}
	open      = &shape{kind: kOpen}
	valueList = list(value)
)

func companyShape() *shape {
	button := obj(fields{"label": value, "href": link})
	plainFields := func(names string) *shape { return values(names, nil) }
	approvers := list(plainFields("role user manager_of_requester"))
	return values("schema name domain", fields{
		"organisation": plainFields("legal_name address tax_id currency timezone"),
		"provider":     values("type", fields{"options": open}),
		"dns":          values("provider zone ttl proxied adopt_existing", fields{"token_secret_ref": ref}),
		"modules": named(values("enabled", fields{
			"settings": open,
			"expose":   plainFields("ui api public signing edge_limit token_login"),
		})),
		"primary": named(value),
		"approvals": named(values("expires_after escalate_after", fields{
			"steps": list(values("name quorum parallel", fields{
				"approvers": approvers, "fallback": approvers, "when": plainFields("amount_gte amount_lt"),
			})),
			"escalate_to": approvers,
		})),
		"sso": values("enabled client_id require_email_verified confirm_owner_mapping require_mapped_role local_login "+
			"confirm_disable_local_login revalidate_interval rp_logout allow_any_account allow_insecure_dev", fields{
			"issuer": link, "redirect_base_url": link, "client_secret_ref": ref,
			"scopes": valueList, "allowed_email_domains": valueList, "require_amr": valueList,
			"claims": plainFields("subject email groups name"), "group_roles": named(valueList),
		}),
		// The URL of a webhook is the credential: only the channels' names are kept.
		"notifications": obj(fields{"webhooks": named(nil)}),
		"site": values("tagline template description lang noindex", fields{
			"brand":    obj(fields{"colours": valueList, "logo": link}),
			"og_image": link, "same_as": list(link),
			"hero":     values("headline subheadline", fields{"cta": button, "secondary_cta": button}),
			"features": list(plainFields("title description")),
			"pricing": values("title subtitle", fields{"plans": list(values("name price period description highlighted",
				fields{"features": valueList, "cta": button}))}),
			"faq":     list(plainFields("question answer")),
			"cta":     values("headline text", fields{"button": button}),
			"contact": plainFields("title text form button"),
			"support": plainFields("title text button"),
			"careers": plainFields("label"),
			"pages":   list(plainFields("slug title body")),
			"footer":  values("text", fields{"links": list(button)}),
		}),
		"backup": values("bucket region", fields{"endpoint": {kind: kEndpoint}, "secret_ref": ref}),
		"email": obj(fields{
			"relay":                   values("port tls from", fields{"host": {kind: kHost}, "secret_ref": ref}),
			"notification_recipients": valueList,
			"modules":                 named(values("enabled per_hour per_day external_recipients notification_text", fields{"recipients": valueList})),
			"inbound":                 plainFields("mode"),
		}),
	})
}

var (
	// nameRe: a map key the schema gives a meaning to (a module, a channel, an approval type, a
	// group of the identity provider). Nothing that could be a URL or an assignment.
	nameRe = regexp.MustCompile(`^[^\x00-\x1f\x7f:@?=&#]{1,128}$`)
	// openKeyRe: a key of an open object that is kept.
	openKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9.:-]{1,253}$`)
	// A bare Secret name looks like many a token, so only the forms that say they are a
	// reference are kept.
	refRe = regexp.MustCompile(`^(env:[A-Z_][A-Z0-9_]*|file:/?[A-Za-z0-9._/-]+)$`)
)

// redact returns what of v, found where s applies, may leave.
func redact(v any, s *shape) any {
	if v == nil {
		return nil
	}
	if s == nil {
		return redacted
	}
	switch s.kind {
	case kValue:
		switch v.(type) {
		case string, bool, int, int64, uint64, float64, time.Time:
			return v
		}
	case kURL, kEndpoint:
		if x, ok := v.(string); ok {
			return redactURL(x, s.kind == kEndpoint)
		}
	case kHost:
		if x, ok := v.(string); ok && hostRe.MatchString(x) {
			return x
		}
	case kRef:
		if x, ok := v.(string); ok && refRe.MatchString(x) {
			return x
		}
	case kList:
		if x, ok := v.([]any); ok {
			out := make([]any, len(x))
			for i := range x {
				out[i] = redact(x[i], s.elem)
			}
			return out
		}
	case kObject, kNamed, kOpen:
		x, ok := v.(map[string]any)
		if !ok {
			return redacted
		}
		out := make(map[string]any, len(x))
		for k, sub := range x {
			if !keptKey(s, k) {
				return redacted // the key itself may be the secret
			}
			out[k] = redact(sub, s.child(k))
		}
		return out
	}
	return redacted
}

func keptKey(s *shape, k string) bool {
	if s.kind == kNamed || s.fields[k] != nil {
		return nameRe.MatchString(k)
	}
	return openKeyRe.MatchString(k)
}

// child is the shape of the value under key k, nil when nothing of it may leave.
func (s *shape) child(k string) *shape {
	switch {
	case s == nil:
		return nil
	case s.kind == kObject:
		return s.fields[k]
	case s.kind == kNamed:
		return s.elem
	}
	return nil
}

// redactURL keeps the scheme, host and path of a web, mail or relative address (hostOnly: scheme
// and host).
func redactURL(s string, hostOnly bool) string {
	if strings.ContainsAny(s, " \t\r\n\\") {
		return redacted
	}
	u, err := url.Parse(s)
	if err != nil {
		return redacted
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	switch {
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
	case u.Scheme == "mailto" && !hostOnly && !strings.ContainsAny(u.Opaque, ":/"):
	case u.Scheme == "" && !hostOnly && !strings.Contains(u.Path, "@"):
	default:
		return redacted
	}
	if hostOnly {
		u.Path, u.RawPath = "", ""
	}
	if out := u.String(); out != "" {
		return out
	}
	return redacted
}

// errUnreadable says nothing of what was read: a parser's message can quote the document.
var errUnreadable = errors.New("not a YAML mapping this version can read")

// redactYAML returns the document without comments and with everything that is not known to be
// no secret replaced. It fails on anything it cannot read.
func redactYAML(b []byte) ([]byte, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc map[string]any
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return []byte{}, nil // empty, or only comments
	} else if err != nil {
		return nil, errUnreadable
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, errUnreadable
	}
	if doc == nil {
		return []byte{}, nil
	}
	return yaml.Marshal(redact(doc, companyShape()))
}

// unreadablePatch replaces a recorded edit that cannot be redacted.
const unreadablePatch = `"left out: it could not be read"`

// redactPatch redacts a recorded company.yaml edit ({"ops":[{"path":[...],"value":...}]}).
func redactPatch(s string) string {
	// JSON is YAML; parsing it this way keeps integers as integers.
	var patch map[string]any
	if !json.Valid([]byte(s)) || yaml.Unmarshal([]byte(s), &patch) != nil || len(patch) != 1 {
		return unreadablePatch
	}
	ops, ok := patch["ops"].([]any)
	if !ok {
		return unreadablePatch
	}
	for _, o := range ops {
		op, ok := o.(map[string]any)
		if !ok || len(op) != 2 {
			return unreadablePatch
		}
		path, isPath := op["path"].([]any)
		v, hasValue := op["value"]
		if !isPath || !hasValue || len(path) == 0 {
			return unreadablePatch
		}
		at := companyShape()
		for _, p := range path {
			k, ok := p.(string)
			isName := at != nil && at.kind == kNamed && nameRe.MatchString(k)
			if !ok || (!isName && !openKeyRe.MatchString(k)) {
				return unreadablePatch
			}
			at = at.child(k)
		}
		op["value"] = redact(v, at)
	}
	b, err := json.Marshal(patch)
	if err != nil {
		return unreadablePatch
	}
	return string(b)
}
