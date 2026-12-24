//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPiRoutesRejectLaunchWithoutCredentialsByDefault(t *testing.T) {
	const user = "e2e-pi-credentials"
	const metaDir = "/home/dev/pi-e2e-sessions"
	const workspace = "af-ws-" + user
	base := startFleet(t, user, "WS_ENV=AF_SESSIONS_DIR="+metaDir)
	if output, err := exec.CommandContext(t.Context(), "docker", "exec", workspace, "mkdir", "-p", metaDir).CombinedOutput(); err != nil {
		t.Fatalf("prepare the session metadata directory: %v: %s", err, output)
	}
	code, body := tryGet(base + "/api/agents/kinds")
	type kindEntry struct {
		Kind   string
		Routes []string
	}
	var catalog struct{ Kinds []kindEntry }
	if err := json.Unmarshal([]byte(body), &catalog); code != http.StatusOK || err != nil {
		t.Fatalf("read the live agent catalog: status %d, decode error %v", code, err)
	}
	index := slices.IndexFunc(catalog.Kinds, func(entry kindEntry) bool { return entry.Kind == "pi" })
	want := []string{"chatgpt-subscription", "gemini-api", "openai-api"}
	if index < 0 || !slices.Equal(catalog.Kinds[index].Routes, want) {
		t.Fatalf("expected all Pi routes in the live catalog: %v", catalog.Kinds)
	}
	for _, tc := range []struct {
		route, model, setupMessage string
		staticCatalog              bool
	}{
		{"gemini-api", "google/gemini-4-hydrogen", "Add the selected provider's API key", true},
		{"openai-api", "openai/gpt-6-luna", "Add the selected provider's API key", true},
		{"chatgpt-subscription", "openai/gpt-6-luna", "Sign in to Pi ChatGPT in Settings", false},
	} {
		t.Run(tc.route, func(t *testing.T) {
			catalog := getJSON(t, base+"/api/agents/pi/models?route="+tc.route)
			models, ok := catalog["models"].([]any)
			if !ok || catalog["route"] != tc.route {
				t.Fatalf("expected a catalog scoped to %s: %v", tc.route, catalog)
			}
			// API models are static even without a key. The subscription
			// catalog needs an actual registration and offers no fallback.
			if tc.staticCatalog {
				if len(models) != 1 {
					t.Fatalf("expected one static model for %s: %v", tc.route, catalog)
				}
				choice, _ := models[0].(map[string]any)
				if choice["id"] != tc.model {
					t.Fatalf("catalog model = %v, want %s", choice["id"], tc.model)
				}
			} else if len(models) != 0 || catalog["connection"] != nil {
				t.Fatalf("the signed-out subscription returned a model or binding: %v", catalog)
			}

			refusal := postJSON(t, base+"/api/sessions", map[string]any{
				"kind": "pi", "driver": "managed", "model": tc.model,
				"route": map[string]any{"route": tc.route},
			}, http.StatusConflict)
			detail, _ := refusal["error"].(map[string]any)
			message, _ := detail["message"].(string)
			if code, _ := apiErr(refusal); code != "route_connection_unavailable" || !strings.Contains(message, tc.setupMessage) {
				t.Fatalf("expected the credential setup refusal for %s, got %v", tc.route, refusal)
			}
			list := getJSON(t, base+"/api/sessions")
			if sessions, ok := list["sessions"].([]any); !ok || len(sessions) != 0 {
				t.Fatalf("refused Pi launch left a session: %v", list)
			}
			// Read the isolated Agent's metadata directly so the check also
			// sees archived sessions and cannot pass against the CP mirror.
			output, err := exec.CommandContext(t.Context(), "docker", "exec", workspace,
				"find", metaDir, "-maxdepth", "1", "-name", "*.json", "-print").CombinedOutput()
			if err != nil || len(output) != 0 {
				t.Fatalf("expected an empty session metadata directory: %v: %s", err, output)
			}
		})
	}
	if t.Failed() {
		return
	}

	seriesURL := base + "/api/usage/series?include=session"
	forced := getJSON(t, seriesURL+"&fold=force")
	if forced["folding"] != true {
		t.Fatalf("expected usage folding to start: %v", forced)
	}
	waitFor(t, 10*time.Second, "no session usage after the refused Pi launch", func() (bool, string) {
		code, body := tryGet(seriesURL)
		type usageTotals struct{ Calls, Spend, In, Out int }
		var series struct {
			Folding bool
			Totals  *usageTotals
		}
		if code != http.StatusOK || json.Unmarshal([]byte(body), &series) != nil || series.Totals == nil {
			return false, string(truncate([]byte(body)))
		}
		return !series.Folding && *series.Totals == (usageTotals{}), string(truncate([]byte(body)))
	})
}
