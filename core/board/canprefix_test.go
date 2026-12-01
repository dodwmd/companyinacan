package board

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dodwmd/companyinacan/core/modclient"
)

// Installed under can-core, a pasted can-core token never reaches the external introspection endpoint.
func TestCanTokensAreNotSentToTheExternalIntrospection(t *testing.T) {
	var seen []string
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 256)
		n, _ := r.Body.Read(body)
		seen = append(seen, string(body[:n]))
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
	api := MultiAuth{&StaticTokens{}, &IntrospectAuthenticator{URL: external.URL}}
	can := &modclient.Client{BaseURL: core.URL, TokenFile: tokenFile, ModuleID: ModuleBoard}
	// Without a module section too: the token is can-core's whether or not it can be used here.
	for _, module := range []string{ModuleBoard, ""} {
		ui := newWebUI(c, nil, api, can, module, slog.Default())
		for _, token := range []string{"canpat_abcdefgh12345678", "canpat_cut off", "idp-token-12345678"} {
			seen = nil
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			_, _ = ui.Auth.Authenticate(r)
			_, _ = ui.Auth.(freshAuthenticator).AuthenticateFresh(r)
			if strings.HasPrefix(token, modclient.TokenPrefix) {
				if len(seen) != 0 {
					t.Errorf("module %q: %q was sent outside: %v", module, token, seen)
				}
			} else if len(seen) == 0 {
				t.Errorf("module %q: another token is no longer introspected", module)
			}
		}
	}
	// The JSON API's own authentication is as it was.
	if _, ok := api[1].(*IntrospectAuthenticator); !ok {
		t.Error("the API chain was changed")
	}
}
