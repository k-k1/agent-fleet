//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPiGeminiPreviewRejectsLaunchWithoutKey(t *testing.T) {
	const route = "gemini-api"
	const model = "google/gemini-4-hydrogen"
	base := startFleet(t, "e2e-pi-gemini", "WS_ENV=AF_PI_GEMINI_PREVIEW=1")

	// The API route has a static catalog. Finding its model proves the
	// preview reached the Agent before we exercise credential refusal.
	catalog := getJSON(t, base+"/api/agents/pi/models?route="+route)
	models, _ := catalog["models"].([]any)
	if catalog["route"] != route || len(models) != 1 {
		t.Fatalf("expected the enabled Pi Gemini catalog: %v", catalog)
	}
	choice, _ := models[0].(map[string]any)
	if choice["id"] != model {
		t.Fatalf("Pi Gemini catalog model = %v, want %s", choice["id"], model)
	}

	refusal := postJSON(t, base+"/api/sessions", map[string]any{
		"kind": "pi", "driver": "managed", "model": model,
		"route": map[string]any{"route": route},
	}, http.StatusConflict)
	detail, _ := refusal["error"].(map[string]any)
	message, _ := detail["message"].(string)
	if code, _ := apiErr(refusal); code != "route_connection_unavailable" || !strings.Contains(message, "Add the selected provider's API key") {
		t.Fatalf("expected the Gemini key setup refusal, got %v", refusal)
	}
	list := getJSON(t, base+"/api/sessions")
	if sessions, ok := list["sessions"].([]any); !ok || len(sessions) != 0 {
		t.Fatalf("refused Pi launch left a session: %v", list)
	}

	seriesURL := base + "/api/usage/series?include=session"
	getJSON(t, seriesURL+"&fold=force")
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
