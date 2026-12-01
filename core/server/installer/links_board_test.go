package installer

import (
	"testing"

	"github.com/dodwmd/companyinacan/core/board"
	"github.com/dodwmd/companyinacan/core/server/modsecrets"
)

// board and entity get the read-only lookup credential, the directory's address in a configuration
// their binary accepts, and one NetworkPolicy on each side (specs/077-board-directory-link).
func TestBoardAndEntityAreConnectedToPeople(t *testing.T) {
	_, api, enable := linkFixture(t)
	enable("people", false)
	for _, id := range []string{"board", "entity"} {
		enable(id, true)
		egress := toJSON(dig(get(t, api, "NetworkPolicy", "mod-"+id, "can-wire-to-people"), "spec"))
		want := `{"egress":[{"ports":[{"port":8081,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"mod-people"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"people"}}}]}],"podSelector":{"matchLabels":{"app.kubernetes.io/name":"` + id + `"}},"policyTypes":["Egress"]}`
		if egress != want {
			t.Errorf("%s egress:\n%s\nwant\n%s", id, egress, want)
		}
		if !exists(api, "NetworkPolicy", "mod-people", "can-wire-from-"+id) {
			t.Errorf("%s: people does not admit it", id)
		}
		if tok := secretValue(t, api, "mod-people", modsecrets.PeopleLookupKey); secretValue(t, api, "mod-"+id, modsecrets.BoardDirectoryKey) != tok {
			t.Errorf("%s does not hold the lookup token", id)
		}
		text, _ := dig(get(t, api, "ConfigMap", "mod-"+id, id+"-config"), "data", id+".yaml").(string)
		c, err := board.ParseConfig([]byte(text))
		if err != nil || c.Directory.URL != "http://people-api.mod-people.svc.cluster.local:8081" || !c.Directory.AllowInsecureHTTP {
			t.Errorf("%s config: %v\n%s", id, err, text)
		}
		enable(id, false)
		if exists(api, "NetworkPolicy", "mod-"+id, "can-wire-to-people") || exists(api, "NetworkPolicy", "mod-people", "can-wire-from-"+id) ||
			secretValue(t, api, "mod-"+id, modsecrets.BoardDirectoryKey) != "" {
			t.Errorf("%s keeps the connection after the disconnect", id)
		}
	}
}
