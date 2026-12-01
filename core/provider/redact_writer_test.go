package provider

import (
	"bytes"
	"testing"
)

// A key written over several lines, as `can up` writes remote output, shows none of its body.
func TestRedactWriterRemovesAMultiLineKey(t *testing.T) {
	const (
		begin = "-----BEGIN RSA PRIVATE KEY-----" // scan-secrets:allow fake key text proving the redactor works
		end   = "-----END RSA PRIVATE KEY-----"
		body  = "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00AA\n\nMIIEpAIBAAKC\nb3BlbnNzaC1r\nQUJD==\n"
	)
	for name, c := range map[string]struct{ in, want string }{
		"whole":            {"a\n" + begin + "\n" + body + end + "\nb\n", "a\n" + begin + " " + Redacted + "\n" + end + "\nb\n"},
		"indented":         {"  key: " + begin + "\r\n  MIIEpAIBAAKC\r\n  " + end + "\r\n", "  key: " + begin + " " + Redacted + "\r\n  " + end + "\r\n"},
		"cut off":          {begin + "\n" + body + "CAN_ERROR: boom\nafter\n", begin + " " + Redacted + "\nCAN_ERROR: boom\nafter\n"},
		"no final newline": {begin + "\nMIIEpAIBAAKC", begin + " " + Redacted + "\n"},
		"mention":          {"no " + begin + " found here\nplainword\n", "no " + begin + " found here\nplainword\n"},
	} {
		// In one write, as the remote log arrives, and a byte at a time.
		for _, step := range []int{len(c.in), 1} {
			var buf bytes.Buffer
			w := NewRedactor().Writer(&buf)
			for i := 0; i < len(c.in); i += step {
				if _, err := w.Write([]byte(c.in[i:min(i+step, len(c.in))])); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.(Flusher).Flush(); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != c.want {
				t.Errorf("%s (writes of %d):\n got %q\nwant %q", name, step, got, c.want)
			}
		}
	}
}
