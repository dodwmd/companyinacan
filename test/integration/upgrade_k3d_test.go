//go:build integration

package integration

// specs/078-can-upgrade: the in-cluster half of `can upgrade` on the company TestMakeUpPhasesOnK3d
// just made, with the same images (no release exists, so there is no older platform to start from).
// The command's checks and backup run over SSH and are tested against fakes (core/cli).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/launch"
	"github.com/dodwmd/companyinacan/core/server/reconcile"
	"github.com/dodwmd/companyinacan/core/server/store"
)

func upgradeOnK3d(t *testing.T, o launch.Options, d launch.Deps, siteHost string) {
	t.Helper()
	ctx := context.Background()
	before, err := launch.ReadLive(ctx, d.Kube)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Installed || !before.CoreAvailable || !before.SiteAvailable || before.Restoring || len(before.SiteSHA256) != 64 || len(before.CompanyYAML) == 0 || before.CoreImage != o.Images.Ref(launch.ImageCore) || before.CoreImageSHA256 != o.Images.Images[launch.ImageCore].SHA256 {
		t.Fatalf("what is running was not read: %+v", before)
	}
	target := launch.Stamp{Version: "v0.0.1", Commit: "e2e", Schema: store.LatestMigration()}
	o.Stamp, o.CompanyYAML, o.Routes = &target, before.CompanyYAML, launch.RouteOptions{}
	if _, err := launch.RunUpgrade(ctx, o, d, before); err != nil {
		t.Fatalf("launch.RunUpgrade: %v", err)
	}
	after, err := launch.ReadLive(ctx, d.Kube)
	if err != nil {
		t.Fatal(err)
	}
	if after.Stamp != target {
		t.Fatalf("recorded build %+v, want %+v", after.Stamp, target)
	}
	if string(after.CompanyYAML) != string(before.CompanyYAML) || after.SiteSHA256 != before.SiteSHA256 || after.CookieSecure != before.CookieSecure || after.Domain != before.Domain {
		t.Fatalf("an upgrade changed settings or content:\n%+v\n%+v", before, after)
	}
	// `can upgrade` waits for the plan to have nothing left to run: it must get there.
	eventually(t, 4*time.Minute, "can-core to have no module step left", func() (bool, string) {
		out, err := kubectl("-n", "can-system", "exec", "deploy/can-core", "--", "/can-core", "modules", "plan", "--company-b64", base64.StdEncoding.EncodeToString(after.CompanyYAML))
		if err != nil {
			return false, out
		}
		var res reconcile.Result
		if err := json.Unmarshal([]byte(out[max(strings.Index(out, "{"), 0):]), &res); err != nil {
			return false, out
		}
		pending, _ := reconcile.SplitHeld(res.Actions)
		return len(pending) == 0, out
	})
	// and what it then reads: the real can-core's list of module problems, with nothing failed
	problems, err := launch.ModuleProblems(ctx, d.Kube)
	if err != nil {
		t.Fatalf("launch.ModuleProblems: %v", err)
	}
	for _, m := range problems {
		if m.Failed() {
			t.Fatalf("a module failed in the upgrade: %+v", m)
		}
	}
	eventually(t, 45*time.Second, "the site after the upgrade", func() (bool, string) {
		st, body, _ := edge(t, "GET", "http://"+siteHost+"/", nil, nil)
		return st == 200 && strings.Contains(body, "Heavy things, handled."), body
	})
}
