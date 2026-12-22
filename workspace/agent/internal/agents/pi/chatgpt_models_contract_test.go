//go:build contract

package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

func TestPiChatGPTCatalogUsesTheRegisteredOAuthCredential(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to exercise the installed Pi catalog contract")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(chatGPTPreviewEnv, "1")
	t.Setenv("OPENAI_API_KEY", "ambient-ignored")
	const access = "fixture-plan-access"
	root := loginRoot()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	credential := fmt.Sprintf(`{"openai":{"type":"oauth","clientId":"catalog-registration","access":%q,"refresh":"fixture-refresh","expires":%d,"scopes":["chatgpt.tokens.use.direct"]}}`, access, time.Now().Add(time.Hour).UnixMilli())
	if err := os.WriteFile(filepath.Join(stage, "auth.json"), []byte(credential), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishPiLogin(t.Context(), stage, os.Rename); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	login, refusal := checkChatGPTRoute(ctx, agents.RouteSelection{Route: routes.RouteChatGPTSubscription}, "")
	if refusal != nil {
		t.Fatal(refusal)
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+access {
			http.Error(w, "no fixture account entitlement", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []chatGPTModelEntry{
			{Slug: "fixture-unsupported", Visibility: "list"},
			{Slug: strings.TrimPrefix(modelfallback.PiOpenAIPreview, "openai/"), DisplayName: "Account model", Visibility: "list"},
		}})
	}))
	t.Cleanup(service.Close)
	models, err := loadChatGPTModelChoices(ctx, login, bin, service.URL+"/v1/models", service.Client())
	if err != nil || len(models) != 1 || models[0].ID != modelfallback.PiOpenAIPreview || models[0].Label != "Account model" {
		t.Fatalf("catalog = %+v, %v", models, err)
	}
}

func TestPiChatGPTCatalogAdmitsNativeRefreshAndKeepsItsSave(t *testing.T) {
	t.Run("rotated credential", func(t *testing.T) {
		testPiCatalogNativeRefresh(t, `Response.json({ access_token: "fixture-new-access", refresh_token: "fixture-new-refresh",
    expires_in: 3600, scope: "chatgpt.tokens.use.direct" })`, nil)
	})
	t.Run("invalid grant", func(t *testing.T) {
		testPiCatalogNativeRefresh(t, `Response.json({ error: "invalid_grant" }, { status: 400 })`, errChatGPTCatalogUnauthorized)
	})
}

func testPiCatalogNativeRefresh(t *testing.T, response string, wantErr error) {
	t.Helper()
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to exercise the installed Pi catalog contract")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(chatGPTPreviewEnv, "1")
	if err := os.MkdirAll(loginRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	credential := `{"openai":{"type":"oauth","clientId":"catalog-registration","access":"fixture-expired","refresh":"fixture-refresh","expires":1,"scopes":["chatgpt.tokens.use.direct"]}}`
	if err := os.WriteFile(filepath.Join(stage, "auth.json"), []byte(credential), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishPiLogin(t.Context(), stage, os.Rename); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	login, refusal := checkChatGPTRoute(ctx, agents.RouteSelection{Route: routes.RouteChatGPTSubscription}, "")
	if refusal != nil {
		t.Fatal(refusal)
	}
	dir := t.TempDir()
	authDir, cleanup, err := privatePiAgentDir(dir, login.authFile)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for name, contents := range map[string]string{
		"fixture-pi-path": bin,
		"mock-oauth.mjs": fmt.Sprintf(`
globalThis.fetch = async (url, options) => {
  if (url !== "https://auth.openai.com/api/accounts/oauth/token" || options.body.get("grant_type") !== "refresh_token") {
    throw new Error("Unexpected fixture request");
  }
  return %s;
};
`, response),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(dir, "pi-fixture")
	if err := os.WriteFile(wrapper, []byte(`#!/bin/sh
export NODE_OPTIONS="--import=./mock-oauth.mjs $NODE_OPTIONS"
exec "$(cat fixture-pi-path)" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	access, err := resolveChatGPTAccess(ctx, login, wrapper, dir, authDir)
	if wantErr != nil {
		if access != "" || !errors.Is(err, wantErr) {
			t.Fatalf("Pi did not report the refresh rejection: %v", err)
		}
		return
	}
	if err != nil || access != "fixture-new-access" {
		t.Fatalf("Pi did not complete the admitted refresh: %v", err)
	}
	stored, err := os.ReadFile(login.authFile)
	if err != nil || !strings.Contains(string(stored), "fixture-new-refresh") {
		t.Fatalf("Pi did not save the rotated credential: %v", err)
	}
}
