package exportfmt

import "testing"

// A .csv file opened with ';' or tab as the delimiter splits inside a cell; what follows must not
// be run as a formula either.
func TestCSVSafeOtherDelimiters(t *testing.T) {
	for in, want := range map[string]string{
		`a;=cmd|' /C calc'!A0`: `a;'=cmd|' /C calc'!A0`,
		`a; "=1+1"`:            `a;' "=1+1"`,
		"a\t@SUM(1)":           "a\t'@SUM(1)",
		"a\n+1":                "a\n'+1",
		"a\r\n-1":              "a\r\n'-1",
		"=x;=y":                "'=x;'=y",
		";=1":                  ";'=1",
		"a;b; c = d":           "a;b; c = d",
		"plain":                "plain",
	} {
		if got := CSVSafe(in); got != want {
			t.Errorf("CSVSafe(%q) = %q, want %q", in, got, want)
		}
	}
}
