package provider

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRedactKnownSecretsAndPatterns(t *testing.T) {
	r := NewRedactor()
	r.Add("s3cr3t-token-value")
	r.Add("ab") // too short: ignored
	cases := map[string]string{
		"use s3cr3t-token-value now":                 "use " + Redacted + " now",
		"Authorization: Bearer abcdefghijklmnop1234": "Authorization: Bearer " + Redacted,
		"token=hunter2hunter2 next":                  "token=" + Redacted + " next",
		`{"password": "p4ssw0rd!!"}`:                 `{"password": "` + Redacted + `"}`,
		"-----BEGIN OPENSSH PRIVATE KEY-----\nAAA\nBBB\n-----END OPENSSH PRIVATE KEY-----": "-----BEGIN OPENSSH PRIVATE KEY----- " + Redacted + " -----END OPENSSH PRIVATE KEY-----", // scan-secrets:allow fake key text proving the redactor works
		"nothing secret here, ab": "nothing secret here, ab",
	}
	for in, want := range cases {
		if got := r.Redact(in); got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRedactURLsCloudKeysJoinTokensAndCutKeys(t *testing.T) {
	r := NewRedactor()
	hash := strings.Repeat("0a", 32)
	const begin = "-----BEGIN OPENSSH PRIVATE KEY-----" // scan-secrets:allow fake key text proving the redactor works
	cases := map[string]string{
		"fetch https://bob:hunter22@example.com/x":          "fetch https://" + Redacted + "@example.com/x", // scan-secrets:allow fake credential
		"clone https://ghp_abcdef@example.com failed":       "clone https://" + Redacted + "@example.com failed",
		"s3:https://k:p@ss@host:9000/bucket":                "s3:https://" + Redacted + "@host:9000/bucket", // scan-secrets:allow fake credential
		"https://example.com:443/a@b?c=d@e":                 "https://example.com:443/a@b?c=d@e",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG next":  "AWS_SECRET_ACCESS_KEY=" + Redacted + " next", // scan-secrets:allow fake credential
		`aws_secret_access_key = "abcd1234efgh"`:            `aws_secret_access_key = "` + Redacted + `"`,  // scan-secrets:allow fake credential
		"GET /o?X-Amz-Date=1&X-Amz-Signature=deadbeef0&a=1": "GET /o?X-Amz-Date=1&X-Amz-Signature=" + Redacted + "&a=1",
		"join K10" + hash + "::server:abc123def now":        "join " + Redacted + " now",
		"K10" + hash: Redacted,
		// A key with no END line: its body goes, what follows stays.
		begin + "\nb3BlbnNzaC1rZXk=\nAAAAB3Nz\nCAN_ERROR: boom":                   begin + " " + Redacted + "\nCAN_ERROR: boom",
		"  " + begin + "\r\n  Proc-Type: 4,ENCRYPTED\r\n\r\n  MIIEpAIB\r\n  Ab==": "  " + begin + " " + Redacted + "\n",
		`{"k":"` + begin + `\nMIIEpAIB\nAAAA"}`:                                   `{"k":"` + begin + " " + Redacted + `"}`,
		`{"k":"` + begin + `\nMIIEpAIB\nsee below"}`:                              `{"k":"` + begin + " " + Redacted + `\nsee below"}`,
		`{"k":"` + begin + `\r\nMIIEpAIB\r\n`:                                     `{"k":"` + begin + " " + Redacted + `\r\n`,
		"no " + begin + " found here":                                             "no " + begin + " found here",
		// A password may hold a comma or a backslash, also after what looks like a host: redacting
		// too much is the safe side.
		"https://john.doe:2024,Secret!@git.example.com/x": "https://" + Redacted + "@git.example.com/x", // scan-secrets:allow fake credential
		"https://localhost:12,abcdef@git.example.com/x":   "https://" + Redacted + "@git.example.com/x", // scan-secrets:allow fake credential
		"https://john.doe,hunter22@git.example.com/x":     "https://" + Redacted + "@git.example.com/x", // scan-secrets:allow fake credential
		`https://john.doe\nick:hunter22@example.com/x`:    "https://" + Redacted + "@example.com/x",     // scan-secrets:allow fake credential
	}
	for in, want := range cases {
		got := r.Redact(in)
		if got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := r.Redact(got); again != got {
			t.Errorf("redacting twice changed %q to %q", got, again)
		}
	}
}

func TestRedactErrKeepsChain(t *testing.T) {
	r := NewRedactor()
	r.Add("topsecretvalue")
	base := errors.New("boom topsecretvalue")
	err := r.Err(base)
	if strings.Contains(err.Error(), "topsecretvalue") {
		t.Fatal("secret leaked in error")
	}
	if !errors.Is(err, base) {
		t.Fatal("error chain lost")
	}
	if r.Err(nil) != nil {
		t.Fatal("nil must stay nil")
	}
}

func TestRedactWriterCatchesSecretSplitAcrossWrites(t *testing.T) {
	r := NewRedactor()
	r.Add("splitsecret123")
	var buf bytes.Buffer
	w := r.Writer(&buf)
	_, _ = w.Write([]byte("value is split"))
	_, _ = w.Write([]byte("secret123 end\nnext line"))
	if err := w.(Flusher).Flush(); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if strings.Contains(got, "splitsecret123") || strings.Contains(got, "split") && strings.Contains(got, "secret123") {
		t.Fatalf("leak: %q", got)
	}
	if !strings.Contains(got, "next line") {
		t.Fatalf("flush lost data: %q", got)
	}
}

func TestResolveSecretRegistersWithRedactor(t *testing.T) {
	d := Deps{
		Getenv:   func(k string) string { return map[string]string{"HCLOUD_TOKEN": "tok-from-env-1234"}[k] },
		ReadFile: func(string) ([]byte, error) { return []byte("tok-from-file-5678\n"), nil },
	}
	d.defaults()
	for ref, want := range map[string]string{"env:HCLOUD_TOKEN": "tok-from-env-1234", "file:/x/y": "tok-from-file-5678"} {
		got, err := d.ResolveSecret(ref)
		if err != nil || got != want {
			t.Fatalf("%s: %q %v", ref, got, err)
		}
		if strings.Contains(d.Redactor.Redact("x "+want), want) {
			t.Fatalf("%s not registered with redactor", ref)
		}
	}
	for _, bad := range []string{"env:MISSING", "plain"} {
		_, err := d.ResolveSecret(bad)
		if err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}
