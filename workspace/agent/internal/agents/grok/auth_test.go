package grok

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeviceFlowStagesOnlyTheVerifiedLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	binary := filepath.Join(t.TempDir(), "grok")
	script := `#!/bin/sh
set -eu
case "$2" in
  login)
    test "$NO_OPEN_BROWSER" = 1
    test "$GROK_HOME" = "$HOME/.grok"
    test -z "${AF_GROK_ROUTE:-}"
    mkdir -p "$GROK_HOME"
    printf 'fixture-account' > "$GROK_HOME/auth.json"
    printf 'installer config' > "$GROK_HOME/config.toml"
    printf '%s\n' 'https://cursor.com/api/auth/login?redirect_uri=%2FloginDeepControl%3Fsurface%3Dgrok-build' >&2
    ;;
  whoami)
    test ! -e "$GROK_HOME/config.toml"
    test "$(cat "$GROK_HOME/auth.json")" = fixture-account
    printf '%s\n' '{"isAuthenticated":true,"userInfo":{"userId":"fixture-account"}}'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_GROK_BIN", binary)
	t.Setenv(routeEnv, "terminal-marker")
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
