package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant/tokengranttest"
)

// The Bitbucket code exchange (internal/connectsrv) and the device grant POST through these
// clients directly, with Basic client credentials / a form body.
func TestCredentialClientsRefuseRedirectedPost(t *testing.T) {
	clients := map[string]*http.Client{
		"tokengrant.HTTPClient": tokengrant.HTTPClient,
		"githubapp.HTTPClient":  githubapp.HTTPClient,
	}
	for name, c := range clients {
		for _, code := range tokengranttest.RedirectCodes {
			other := tokengranttest.NewSecondOrigin(t)
			var first atomic.Int32
			src := tokengranttest.Redirecting(t, code, other.URL+"/stolen", &first)
			req, _ := http.NewRequest(http.MethodPost, src.URL, strings.NewReader("client_secret=s&refresh_token=r"))
			req.SetBasicAuth("key", "secret")
			req.Header.Set("Authorization", "Bearer tok")
			resp, err := c.Do(req)
			if err == nil {
				resp.Body.Close()
				t.Errorf("%s %d: redirected POST was not refused (status %d)", name, code, resp.StatusCode)
			}
			other.AssertUntouched(t, name)
		}
	}
}
