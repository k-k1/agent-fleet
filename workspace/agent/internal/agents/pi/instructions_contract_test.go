//go:build contract

package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

func TestPiResponsesUseCurrentInstructionsAndExposedMemoryTools(t *testing.T) {
	bin := os.Getenv("AGENT_PI_BIN")
	if bin == "" {
		t.Skip("set AGENT_PI_BIN to run the installed Pi instructions contract")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("Python 3 is required for the stdio MCP fixture")
	}
	const fleet = "responses-fleet-guide-marker"
	const member = "responses-old-member-marker"
	const memory = "<!-- agent-fleet:memory-guide -->"
	instructionFixture(t, fleet)
	writePiInstructions(t, member)
	agentMemoryEnabled := mcpreg.AgentMemoryEnabled
	mcpreg.AgentMemoryEnabled = func() bool { return true }
	t.Cleanup(func() { mcpreg.AgentMemoryEnabled = agentMemoryEnabled })
	memoryMCP := filepath.Join(t.TempDir(), "memory-mcp-fixture")
	if err := os.WriteFile(memoryMCP, []byte(piMemoryMCPFixture), 0700); err != nil {
		t.Fatal(err)
	}

	requests := make(chan string, 4)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(body) {
			t.Error("invalid Responses fixture request")
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		select {
		case requests <- string(body):
		default:
			t.Error("unexpected extra Responses fixture request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_item.done\ndata: "+`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","id":"msg_fixture","status":"completed","content":[{"type":"output_text","text":"responses-fixture-answer","annotations":[]}]}}`+"\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","response":{"id":"resp_fixture","status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}}}`+"\n\n")
	}))
	t.Cleanup(provider.Close)

	workspace, sessions := t.TempDir(), t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := func(mcpBin, message string, resume *conversation) (conversation, string) {
		t.Helper()
		t.Setenv("AF_AGENT_INSTALLED_BIN", mcpBin)
		dir := t.TempDir()
		models := fmt.Sprintf(`{"providers":{"openai":{"baseUrl":%q,"api":"openai-responses","apiKey":"loopback-fixture","models":[{"id":"gpt-6-luna","name":"fixture","contextWindow":12000,"maxTokens":1024}]}}}`, provider.URL+"/v1")
		if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(models), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProjectTrust":"never","enableInstallTelemetry":false}`), 0600); err != nil {
			t.Fatal(err)
		}
		settled := make(chan struct{}, 1)
		child, err := startRuntime(ctx, runtimeConfig{
			Name: "pi-instructions-contract", Bin: bin, Dir: workspace, AgentDir: dir, SessionDir: sessions,
			Model: "openai/gpt-6-luna", Resume: resume, ManagedInstructions: true,
			ApproveTools: true, FleetMCP: true,
			Env: []string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + os.Getenv("HOME")},
		}, func(kind string, _ json.RawMessage) {
			if kind == "agent_settled" {
				settled <- struct{}{}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.stop() })
		if err := child.rpc.call(ctx, rpcCommand{Type: "prompt", Message: &message}, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-settled:
		case <-ctx.Done():
			t.Fatal("Pi did not settle the Responses turn")
		}
		var req string
		select {
		case req = <-requests:
		default:
			t.Fatal("Pi did not make a Responses request")
		}
		if err := child.stop(); err != nil {
			t.Fatal(err)
		}
		return child.conversation, req
	}

	first, req := run(memoryMCP, "responses-first-turn", nil)
	for _, marker := range []string{fleet, member, memory, "mcp__af__memory_index"} {
		if strings.Count(req, marker) != 1 {
			t.Fatalf("first Responses request did not include exactly one %q", marker)
		}
	}
	jsonl, err := os.ReadFile(filepath.Join(sessions, first.File))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jsonl), member) || strings.Contains(string(jsonl), "agent-fleet:memory-guide") {
		t.Fatal("launch instructions were written to the native session")
	}
	writePiInstructions(t, "")
	_, req = run("/bin/false", "responses-resumed-turn", &first)
	if strings.Count(req, fleet) != 1 || !strings.Contains(req, "responses-fixture-answer") {
		t.Fatal("resumed Responses request lost the guide or the previous answer")
	}
	for _, marker := range []string{member, memory, "mcp__af__memory_index"} {
		if strings.Contains(req, marker) {
			t.Fatalf("resumed Responses request retained %q", marker)
		}
	}
}

const piMemoryMCPFixture = `#!/usr/bin/python3
import json
import sys

for line in sys.stdin:
    request = json.loads(line)
    method = request.get("method")
    if method == "initialize":
        result = {"protocolVersion": request["params"]["protocolVersion"],
                  "capabilities": {"tools": {}}, "serverInfo": {"name": "memory-fixture", "version": "1"}}
    elif method == "tools/list":
        result = {"tools": [{"name": "memory_index", "description": "Fixture memory index",
                             "inputSchema": {"type": "object", "properties": {}}}]}
    elif "id" not in request:
        continue
    else:
        result = {}
    print(json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}), flush=True)
`
