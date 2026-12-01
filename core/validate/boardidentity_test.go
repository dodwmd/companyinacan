package validate

import (
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/problem"
)

// The directory link of board and entity is asked for in company.yaml, never assumed, and never
// left silently. Without it, and without people, nothing is asked.
func TestBoardIdentitySettings(t *testing.T) {
	company := func(modules string) []problem.Problem {
		return CompanyBytes("company.yaml", []byte("schema: 1\nname: A\ndomain: a.example\nprovider: {type: local}\nmodules:\n"+modules), "../../modules")
	}
	for _, id := range []string{"board", "entity"} {
		for name, c := range map[string]struct{ modules, rule string }{
			"people disabled":       {"  " + id + ": {settings: {identity: directory}}\n  people: {enabled: false}\n", "semantic." + id + "-directory"},
			"people absent":         {"  " + id + ": {settings: {identity: directory}}\n", "semantic." + id + "-directory"},
			"mistyped identity":     {"  " + id + ": {settings: {identity: directroy}}\n  people: {}\n", "semantic." + id + "-settings"},
			"directory with people": {"  " + id + ": {settings: {identity: directory}}\n  people: {}\n", ""},
			"stock without people":  {"  " + id + ": {}\n", ""},
			"stock with people":     {"  " + id + ": {}\n  people: {}\n", ""},
			"disabled with it":      {"  " + id + ": {enabled: false, settings: {identity: directory}}\n", ""},
		} {
			ps := company(c.modules)
			found := false
			for _, p := range ps {
				if c.rule == "" && strings.HasPrefix(p.Rule, "semantic."+id) {
					t.Errorf("%s %s: %s", id, name, p.String())
				}
				found = found || (p.Rule == c.rule && p.Severity == problem.Error)
			}
			if c.rule != "" && !found {
				t.Errorf("%s %s: want %s, got %v", id, name, c.rule, ps)
			}
		}
	}
}
