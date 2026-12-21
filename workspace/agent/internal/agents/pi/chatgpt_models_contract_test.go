//go:build contract

package pi

import (
	"context"
	"encoding/json"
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
