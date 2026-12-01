package provider

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// Bounds of the remote text repeated in a bootstrap error.
const (
	maxCause = 300
	maxStep  = 40
)

// What the bootstrap script prints (core/provider/bootstrap.go): the summary after a failed k3s
// installer, and the warning before it runs the installer again.
const (
	installerFailed = "CAN_ERROR: the k3s installer failed"
	installerRetry  = "CAN_WARN: download of k3s failed"
)

// Terminal escape sequences: CSI (colours, cursor) and OSC (window title, links).
var reANSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b\n]*(\x07|\x1b\\)`)

// printable drops terminal escapes and control characters from remote output; line breaks stay.
func printable(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\r':
			return '\n'
		case c == '\t':
			return ' '
		case !unicode.IsPrint(c):
			return -1
		}
		return c
	}, reANSI.ReplaceAllString(s, ""))
}

// bootstrapError names the step the bootstrap script stopped in and what it said about why. The
// exit status alone ("ssh host: exit status 1") says neither, and the error line is often all
// that reaches a report or a bug report. The cause is the script's last CAN_ERROR line, else the
// last line of output (apt, ufw, systemctl, ssh). Where that CAN_ERROR only says the k3s
// installer failed, the installer's own [ERROR] line of that attempt is given instead.
// The log must be printable and redacted.
func bootstrapError(log string, err error) error {
	var step, last, scriptErr, installerErr string
	for _, l := range strings.Split(log, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if s, ok := strings.CutPrefix(l, "CAN_STEP: "); ok {
			step, installerErr = s, ""
			continue
		}
		last = l
		switch {
		case strings.HasPrefix(l, installerRetry):
			installerErr = "" // that attempt's error is dealt with
		case strings.HasPrefix(l, "[ERROR]"):
			installerErr = l
		case strings.HasPrefix(l, "CAN_ERROR:"):
			scriptErr = l
		}
	}
	cause := scriptErr
	switch {
	case cause == "":
		cause = last
	case cause == installerFailed && installerErr != "":
		cause = installerErr
	}
	where := ""
	if step != "" {
		where = " at step " + cut(step, maxStep)
	}
	if cause != "" {
		cause = ": " + cut(cause, maxCause)
	}
	return fmt.Errorf("bootstrap failed%s (bash %s): %w%s", where, bootstrapPath, err, cause)
}

// cut shortens s to at most n bytes of whole characters, marking that it did.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
