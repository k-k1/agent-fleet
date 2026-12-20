//go:build contract

package grok

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestGrokNativeMCPContract(t *testing.T) {
	if os.Getenv("AGENT_GROK_BIN") == "" {
		t.Skip("set AGENT_GROK_BIN to run the Grok MCP contract")
	}
	isolateGrokHome(t)
	// The registry itself stays isolated even if the invoking Workspace uses an encrypted store.
	t.Setenv("AF_SECRET_KEY", "")
	const fixtureHeader = "Bearer mcp-contract-fixture"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != fixtureHeader {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result string
		switch msg.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}`
		case "tools/list":
			result = `{"tools":[{"name":"fixture_echo","description":"Echo a fixture","inputSchema":{"type":"object"}}]}`
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, msg.ID, result)
	}))
	t.Cleanup(upstream.Close)

	_, err := mcpreg.Create(mcpreg.ServerDef{
		Name: "fixture", Transport: mcpreg.TransportHTTP, URL: upstream.URL,
		Headers: map[string]string{"Authorization": fixtureHeader},
		Enabled: true, Targets: mcpreg.Targets{Session: true}, Kinds: []string{session.KindGrok},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := mcpreg.Materialize(session.KindGrok); res.Err != "" {
		t.Fatal(res.Err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin(), disableAutoUpdate, "mcp", "list-tools", "fixture")
	cmd.Dir = t.TempDir()
	cmd.Env = append(cliEnv(Home()), grokMCPEnv()...)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "fixture_echo") {
		t.Fatalf("Grok did not enumerate authenticated native MCP tools: %v\n%s", err, out)
	}
}
