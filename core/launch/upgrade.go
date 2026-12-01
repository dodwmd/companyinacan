package launch

// `can upgrade` (specs/078-can-upgrade): the software of a running company is replaced by that of
// the `can` being run, with the same idempotent steps `can up` uses. Nothing here changes
// company.yaml, the admin accounts, the site's content or which hosts are routed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/dodwmd/companyinacan/core/backup"
	"github.com/dodwmd/companyinacan/core/provider"
	"github.com/dodwmd/companyinacan/core/routing"
	"github.com/dodwmd/companyinacan/core/site"
)

// PhaseSiteImage replaces the image of the site pod; the content it serves is left as it is.
const PhaseSiteImage = "site-image"

// Live is what the cluster says about the running platform.
type Live struct {
	// Installed is false when there is no can-core Deployment.
	Installed     bool
	Stamp         Stamp
	CoreAvailable bool
	SiteAvailable bool
	CookieSecure  bool
	CompanyName   string
	Domain        string
	CompanyYAML   []byte
	SiteSHA256    string // of the published content; "" when there is none
	// CoreImage is the can-core image deployed, CoreImageSHA256 the checksum of its tarball ("" for a
	// release image).
	CoreImage, CoreImageSHA256 string
	ACMEEmail                  string
	// Restoring is true while `can restore` has the server.
	Restoring bool
}

// ReadLive reads the running platform. It changes nothing.
func ReadLive(ctx context.Context, k Kube) (Live, error) {
	var l Live
	get := func(args ...string) (string, error) {
		out, err := k.Run(ctx, nil, args...)
		return strings.TrimSpace(out), err
	}
	out, err := get("-n", SystemNS, "get", "deploy", "can-core", "--ignore-not-found", "-o", "json")
	if err != nil {
		return l, fmt.Errorf("cannot reach the cluster: %w", err)
	}
	if out == "" {
		return l, nil
	}
	var d struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
						Env   []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			AvailableReplicas int `json:"availableReplicas"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		return l, fmt.Errorf("the can-core Deployment is not readable: %w", err)
	}
	l.Installed, l.Stamp, l.CoreAvailable = true, stampFrom(d.Metadata.Annotations), d.Status.AvailableReplicas > 0
	l.CoreImageSHA256 = d.Spec.Template.Metadata.Annotations[imageAnnotation]
	restoreEnv := false
	if c := d.Spec.Template.Spec.Containers; len(c) > 0 {
		l.CoreImage = c[0].Image
		for _, e := range c[0].Env {
			switch e.Name {
			case "CAN_COOKIE_SECURE":
				l.CookieSecure = e.Value == "true"
			case "CAN_COMPANY_NAME":
				l.CompanyName = e.Value
			case "CAN_COMPANY_DOMAIN":
				l.Domain = e.Value
			case "CAN_RESTORE":
				restoreEnv = e.Value != ""
			}
		}
	}
	company, err := k.Run(ctx, nil, "-n", SystemNS, "get", "configmap", "company", "--ignore-not-found", "-o", `jsonpath={.data.company\.yaml}`)
	if err != nil {
		return l, fmt.Errorf("read the company.yaml in the cluster: %w", err)
	}
	l.CompanyYAML = []byte(company)
	if out, err = get("-n", SystemNS, "get", "deploy", "site", "--ignore-not-found", "-o", "jsonpath={.status.availableReplicas}"); err != nil {
		return l, fmt.Errorf("read the site Deployment: %w", err)
	}
	l.SiteAvailable = out != "" && out != "0"
	sha := "jsonpath={.metadata.annotations." + strings.ReplaceAll(site.AnnotationSHA, ".", `\.`) + "}"
	if l.SiteSHA256, err = get("-n", SystemNS, "get", "configmap", "site-content", "--ignore-not-found", "-o", sha); err != nil {
		return l, fmt.Errorf("read the published site: %w", err)
	}
	// Applying the platform base replaces Traefik's values: keep the certificate address they hold.
	if out, err = get("-n", "kube-system", "get", "helmchartconfig", "traefik", "--ignore-not-found", "-o", "jsonpath={.spec.valuesContent}"); err != nil {
		return l, fmt.Errorf("read the Traefik settings: %w", err)
	}
	var v struct {
		Resolvers map[string]struct {
			ACME struct {
				Email string `yaml:"email"`
			} `yaml:"acme"`
		} `yaml:"certificatesResolvers"`
	}
	if err := yaml.Unmarshal([]byte(out), &v); err != nil {
		return l, fmt.Errorf("the Traefik settings are not readable: %w", err)
	}
	l.ACMEEmail = v.Resolvers["letsencrypt"].ACME.Email
	// `can restore` removes the setting when it is done; a running can-core is asked too.
	l.Restoring = restoreEnv
	if l.CoreAvailable {
		s, err := get("-n", SystemNS, "exec", "deploy/can-core", "--", "/can-core", "restore", "status")
		l.Restoring = restoreEnv || (err == nil && strings.HasPrefix(s, "restoring "))
	}
	return l, nil
}

// TimerOnHost reports whether the server has a working backup timer.
func TimerOnHost(ctx context.Context, host provider.Runner, s backup.Settings) (bool, error) {
	return (&runner{d: Deps{Host: host}}).timerOnHost(ctx, s)
}

// UpgradeSteps describes what RunUpgrade does, in order, for a plan.
func UpgradeSteps(upload bool) []string {
	s := []string{"apply the platform base (namespaces, network policies, RBAC, admission policy, Traefik settings)"}
	if upload {
		s = append(s, "ship the image tarballs over ssh, verify and import them")
	}
	s = append(s,
		"write the routing facts again in this version's form, with the same hosts",
		"replace can-core and wait for it (the admin UI and module API are down meanwhile; its database migrates when it starts)")
	return append(s,
		"replace /usr/local/bin/can on the server",
		"replace the image of the site pod; the published content stays",
		"wait until can-core and the site are available",
		"can-core then upgrades installed modules by itself; an upgrade that widens what a module may do waits for your approval")
}

// RunUpgrade replaces the platform of the running company live with the images of o. o.Company and
// o.CompanyYAML are the company.yaml of the cluster, which is not written. Like Run, it is safe to
// run again after an interruption.
func RunUpgrade(ctx context.Context, o Options, d Deps, live Live) (*Result, error) {
	if !live.Installed {
		return nil, errors.New("there is no can-core in the cluster to upgrade")
	}
	if o.Timeouts == (Timeouts{}) {
		o.Timeouts = DefaultTimeouts()
	}
	if o.ACMEEmail == "" {
		o.ACMEEmail = live.ACMEEmail
	}
	r := &runner{o: o, d: d, res: &Result{CompanyYAML: o.CompanyYAML}}
	started := r.now()
	core := CoreOptions{Image: o.Images.Ref(ImageCore), ImageSHA256: o.Images.Images[ImageCore].SHA256,
		CompanyName: live.CompanyName, Domain: live.Domain, CookieSecure: live.CookieSecure}

	type step struct {
		name, title string
		fn          func() (bool, string, error)
	}
	steps := []step{
		{PhaseBase, "platform base", func() (bool, string, error) { return false, "", r.base(ctx) }},
		{PhaseImages, "container images", func() (bool, string, error) { return r.images(ctx) }},
		{PhaseRouting, "routing facts", func() (bool, string, error) { return r.refreshRouting(ctx) }},
		{PhaseCore, "can-core", func() (bool, string, error) { return false, "", r.core(ctx, core) }},
	}
	if d.Host != nil && o.CLI != nil {
		st, err := d.Store.Load()
		if err != nil {
			return nil, err
		}
		backups := st.Launch != nil && st.Launch.BackupInstalled
		steps = append(steps, step{PhaseCLI, "can CLI on the server", func() (bool, string, error) { return r.cli(ctx, backups) }})
	}
	steps = append(steps,
		step{PhaseSiteImage, "site pod", func() (bool, string, error) { return r.siteImage(ctx, live.SiteSHA256) }},
		step{PhaseReady, "wait for readiness", func() (bool, string, error) { return false, "", r.ready(ctx) }})

	r.tot = len(steps)
	if err := d.Store.Mutate(func(s *provider.State) error {
		l := launchOf(s)
		delete(l.Phases, PhaseReady)
		l.Upgrading = true
		return nil
	}); err != nil {
		return nil, err
	}
	for _, s := range steps {
		if err := ctx.Err(); err != nil {
			return r.res, err
		}
		if err := r.phase(ctx, s.name, s.title, s.fn); err != nil {
			var pe *PhaseError
			if errors.As(err, &pe) {
				pe.Resume = "run `can upgrade` again with the same flags; finished steps are re-applied harmlessly. If it cannot work, see docs/upgrading.md"
			}
			r.res.Total = r.now().Sub(started)
			return r.res, err
		}
	}
	r.res.Total = r.now().Sub(started)
	return r.res, d.Store.Mutate(func(s *provider.State) error { launchOf(s).Upgrading = false; return nil })
}

func (r *runner) refreshRouting(ctx context.Context) (bool, string, error) {
	out, err := r.kube(ctx, nil, "-n", routing.Namespace, "get", "configmap", routing.ConfigMapName, "--ignore-not-found", "-o", "json")
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(out) == "" {
		r.res.Warnings = append(r.res.Warnings, "there are no routing facts in the cluster, so modules are not routed: run `can up` with your usual flags")
		return true, "none in the cluster", nil
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &cm); err != nil {
		return false, "", fmt.Errorf("ConfigMap %s/%s is not readable: %w", routing.Namespace, routing.ConfigMapName, err)
	}
	facts, err := routing.Parse(cm.Data)
	if err != nil {
		return false, "", err
	}
	m, err := facts.Manifest()
	if err != nil {
		return false, "", err
	}
	_, err = r.apply(ctx, m, true)
	return false, "", err
}

func (r *runner) siteImage(ctx context.Context, sha string) (bool, string, error) {
	if sha == "" {
		r.res.Warnings = append(r.res.Warnings, "the cluster records no published site, so the site pod was not replaced: run `can up` with your usual flags")
		return true, "no published site recorded", nil
	}
	m, err := SiteManifests(r.o.Images.Ref(ImageStatic), sha, r.o.Images.Images[ImageStatic].SHA256)
	if err != nil {
		return false, "", err
	}
	if _, err := r.apply(ctx, m, false); err != nil {
		return false, "", err
	}
	_, err = r.kube(ctx, nil, "-n", SystemNS, "rollout", "status", "deploy/site", secs(r.o.Timeouts.Rollout))
	return false, "", err
}
