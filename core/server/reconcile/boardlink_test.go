package reconcile

import (
	"context"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/config"
)

// board and entity are connected to the directory only when company.yaml asks for it, each on its
// own, and the plan says what asking and no longer asking do (specs/077-board-directory-link).
func TestBoardDirectoryLinkIsOptIn(t *testing.T) {
	ctx := context.Background()
	for _, id := range config.BoardModules {
		g := newRig(t)
		mod, people := shipped(t, id), shipped(t, "people")
		asks := func(d Desired) Desired {
			e := d.Company.Modules[id]
			e.Settings = map[string]any{"identity": "directory"}
			d.Company.Modules[id] = e
			return d
		}
		apply := func(d Desired) {
			t.Helper()
			if _, err := g.r.Apply(ctx, d, Options{}); err != nil {
				t.Fatal(err)
			}
		}
		connected := func() string {
			t.Helper()
			s, ok := g.fk.EnabledSpec(id)
			if !ok {
				t.Fatal(id + " is not running")
			}
			return providers(s.Links)
		}
		// without people it installs and runs as before
		apply(desired(nil, nil, mod))
		apply(desired(nil, nil, mod, people))
		if got := connected(); got != "" {
			t.Fatalf("%s connected without the opt-in to %q", id, got)
		}
		optIn := asks(desired(nil, nil, mod, people))
		plan, err := g.r.Plan(ctx, optIn)
		reason := reasonOf(plan, id)
		if err != nil || kinds(plan) != "upgrade:"+id || !strings.Contains(reason, "connects to people") {
			t.Fatalf("%s: %+v %v", id, plan, err)
		}
		if len([]rune(reason)) > 240 {
			t.Errorf("%s: the admin UI would truncate the reason (%d runes)", id, len([]rune(reason)))
		}
		apply(optIn)
		if got := connected(); got != "people" {
			t.Fatalf("%s: links %q", id, got)
		}
		d := optIn
		if got := providers(links(d, nil, id, true)); got != "people" {
			t.Errorf("%s: wanted links %q", id, got)
		}
		d.Company.Primary = map[string]string{"directory": "ldap"}
		if got := links(d, nil, id, true); len(got) != 0 {
			t.Errorf("%s: connected to a provider that is not primary: %+v", id, got)
		}
		order := installOrder(optIn.enabled())
		if indexOf(order, "people") > indexOf(order, id) {
			t.Errorf("%s: order %v", id, order)
		}
	}
}

func TestBoardModeNotes(t *testing.T) {
	company := func(id string, settings map[string]any) *config.Company {
		on := true
		return &config.Company{Modules: map[string]config.ModuleEntry{id: {Enabled: &on, Settings: settings}}}
	}
	dir := map[string]any{"identity": "directory"}
	for _, id := range config.BoardModules {
		for name, c := range map[string]struct {
			was, next *config.Company
			want      string
		}{
			"opting in":   {company(id, nil), company(id, dir), id + " knows which person"},
			"opting out":  {company(id, dir), company(id, nil), "no " + id + " sign-in"},
			"unchanged":   {company(id, dir), company(id, dir), ""},
			"not enabled": {company(id, dir), &config.Company{}, ""},
		} {
			got := strings.Join(ModeNotes(c.was, c.next), "; ")
			if (c.want == "" && got != "") || !strings.Contains(got, c.want) {
				t.Errorf("%s %s: %q, want %q", id, name, got, c.want)
			}
		}
	}
}
