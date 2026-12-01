package cli

// What `can upgrade` makes of the modules, fed with what can-core itself prints: the real
// reconciler runs an upgrade, then the plan is made by a new reconciler (as `can-core modules plan`,
// a new process, does) and the problems by the real `can-core modules problems`.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/server/audit"
	"github.com/dodwmd/companyinacan/core/server/corecli"
	"github.com/dodwmd/companyinacan/core/server/reconcile"
	"github.com/dodwmd/companyinacan/core/server/registry"
	"github.com/dodwmd/companyinacan/core/server/store"
)

func realModules(t *testing.T, scenario string) (plan, problems string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	inst := reconcile.NewFakeInstaller()
	// as core/server/runtime builds the one it runs and the one it plans with
	reconciler := func() *reconcile.Reconciler {
		r := reconcile.New(db, registry.New(db, "http://can-core"), audit.New(db), inst)
		r.Actor, r.RequireApproval, r.Backoff = "can-core", true, true
		return r
	}
	desired := func(version string, permissions ...string) reconcile.Desired {
		m := &config.Module{ID: "forms", Version: version, Permissions: permissions}
		return reconcile.Desired{
			Company:   &config.Company{Name: "Acme Co", Modules: map[string]config.ModuleEntry{"forms": {}}},
			Manifests: map[string]*config.Module{"forms": m},
		}
	}
	running := reconciler()
	apply := func(d reconcile.Desired, wantErr bool) {
		t.Helper()
		if _, err := running.Apply(ctx, d, reconcile.Options{}); (err != nil) != wantErr {
			t.Fatalf("apply: %v", err)
		}
	}
	next := desired("2")
	if scenario != "failed install" {
		apply(desired("1"), false)
	}
	switch scenario {
	case "ok":
		apply(next, false)
	case "pending": // can-core has not got to it
	case "failed upgrade":
		inst.FailEnable["forms"] = errors.New("rollout timed out")
		apply(next, true)
		// the running can-core holds the retry; a new process cannot know that
		a, err := running.Plan(ctx, next)
		if err != nil || len(a) != 1 || a[0].Held != reconcile.HeldRetry {
			t.Fatalf("%+v %v", a, err)
		}
	case "failed install":
		inst.FailEnable["forms"] = errors.New("image pull failed")
		apply(next, true)
	case "held":
		next = desired("2", "forms.export")
		apply(next, false)
	default:
		t.Fatal(scenario)
	}
	actions, err := reconciler().Plan(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if actions == nil {
		actions = []reconcile.Action{}
	}
	b, err := json.Marshal(reconcile.Result{Actions: actions})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := corecli.Execute([]string{"modules", "problems", "--db", path}, strings.NewReader(""), &out, &errb, func(string) string { return "" }); code != 0 {
		t.Fatal(code, errb.String())
	}
	return string(b), out.String()
}

func TestUpgradeJudgesTheModulesByWhatCanCoreSays(t *testing.T) {
	for _, tc := range []struct {
		scenario, state string
		code            int
		want            []string
	}{
		{"ok", modulesOK, ExitOK, []string{"The platform now runs"}},
		{"held", modulesOK, ExitOK, []string{"waiting for approval: upgrade: forms", "HELD for your approval", "The platform now runs"}},
		{"failed upgrade", modulesFailed, ExitFailure, []string{"NOT COMPLETE", "failed, and can-core retries: forms", "rollout timed out"}},
		{"failed install", modulesFailed, ExitFailure, []string{"NOT COMPLETE", "failed, and can-core retries: forms", "image pull failed"}},
		{"pending", modulesPending, ExitFailure, []string{"NOT COMPLETE", "can-core is not done with: forms", `module "forms" is not done yet`}},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			f := newUpgradeFixture(t)
			f.kube.plan, f.kube.problems = realModules(t, tc.scenario)
			code, out := f.run(t, "--yes", "--module-wait", "1m", "--output", "json")
			if code != tc.code {
				t.Fatalf("code=%d %s\nplan %s\nproblems %s", code, out, f.kube.plan, f.kube.problems)
			}
			if tc.code != ExitOK && strings.Contains(out, "The platform now runs") {
				t.Fatalf("an incomplete upgrade is called done:\n%s", out)
			}
			wantAll(t, out, append(tc.want, `"modules":"`+tc.state+`"`, `"platform_applied":true`)...)
			if f.index("modules approve") >= 0 {
				t.Fatal("approved something")
			}
			finished := f.state(t).Upgrades[0].FinishedAt != ""
			if finished != (tc.code == ExitOK) || strings.Contains(out, `"upgraded":true`) != (tc.code == ExitOK) {
				t.Fatalf("finished=%v:\n%s", finished, out)
			}
		})
	}
}

func TestUpgradeIsNotCompleteWhenCanCoreCannotBeAsked(t *testing.T) {
	for name, set := range map[string]func(*upgradeKube){
		"no plan":     func(k *upgradeKube) { k.plan = "error: boom" },
		"no problems": func(k *upgradeKube) { k.problems = "error: boom" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeFixture(t)
			set(f.kube)
			code, out := f.run(t, "--yes", "--module-wait", "1m")
			if code != ExitFailure || strings.Contains(out, "The platform now runs") {
				t.Fatalf("code=%d %s", code, out)
			}
			wantAll(t, out, "NOT COMPLETE", "could not be asked")
		})
	}
}

func TestUpgradeInterruptedWhileWaitingForModules(t *testing.T) {
	plan, _ := realModules(t, "pending")
	ctx, cancel := context.WithCancel(context.Background())
	old := moduleWaitSleep
	moduleWaitSleep = func(context.Context, time.Duration) { cancel() }
	t.Cleanup(func() { moduleWaitSleep = old })
	var log []string
	f := &upgradeFlags{}
	f.stack.moduleWait = time.Minute
	res := &upgradeResult{}
	err := (&target{}).checkModules(ctx, io.Discard, f, &upgradePrep{kube: &upgradeKube{log: &log, plan: plan}}, res)
	if err == nil || !strings.Contains(err.Error(), "interrupted") || res.Modules != modulesUnknown {
		t.Fatalf("%v %q", err, res.Modules)
	}
}

func TestUpgradePrintsTheWarningsItHasWhenALaterStepFails(t *testing.T) {
	f := newUpgradeFixture(t)
	f.kube.noSite, f.kube.waitErr = true, errors.New("timed out waiting")
	code, out := f.run(t, "--yes")
	if code != ExitFailure {
		t.Fatalf("code=%d %s", code, out)
	}
	wantAll(t, out, `phase "ready" failed`, "warning: the cluster records no published site")
}
