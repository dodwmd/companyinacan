package installer

import (
	"context"
	"testing"

	"github.com/dodwmd/companyinacan/core/config"
	"github.com/dodwmd/companyinacan/core/people"
	"github.com/dodwmd/companyinacan/core/server/modsecrets"
	"github.com/dodwmd/companyinacan/core/server/reconcile"
)

var workLink = []config.Link{{Capability: "work", Provider: "work", Service: "work", Port: 8080}}

// specs/072-oneonone-action-issues: people gets the tracker's address, its credential and one
// path through both namespaces' policies, and loses all three with the connection.
func TestPeopleIsConnectedToWorkAndDisconnected(t *testing.T) {
	in, api, enable := linkFixture(t)
	ctx := context.Background()
	enable("work", false)
	s := enable("people", false)
	connect := func(links []config.Link) reconcile.Spec {
		t.Helper()
		s.Links = links
		if err := in.Enable(ctx, s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	conf := func() *people.Config {
		t.Helper()
		text, _ := dig(get(t, api, "ConfigMap", "mod-people", "people-config"), "data", "people.yaml").(string)
		c, err := people.ParseConfig([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	connect(workLink)
	if got := conf().Work; got.URL != "http://work.mod-work.svc.cluster.local:8080" || !got.AllowInsecureHTTP {
		t.Fatalf("work = %+v", got)
	}
	tok := secretValue(t, api, "mod-work", modsecrets.WorkPeopleKey)
	if tok == "" || secretValue(t, api, "mod-people", modsecrets.PeopleWorkKey) != tok {
		t.Fatal("the credential was not copied")
	}
	if tok == secretValue(t, api, "mod-work", "CAN_WORK_ADMIN_TOKEN") || secretValue(t, api, "mod-people", "CAN_WORK_ADMIN_TOKEN") != "" {
		t.Fatal("people holds the tracker's administrator token")
	}
	egress := toJSON(dig(get(t, api, "NetworkPolicy", "mod-people", "can-wire-to-work"), "spec"))
	want := `{"egress":[{"ports":[{"port":8080,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"mod-work"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"work"}}}]}],"podSelector":{"matchLabels":{"app.kubernetes.io/name":"people"}},"policyTypes":["Egress"]}`
	if egress != want {
		t.Fatalf("egress %s", egress)
	}
	if !exists(api, "NetworkPolicy", "mod-work", "can-wire-from-people") {
		t.Fatal("no ingress policy")
	}

	connect(nil)
	if conf().Work.URL != "" || secretValue(t, api, "mod-people", modsecrets.PeopleWorkKey) != "" ||
		exists(api, "NetworkPolicy", "mod-people", "can-wire-to-work") || exists(api, "NetworkPolicy", "mod-work", "can-wire-from-people") {
		t.Fatal("people keeps the tracker after the disconnect")
	}

	connect(workLink)
	if err := in.Disable(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	if exists(api, "NetworkPolicy", "mod-people", "can-wire-to-work") || exists(api, "NetworkPolicy", "mod-work", "can-wire-from-people") {
		t.Fatal("still connected to a disabled tracker")
	}
}

// The connection is optional: a tracker without the credential yet (its upgrade failed or waits
// for approval) never stops people from being applied.
func TestPeopleInstallsWithoutTheTrackersCredential(t *testing.T) {
	in, api, enable := linkFixture(t)
	s := enable("people", false)
	s.Links = workLink
	if err := in.Enable(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if secretValue(t, api, "mod-people", modsecrets.PeopleWorkKey) != "" {
		t.Fatal("a credential from nowhere")
	}
}
