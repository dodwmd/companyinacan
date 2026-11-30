package companyexport

// company.yaml is meant to hold no secret, but webhook URLs are credentials (whoever has one can
// post to the channel) and live in it, and the module settings and provider options are open
// objects. Everything that leaves with an export is redacted here: the document itself and the
// admin UI's recorded edits of it (company_changes.patch_json).

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

const redacted = "REDACTED"

var (
	// secretKeyRe: keys whose value, and everything under it, is a credential. A key ending in
	// "_ref" names where a secret is, and is kept.
	secretKeyRe = regexp.MustCompile(`(?i)(passwords?|passwd|tokens?|secrets?|api[_-]?keys?|private[_-]?keys?|access[_-]?keys?([_-]?id)?|credentials?|webhooks?[_-]?urls?)$`)
	// secretValueRe: values that are credentials wherever they are.
	secretValueRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s?#]*:[^/\s?#]*@|hooks\.slack\.com/|discord(app)?\.com/api/webhooks/|webhook\.office\.com/`)
)

// maxNodes bounds the walk: aliases can multiply a small document.
const maxNodes = 200_000

var errTooLarge = errors.New("the document expands to too many values")

// secretPath reports whether the value at path is a credential by where or what it is called.
func secretPath(path []string) bool {
	if len(path) >= 2 && path[0] == "notifications" && path[1] == "webhooks" {
		return true
	}
	for _, k := range path {
		if secretKeyRe.MatchString(strings.TrimSpace(k)) {
			return true
		}
	}
	return false
}

type redactor struct{ nodes int }

// walk redacts the values of n, found at path, and removes every comment: a commented-out line
// often holds the value that was there before.
func (r *redactor) walk(n *yaml.Node, path []string, depth int) error {
	if r.nodes++; r.nodes > maxNodes || depth > 64 {
		return errTooLarge
	}
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if err := r.walk(c, path, depth+1); err != nil {
				return err
			}
		}
	case yaml.AliasNode:
		// What the alias stands for is redacted for the place it is used in.
		return r.walk(n.Alias, path, depth+1)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			k.HeadComment, k.LineComment, k.FootComment = "", "", ""
			sub := path
			if k.Value != "<<" { // a merge key adds its mapping here
				sub = append(append([]string{}, path...), k.Value)
			}
			if err := r.walk(v, sub, depth+1); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if n.Value == "" || n.Tag == "!!null" || n.Tag == "!!bool" {
			return nil
		}
		ref := len(path) > 0 && strings.HasSuffix(path[len(path)-1], "_ref")
		if secretValueRe.MatchString(n.Value) || (!ref && secretPath(path)) {
			n.Value, n.Tag, n.Style = redacted, "!!str", 0
		}
	}
	return nil
}

// redactYAML returns the document without comments and with every credential replaced.
func redactYAML(b []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 { // empty, or only comments
		return []byte{}, nil
	}
	if err := (&redactor{}).walk(&doc, nil, 0); err != nil {
		return nil, err
	}
	return yaml.Marshal(&doc)
}

// unreadablePatch replaces a recorded edit that cannot be redacted.
const unreadablePatch = `"left out: it could not be read"`

// redactPatch redacts a recorded company.yaml edit ({"ops":[{"path":[...],"value":...}]}).
func redactPatch(s string) string {
	var doc yaml.Node // JSON is YAML; parsing it this way keeps integers as integers
	if !json.Valid([]byte(s)) || yaml.Unmarshal([]byte(s), &doc) != nil || len(doc.Content) != 1 {
		return unreadablePatch
	}
	root := doc.Content[0]
	get := func(m *yaml.Node, key string) *yaml.Node {
		for i := 0; m.Kind == yaml.MappingNode && i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i+1]
			}
		}
		return nil
	}
	ops := get(root, "ops")
	if ops == nil || ops.Kind != yaml.SequenceNode || root.Kind != yaml.MappingNode || len(root.Content) != 2 {
		return unreadablePatch
	}
	r := &redactor{}
	for _, op := range ops.Content {
		p, v := get(op, "path"), get(op, "value")
		var path []string
		if p == nil || v == nil || len(op.Content) != 4 || p.Decode(&path) != nil || r.walk(v, path, 0) != nil {
			return unreadablePatch
		}
	}
	var out any
	if err := root.Decode(&out); err != nil {
		return unreadablePatch
	}
	b, err := json.Marshal(out)
	if err != nil {
		return unreadablePatch
	}
	return string(b)
}
