package equity

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A can-core token never reaches the external introspection endpoint. The API and the web UI both
// authenticate with the chain built here.
func TestCanTokensAreNotSentToTheExternalIntrospection(t *testing.T) {
	var seen []string
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, string(body))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer external.Close()
	auth := authChain(&StaticTokens{}, external.URL, "svc-credential")
	send := func(token string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		_, _ = auth.Authenticate(r)
		_, _ = auth.AuthenticateFresh(r)
	}
	send("canpat_abcdefgh12345678")
	send("canpat_cut off")
	if len(seen) != 0 {
		t.Errorf("sent outside: %v", seen)
	}
	send("idp-token-12345678")
	if len(seen) == 0 {
		t.Error("another token is no longer introspected")
	}
}
