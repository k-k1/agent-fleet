package enginedial

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
)

// HealthPath is where this engine says whether it is up. "/health" is the default every
// table written before the image role relied on; the comfy role declares /system_stats.
func HealthPath(d engine.Def) string {
	if p := strings.TrimSpace(d.Health); p != "" {
		return p
	}
	return "/health"
}

// HealthURL is that path against the engine's own base. Built in one place because the
// refusal an externally managed engine answers with names it (ADR 0076 decision 4), and a
// message pointing at a URL nothing actually dialled would send the operator to the wrong box.
func HealthURL(d engine.Def) string {
	return strings.TrimRight(d.URL, "/") + HealthPath(d)
}

// UnreachableMsg is what an externally managed row's own URL means when it does
// not answer: nothing here started it and nothing here will (ADR 0076 decision 4). Shared with
// the discovery probe (ADR 0082 decision 7, discover.go) so the two ways an operator
// learns "that PC is off" say exactly the same sentence.
func UnreachableMsg(d engine.Def) string {
	return fmt.Sprintf("%s is not answering; this engine is externally managed and nothing here can start it",
		HealthURL(d))
}

// Healthy asks the engine's health endpoint. A short timeout on purpose: while the
// service is at desired 0 the Cloud Map name does not resolve at all, and that lookup
// failing fast is the normal case, not an error worth logging.
func Healthy(ctx context.Context, t Target) bool {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, HealthURL(t.Def), nil)
	if err != nil {
		return false
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	resp, err := Do(t, req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	// llama-server answers 503 with {"status":"loading model"} while the weights go into
	// VRAM — the 267 seconds that dominate a cold start. That is precisely NOT ready, and
	// treating any answer as ready would send the first request into it.
	return resp.StatusCode == http.StatusOK
}

// LoadedModels asks the router which models have weights in memory right now.
//
// ⚠️ This is the one question the CP does put to an engine, and it is legitimate under ADR 0053
// because it is not a DECLARATION: what may be loaded is the catalogue's answer, given while the
// box is asleep; what IS loaded is a fact only the running process holds. Nothing here decides
// what may be offered.
//
// "Loaded" is the only value that counts as warm. `sleeping` (the router's idle unload) and
// `loading` both mean the next request pays for weights again, which is exactly what warm is
// supposed to promise it will not.
func LoadedModels(ctx context.Context, t Target) []string {
	path := strings.TrimSpace(t.Def.WarmPath)
	if path == "" {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, strings.TrimRight(t.Def.URL, "/")+path, nil)
	if err != nil {
		return nil
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	resp, err := Do(t, req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var doc struct {
		Data []struct {
			ID     string `json:"id"`
			Status struct {
				Value string `json:"value"`
			} `json:"status"`
		} `json:"data"`
	}
	// Capped: the router lists every model it knows with its full argument list and metadata,
	// and this runs on a 30-second timer.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil
	}
	var out []string
	for _, m := range doc.Data {
		if strings.EqualFold(m.Status.Value, "loaded") {
			out = append(out, m.ID)
		}
	}
	return out
}
