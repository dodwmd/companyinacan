package modbackup

// Redaction of a wrapped application's plain SQL dump (specs/071-company-export). The dump must
// still load, so a value is only replaced by one its column accepts.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var (
	copyRe   = regexp.MustCompile(`^COPY (\S+) \((.*)\) FROM stdin;$`)
	createRe = regexp.MustCompile(`^CREATE (?:UNLOGGED )?TABLE (\S+) \($`)
	columnRe = regexp.MustCompile(`^    ("(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*) (.+?),?$`)
	fkRe     = regexp.MustCompile(`^\s+ADD CONSTRAINT .* FOREIGN KEY .* REFERENCES (?:[A-Za-z0-9_]+\.)?"?([A-Za-z0-9_]+)"?\(.*;$`)
	typeEnd  = regexp.MustCompile(` (DEFAULT|NOT NULL|COLLATE|GENERATED|CONSTRAINT|CHECK)\b`)
)

type sqlColumn struct {
	typ     string
	notNull bool
}

// textual reports whether a column of this type can hold a secret's text. Numbers, booleans,
// times and enumerations are left as they are: they are not secrets, whatever they are called.
func textual(typ string) bool {
	t := strings.TrimSuffix(typ, "[]")
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i]
	}
	t = t[strings.LastIndexByte(t, '.')+1:]
	switch strings.TrimSpace(t) {
	case "text", "character varying", "character", "varchar", "char", "bpchar", "citext", "name", "bytea", "json", "jsonb", "uuid", "xml":
		return true
	}
	return false
}

// replacement is what stands for a secret in the n-th redacted row, in COPY's text format. It is
// NULL where the column allows that; elsewhere it differs from row to row, so that a unique
// column stays unique.
func (c sqlColumn) replacement(n int) string {
	switch {
	case !c.notNull:
		return `\N`
	case strings.HasSuffix(c.typ, "[]"):
		return `{}`
	case c.typ == "bytea":
		return fmt.Sprintf(`\\x%016x`, n)
	case c.typ == "json" || c.typ == "jsonb":
		return fmt.Sprintf(`{"redacted":%d}`, n)
	case c.typ == "uuid":
		return fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
	}
	return fmt.Sprint(n)
}

// redactSQL copies a plain pg_dump, replacing in every COPY block the fields of text columns that
// are named like a credential. A foreign key to a table whose rows were left out is added without
// checking the rows (NOT VALID), or the dump would not load. It holds one line at a time.
func redactSQL(file string, out io.Writer, leftOut []string) error {
	f, err := os.Open(file) //nolint:gosec // the work directory
	if err != nil {
		return fmt.Errorf("the database dump: %w", err)
	}
	defer func() { _ = f.Close() }()
	missing := map[string]bool{}
	for _, t := range leftOut {
		missing[t] = true
	}
	r := bufio.NewReaderSize(f, 64<<10)
	w := bufio.NewWriterSize(out, 64<<10)
	tables := map[string]map[string]sqlColumn{}
	var creating map[string]sqlColumn // the CREATE TABLE being read
	blank := map[int]sqlColumn{}      // field numbers of the COPY block being read
	inCopy, row := false, 0
	for first := true; ; first = false {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		body := bytes.TrimRight(line, "\n")
		if first && !bytes.HasPrefix(body, []byte("--")) {
			return fmt.Errorf("%s is not a plain SQL pg_dump", file)
		}
		switch {
		case inCopy && string(body) == `\.`:
			inCopy = false
		case inCopy && len(blank) > 0:
			row++
			fields := bytes.Split(body, []byte("\t"))
			for i, c := range blank {
				if i < len(fields) && string(fields[i]) != `\N` && len(fields[i]) > 0 {
					fields[i] = []byte(c.replacement(row))
				}
			}
			line = append(bytes.Join(fields, []byte("\t")), '\n')
		case inCopy:
		case creating != nil:
			if bytes.HasPrefix(body, []byte(")")) {
				creating = nil
			} else if m := columnRe.FindSubmatch(body); m != nil && string(m[1]) != "CONSTRAINT" {
				def := string(m[2])
				typ := def
				if at := typeEnd.FindStringIndex(def); at != nil {
					typ = def[:at[0]]
				}
				creating[string(m[1])] = sqlColumn{typ: typ, notNull: strings.Contains(def, "NOT NULL")}
			}
		default:
			if m := createRe.FindSubmatch(body); m != nil {
				creating = map[string]sqlColumn{}
				tables[string(m[1])] = creating
			} else if m := copyRe.FindSubmatch(body); m != nil {
				inCopy, row = true, 0
				blank = map[int]sqlColumn{}
				for i, name := range strings.Split(string(m[2]), ", ") {
					if !secretNameRe.MatchString(name) {
						continue
					}
					c, known := tables[string(m[1])][name]
					switch {
					case !known: // no definition was seen: take it out, whatever it is
						blank[i] = sqlColumn{}
					case textual(c.typ):
						blank[i] = c
					}
				}
			} else if m := fkRe.FindSubmatch(body); m != nil && (missing[string(m[1])] || secretTable(string(m[1]))) && !bytes.HasSuffix(body, []byte("NOT VALID;")) {
				line = append(append([]byte{}, body[:len(body)-1]...), " NOT VALID;\n"...)
			}
		}
		if _, werr := w.Write(line); werr != nil {
			return werr
		}
		if errors.Is(err, io.EOF) {
			return w.Flush()
		}
	}
}

// redactJSON blanks, in a value that is a JSON object or array, the strings under keys named like
// a credential. Anything else is returned as it is.
func redactJSON(s string) string {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[') {
		return s
	}
	d := json.NewDecoder(strings.NewReader(t))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || d.More() {
		return s
	}
	changed := false
	var walk func(v any, secret bool) any
	walk = func(v any, secret bool) any {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				x[k] = walk(e, secret || secretNameRe.MatchString(k))
			}
		case []any:
			for i, e := range x {
				x[i] = walk(e, secret)
			}
		case string:
			if secret && x != "" {
				changed = true
				return ""
			}
		}
		return v
	}
	v = walk(v, false)
	if !changed {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
