package board

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/dodwmd/companyinacan/core/modclient"
)

// A can-core token never reaches the external introspection endpoint, by the API or the web UI,
// installed under can-core or not.
func TestCanTokensAreNotSentToTheExternalIntrospection(t *testing.T) {
	var seen []string
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, string(body))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer external.Close()
	core := httptest.NewServer(http.NotFoundHandler())
	defer core.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("module-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ParseConfig([]byte("keyring_file: /k\nui: {enabled: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	api := authChain(&StaticTokens{}, external.URL, "svc-credential")
	can := &modclient.Client{BaseURL: core.URL, TokenFile: tokenFile, ModuleID: ModuleBoard}
	chains := map[string]Authenticator{
		"API":                     api,
		"UI":                      newWebUI(c, nil, api, can, ModuleBoard, slog.Default()).Auth,
		"UI without a section":    newWebUI(c, nil, api, can, "", slog.Default()).Auth,
		"UI standalone, no check": newWebUI(c, nil, api, nil, "", slog.Default()).Auth,
	}
	send := func(a Authenticator, token string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		_, _ = a.Authenticate(r)
		if f, ok := a.(freshAuthenticator); ok {
			_, _ = f.AuthenticateFresh(r)
		}
	}
	for name, a := range chains {
		seen = nil
		send(a, "canpat_abcdefgh12345678")
		send(a, "canpat_cut off")
		if len(seen) != 0 {
			t.Errorf("%s: sent outside: %v", name, seen)
		}
		send(a, "idp-"+name)
		if len(seen) == 0 {
			t.Errorf("%s: another token is no longer introspected", name)
		}
	}
}
