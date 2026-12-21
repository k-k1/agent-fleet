package grok

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeviceFlowStagesOnlyTheVerifiedLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	binary := filepath.Join(t.TempDir(), "grok")
	script := `#!/bin/sh
set -eu
case "$2" in
  login)
    test ! -t 0
    test "$NO_OPEN_BROWSER" = 1
    test "$GROK_HOME" = "$HOME/.grok"
    test -z "${AF_GROK_ROUTE:-}"
    test "$CURSOR_CONFIG_DIR" = "$HOME/.config/cursor"
    test -z "${XAI_API_KEY:-}"
    mkdir -p "$GROK_HOME"
    printf 'fixture-account' > "$GROK_HOME/auth.json"
    printf 'installer config' > "$GROK_HOME/config.toml"
    if test -n "${AF_TEST_GROK_LOGIN_GATE:-}"; then
      : > "$AF_TEST_GROK_LOGIN_GATE.waiting"
      while test ! -e "$AF_TEST_GROK_LOGIN_GATE"; do sleep 0.01; done
    fi
    printf '%s\n' 'https://cursor.com/api/auth/login?redirect_uri=%2FloginDeepControl%3Fsurface%3Dgrok-build' >&2
    ;;
  whoami)
    case "${HOME##*/}" in
      grok-verify-*) test ! -e "$GROK_HOME/config.toml" ;;
    esac
    if test -f "$GROK_HOME/auth.json" && test "$(cat "$GROK_HOME/auth.json")" = fixture-account; then
      printf '%s\n' '{"isAuthenticated":true,"userInfo":{"userId":"fixture-account"}}'
    else
      printf '%s\n' '{"isAuthenticated":false}'
    fi
    ;;
  logout)
    printf '{}' > "$GROK_HOME/auth.json"
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_GROK_BIN", binary)
	t.Setenv(routeEnv, "terminal-marker")
	t.Setenv("XAI_API_KEY", "test-key")
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(Home(), "config.toml")
	if err := os.WriteFile(cfg, []byte("member config"), 0o600); err != nil {
		t.Fatal(err)
	}
	flow, approval, err := startDeviceFlow()
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	if approval == "" || flow.Dir == Home() {
		t.Fatal("approval URL or staging home missing")
	}
	if err := installLogin(flow.Dir); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(Home(), "auth.json")
	info, err := os.Stat(auth)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth file info = %v, err = %v", info, err)
	}
	if got, err := os.ReadFile(cfg); err != nil || string(got) != "member config" {
		t.Fatalf("member config overwritten: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(flow.Dir, ".grok", "auth.json"), []byte("unverified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installLogin(flow.Dir); err == nil {
		t.Fatal("unverified credentials were accepted")
	}
	if got, err := os.ReadFile(auth); err != nil || string(got) != "fixture-account" {
		t.Fatalf("existing login overwritten: %q, %v", got, err)
	}

	startLogin := func() string {
		t.Helper()
		start := httptest.NewRecorder()
		HandleStart(start, httptest.NewRequest(http.MethodPost, "/connections/grok/start", nil))
		var response struct {
			FlowID string `json:"flow_id"`
			URL    string `json:"url"`
		}
		if err := json.Unmarshal(start.Body.Bytes(), &response); err != nil || start.Code != http.StatusOK ||
			response.FlowID == "" || deviceApprovalURL(response.URL) == "" {
			t.Fatalf("start status = %d, body = %s", start.Code, start.Body)
		}
		t.Cleanup(func() {
			if f := loginFlows.Take(response.FlowID); f != nil {
				f.Close()
			}
		})
		return response.FlowID
	}
	pollLogin := func(id string, connected, stored bool) {
		t.Helper()
		poll := httptest.NewRecorder()
		HandlePoll(poll, httptest.NewRequest(http.MethodPost, "/connections/grok/poll",
			strings.NewReader(`{"flow_id":"`+id+`"}`)))
		var response struct {
			Connected bool `json:"connected"`
			Stored    bool `json:"stored"`
		}
		if err := json.Unmarshal(poll.Body.Bytes(), &response); err != nil || poll.Code != http.StatusOK ||
			response.Connected != connected || response.Stored != stored {
			t.Fatalf("poll status = %d, body = %s, want connected=%v stored=%v", poll.Code, poll.Body, connected, stored)
		}
	}

	id := startLogin()
	pollLogin(id, true, true)
	pollLogin(id, true, false)
	pending := startLogin()
	end := httptest.NewRecorder()
	HandleDisconnect(end, httptest.NewRequest(http.MethodDelete, "/connections/grok", nil))
	if got, err := os.ReadFile(auth); end.Code != http.StatusOK || err != nil || string(got) != "{}" {
		t.Fatalf("logout status = %d, auth = %q, err = %v", end.Code, got, err)
	}
	pollLogin(pending, false, false)
	pollLogin(id, false, false)

	t.Run("disconnect while waiting for the approval URL", func(t *testing.T) {
		gate := filepath.Join(t.TempDir(), "approval")
		t.Setenv("AF_TEST_GROK_LOGIN_GATE", gate)
		start := httptest.NewRecorder()
		done := make(chan struct{})
		release := func() {
			t.Helper()
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Error(err)
			}
		}
		go func() {
			defer close(done)
			HandleStart(start, httptest.NewRequest(http.MethodPost, "/connections/grok/start", nil))
		}()
		t.Cleanup(func() {
			release()
			<-done
			var response struct {
				FlowID string `json:"flow_id"`
			}
			if json.Unmarshal(start.Body.Bytes(), &response) == nil && response.FlowID != "" {
				if f := loginFlows.Take(response.FlowID); f != nil {
					f.Close()
				}
			}
		})
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(gate + ".waiting"); err == nil {
				break
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if !time.Now().Before(deadline) {
				t.Fatal("Grok login did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		disconnect := httptest.NewRecorder()
		HandleDisconnect(disconnect, httptest.NewRequest(http.MethodDelete, "/connections/grok", nil))
		if disconnect.Code != http.StatusOK {
			t.Fatalf("disconnect status = %d, body = %s", disconnect.Code, disconnect.Body)
		}
		release()
		<-done
		if start.Code != http.StatusConflict || !strings.Contains(start.Body.String(), "grok_login_interrupted") {
			t.Fatalf("start survived a concurrent disconnect: %d %s", start.Code, start.Body)
		}
	})
}

func TestDeviceApprovalURLRejectsUnexpectedRedirect(t *testing.T) {
	for _, url := range []string{
		"http://cursor.com/api/auth/login?redirect_uri=%2FloginDeepControl",
		"https://cursor.com.example.invalid/api/auth/login?redirect_uri=%2FloginDeepControl",
		"https://cursor.com/api/auth/login?redirect_uri=https%3A%2F%2Fexample.invalid",
		"https://cursor.com/api/auth/login?redirect_uri=%2F%2Fexample.invalid%2FloginDeepControl",
	} {
		if deviceApprovalURL(url) != "" {
			t.Errorf("accepted unexpected URL %s", url)
		}
	}
}

func TestSignInStatusDiagnosticKeepsCLIOutputPrivate(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "grok")
	t.Setenv("AGENT_GROK_BIN", binary)
	for _, tc := range []struct {
		name   string
		script string
		want   string
	}{
		{"process failure", "printf 'unauthorized fixture-account-detail' >&2\nexit 17", "exited with status 17"},
		{"malformed reply", "printf 'fixture-account-detail'", "returned invalid JSON"},
		{"incompatible field", `printf '%s' '{"userInfo":{"email":12345678}}'`, `status field "userInfo.email" has JSON type number, expected string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := readSignInStatus(t.TempDir())
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture-account-detail") || strings.Contains(err.Error(), "12345678") {
				t.Fatalf("expected a sanitized diagnostic containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestProbeSignInAcceptsStringAndNumericUserIDs(t *testing.T) {
	const accountID = "9007199254740993"
	binary := filepath.Join(t.TempDir(), "grok")
	t.Setenv("AGENT_GROK_BIN", binary)
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"string", `"` + accountID + `"`},
		{"number", accountID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s' '{\"isAuthenticated\":true,\"userInfo\":{\"userId\":" + tc.id + "}}'\n"
			if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			status, ok := probeSignIn(t.TempDir())
			if !ok || !status.Authenticated || string(status.UserInfo.UserID) != accountID {
				t.Fatalf("expected authenticated status and exact user ID, got %+v, ok=%v", status, ok)
			}
		})
	}
}
