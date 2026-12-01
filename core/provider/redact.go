package provider

import (
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Redacted replaces every secret in output.
const Redacted = "[REDACTED]"

// Redactor removes known secrets and secret-looking assignments from text.
// Known secrets are matched literally; the patterns catch the rest
// (Authorization headers, token=..., password: ...).
type Redactor struct {
	mu      sync.Mutex
	secrets []string
}

var (
	reBearer = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reAssign = regexp.MustCompile(`(?i)((?:token|secret|password|passwd|authorization)["']?\s*[:=]\s*["']?(?:bearer\s+)?)[^\s"',;]{4,}`)
	reKey    = regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY-----)[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----)`)
	// A key cut off before its END line: the lines that look like a PEM body, so that what is
	// printed after them survives. Line breaks may be real or escaped (JSON), and a closing quote
	// ends the body too. Group 2 is the last line break of the body, group 3 what ends a last line
	// that has none.
	reOpenKey = regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY-----)(?:` + pemBodyLine + `(\r?\n|(?:\\r)?\\n))*(?:` + pemBodyLine + `(\z|["']))?`)
	// The userinfo of a URL: a password, or a token given as the user name.
	reUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s"'?#]+@`)
	reAWSKey   = regexp.MustCompile(`(?i)(secret_?access_?key["']?\s*[:=]\s*["']?)[^\s"',;&]{4,}`)
	reAmzSig   = regexp.MustCompile(`(?i)(x-amz-signature=)[^&\s"']+`)
	// k3s join token: K10, the CA hash, then user and password.
	reK3sToken = regexp.MustCompile(`K10[0-9a-fA-F]{32,}(?:::[^\s"',;]+)?`)

	// What can separate two things that only look like one userinfo: a comma between list items,
	// or an escaped line break. reHostLike is what stands before it when that was a whole URL
	// authority.
	reUserinfoBreak = regexp.MustCompile(`,|\\[rn]`)
	reHostLike      = regexp.MustCompile(`^(?:(?:localhost|[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)(?::[0-9]+)?|\[[0-9a-fA-F:.]+\](?::[0-9]+)?)$`)

	// A private key as the line-buffered writer sees it: where it begins and ends, and a line of
	// its body.
	rePEMOpen = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
	rePEMEnd  = regexp.MustCompile(`-----END [A-Z ]*PRIVATE KEY-----`)
	rePEMLine = regexp.MustCompile(`^` + pemBodyLine + `\r?\n?$`)
)

// pemBodyLine matches one line of a PEM private key between its BEGIN and END lines.
const pemBodyLine = `[ \t]*(?:(?:Proc-Type|DEK-Info|Comment):[^\r\n\\]*|[A-Za-z0-9+/=]*)[ \t]*`

// NewRedactor returns an empty redactor.
func NewRedactor() *Redactor { return &Redactor{} }

// Add registers a literal secret. Very short values are ignored (they would
// shred unrelated output).
func (r *Redactor) Add(s string) {
	s = strings.TrimSpace(s)
	if len(s) < 6 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.secrets {
		if e == s {
			return
		}
	}
	r.secrets = append(r.secrets, s)
	// longest first so a secret containing another is removed whole
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
}

// Redact returns s with secrets replaced.
func (r *Redactor) Redact(s string) string {
	r.mu.Lock()
	known := append([]string(nil), r.secrets...)
	r.mu.Unlock()
	for _, k := range known {
		s = strings.ReplaceAll(s, k, Redacted)
	}
	s = reKey.ReplaceAllString(s, "${1} "+Redacted+" ${2}")
	s = reOpenKey.ReplaceAllStringFunc(s, redactOpenKey)
	s = reUserinfo.ReplaceAllStringFunc(s, redactUserinfo)
	s = reAWSKey.ReplaceAllString(s, "${1}"+Redacted)
	s = reAmzSig.ReplaceAllString(s, "${1}"+Redacted)
	s = reK3sToken.ReplaceAllString(s, Redacted)
	s = reBearer.ReplaceAllString(s, "${1}"+Redacted)
	s = reAssign.ReplaceAllString(s, "${1}"+Redacted)
	return s
}

// redactOpenKey replaces the body of a key that has no END line. What ended the body is put back
// as it was, so that no raw line break appears inside a quoted (JSON) string.
func redactOpenKey(match string) string {
	g := reOpenKey.FindStringSubmatch(match)
	begin, lineBreak, last := g[1], g[2], g[3]
	switch {
	case match == begin: // nothing that looks like a body follows: a mention of the marker
		return match
	case last != "": // a closing quote
		return begin + " " + Redacted + last
	case lineBreak != "" && strings.HasSuffix(match, lineBreak): // more text follows
		return begin + " " + Redacted + lineBreak
	case strings.HasPrefix(lineBreak, `\`): // cut off inside an escaped string
		return begin + " " + Redacted + lineBreak
	}
	return begin + " " + Redacted + "\n"
}

// redactUserinfo replaces the userinfo of one match of reUserinfo.
func redactUserinfo(match string) string {
	scheme := reUserinfo.FindStringSubmatch(match)[1]
	userinfo := match[len(scheme) : len(match)-1]
	if at := reUserinfoBreak.FindStringIndex(userinfo); at != nil && reHostLike.MatchString(userinfo[:at[0]]) {
		return match // a URL without userinfo, then something else with an @
	}
	return scheme + Redacted + "@"
}

// Err redacts an error message, keeping nil as nil and the chain unwrappable.
func (r *Redactor) Err(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{r.Redact(err.Error()), err}
}

type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

// Writer wraps w so everything written is redacted. Output is line buffered so
// a secret split across Write calls within one line is still caught, and the
// writer remembers an open private key so that its later lines are dropped; call
// Flush on the result (it implements Flusher) when done.
func (r *Redactor) Writer(w io.Writer) io.Writer { return &redactWriter{r: r, w: w} }

type redactWriter struct {
	r   *Redactor
	w   io.Writer
	buf []byte
	// inKey: a private key began on an earlier line and has not ended.
	inKey bool
}

func (rw *redactWriter) Write(p []byte) (int, error) {
	rw.buf = append(rw.buf, p...)
	for {
		i := strings.IndexByte(string(rw.buf), '\n')
		if i < 0 {
			break
		}
		line := string(rw.buf[:i+1])
		rw.buf = rw.buf[i+1:]
		if err := rw.line(line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// line writes one line, redacted. The BEGIN line of a key carries the marker that its body was
// removed, so the body lines that follow are not written at all.
func (rw *redactWriter) line(line string) error {
	if rw.inKey {
		switch at := rePEMEnd.FindStringIndex(line); {
		case at != nil:
			rw.inKey = false
			// What stands before the END marker is the last of the body; the indent stays.
			line = line[:len(line)-len(strings.TrimLeft(line, " \t"))] + line[at[0]:]
		case rePEMLine.MatchString(line):
			return nil
		default:
			rw.inKey = false // the key was cut off
		}
	}
	if all := rePEMOpen.FindAllStringIndex(line, -1); all != nil {
		rw.inKey = rePEMLine.MatchString(line[all[len(all)-1][1]:])
	}
	_, err := io.WriteString(rw.w, rw.r.Redact(line))
	return err
}

// Flush writes any buffered partial line.
func (rw *redactWriter) Flush() error {
	if len(rw.buf) == 0 {
		return nil
	}
	line := string(rw.buf)
	rw.buf = nil
	return rw.line(line)
}

// Flusher is implemented by writers returned from Redactor.Writer.
type Flusher interface{ Flush() error }
