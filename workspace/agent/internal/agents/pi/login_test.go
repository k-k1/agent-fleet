package pi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

func loginFixture(t *testing.T, registration string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pi-login-fixture")
	script := `#!/bin/sh
set -eu
umask 077
printf '%s\n' 'https://auth.openai.com/api/accounts/authorize?state=fixture-state'
IFS= read -r redirect
case "$redirect" in
  'http://127.0.0.1:1455/auth/callback?state=fixture-state&code=fixture-code&client_id=fixture-client') ;;
  *) exit 2 ;;
esac
printf '%s\n' '{"openai":{"type":"oauth","clientId":"REGISTRATION","access":"fixture-access","refresh":"fixture-refresh","expires":1,"scopes":["chatgpt.tokens.use.direct"]}}' > "$PI_CODING_AGENT_DIR/auth.json"
`
	if err := os.WriteFile(bin, []byte(strings.ReplaceAll(script, "REGISTRATION", registration)), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestPiChatGPTLoginStagesAndReplacesRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(chatGPTPreviewEnv, "1")
	start := func(bin string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handleLoginStart(w, httptest.NewRequest(http.MethodPost, "/connections/pi/start", nil), bin)
		if w.Code != http.StatusOK {
			t.Fatalf("start: %d %s", w.Code, w.Body.String())
		}
		var flow struct {
			ID  string `json:"flow_id"`
			URL string `json:"url"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &flow); err != nil || flow.ID == "" || authState(flow.URL) != "fixture-state" {
			t.Fatalf("invalid login flow: %v %+v", err, flow)
		}
		t.Cleanup(func() {
			if f := loginFlows.Take(flow.ID); f != nil {
				f.Close()
			}
		})
		return flow.ID
	}
	complete := func(id, state string, status int) {
		t.Helper()
		redirect := "http://127.0.0.1:1455/auth/callback?state=" + state + "&code=fixture-code&client_id=fixture-client"
		data, _ := json.Marshal(map[string]string{"flow_id": id, "code": redirect})
		w := httptest.NewRecorder()
		HandleLoginComplete(w, httptest.NewRequest(http.MethodPost, "/connections/pi/complete", strings.NewReader(string(data))))
		if w.Code != status {
			t.Fatalf("complete: %d %s", w.Code, w.Body.String())
		}
	}
	readRegistrationID := func(expected string) {
		t.Helper()
		if got, err := readRegistration(loginRoot()); err != nil || got != expected {
			t.Fatalf("unexpected registration: %v", err)
		}
	}
	first := start(loginFixture(t, "registered-first"))
	complete(first, "other-state", http.StatusBadRequest)
	if _, err := readRegistration(loginRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unrelated callback published a registration")
	}
	complete(first, "fixture-state", http.StatusOK)
	readRegistrationID("registered-first")

	second := start(loginFixture(t, "registered-second"))
	readRegistrationID("registered-first")
	complete(second, "fixture-state", http.StatusOK)
	readRegistrationID("registered-second")
	w := httptest.NewRecorder()
	HandleLoginDisconnect(w, httptest.NewRequest(http.MethodDelete, "/connections/pi", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	if _, err := readRegistration(loginRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Pi login survived disconnect")
	}
}

func TestPiChatGPTLoginRequiresOptInAndPolicy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, enabled := range []bool{false, true} {
		if enabled {
			t.Setenv(chatGPTPreviewEnv, "1")
			store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
			if _, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}}); err != nil {
				t.Fatal(err)
			}
			routepolicy.WaitListeners()
			old := routepolicy.Active
			routepolicy.Active = func() *routepolicy.Store { return store }
			t.Cleanup(func() { routepolicy.Active = old })
		}
		w := httptest.NewRecorder()
		handleLoginStart(w, httptest.NewRequest(http.MethodPost, "/connections/pi/start", nil), "/should-not-start")
		want := http.StatusConflict
		if enabled {
			want = http.StatusForbidden
		}
		if w.Code != want {
			t.Fatalf("enabled=%v: got %d %s, want %d", enabled, w.Code, w.Body.String(), want)
		}
		if _, err := os.Stat(loginRoot()); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("refused sign-in created a login directory")
		}
	}
}
