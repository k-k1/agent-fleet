//go:build contract

package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPiFleetMCPReportsFromEachSessionInSharedWorktree(t *testing.T) {
	piBin, agentBin := os.Getenv("AGENT_PI_BIN"), os.Getenv("AGENT_PI_MCP_TEST_BIN")
	if piBin == "" || agentBin == "" {
		t.Skip("set AGENT_PI_BIN and AGENT_PI_MCP_TEST_BIN to exercise both installed binaries")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_AGENT_INSTALLED_BIN", agentBin)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const token = "loopback-agent-fixture"
	reports := make(chan string, 4)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/report" {
			var report struct{ Name string }
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token ||
				json.NewDecoder(r.Body).Decode(&report) != nil || report.Name == "" {
				http.Error(w, "invalid fixture report", http.StatusBadRequest)
				return
			}
			reports <- report.Name
			fmt.Fprint(w, "{}")
			return
		}
		servePiMCPFixture(w, r)
	}))
	t.Cleanup(fixture.Close)
	models := fmt.Sprintf(`{"providers":{"fixture":{"baseUrl":%q,"api":"openai-completions","apiKey":"loopback-model-fixture","models":[{"id":"echo","name":"fixture","contextWindow":12000,"maxTokens":1024}]}}}`, fixture.URL+"/v1")
	worktree := t.TempDir()
	children := make(map[string]*piRuntime, 2)
	for _, name := range []string{"pi-fixture-first", "pi-fixture-second"} {
		agentDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultProjectTrust":"never","enableInstallTelemetry":false}`), 0600); err != nil {
			t.Fatal(err)
		}
		child, err := startRuntime(ctx, runtimeConfig{
			Name: name, Bin: piBin, Dir: worktree, AgentDir: agentDir, SessionDir: t.TempDir(),
			Model: "fixture/echo", ApproveTools: true, FleetMCP: true,
			Env: []string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + home,
				"AGENT_ADDR=" + fixture.Listener.Addr().String(), "AGENT_TOKEN=" + token,
				"AF_SESSION_NAME=stale-parent", "AF_WORK_DIR=/unused-parent"},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.stop() })
		children[name] = child
		config, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
		if err != nil || strings.Contains(string(config), token) {
			t.Fatal("the private MCP config is unreadable or includes a token")
		}
	}
	for _, child := range children {
		message := "Run the fixture's completion tool"
		if err := child.rpc.call(ctx, rpcCommand{Type: "prompt", Message: &message}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for name, child := range children {
		select {
		case approval := <-child.ui:
			inter := approval.approval()
			if inter == nil || !strings.HasSuffix(inter.Approval.Tool, "af_report") {
				t.Fatal("the real MCP call did not require approval")
			}
			select {
			case unexpected := <-reports:
				t.Fatalf("MCP request ran before approval: %q", unexpected)
			default:
			}
			if err := child.rpc.sendUIResponse(ctx, extensionUIResponse{
				Type: "extension_ui_response", ID: approval.ID, Confirmed: true,
			}, nil); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("Pi did not find the Agent Fleet completion tool")
		}
		select {
		case reported := <-reports:
			if reported != name {
				t.Fatalf("session %q reported on behalf of %q", name, reported)
			}
		case <-ctx.Done():
			t.Fatal("Agent Fleet's real stdio server did not reach the fixture endpoint")
		}
	}
}

func servePiMCPFixture(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct{ Role string }
		Tools    []struct{ Function struct{ Name string } }
	}
	if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) == 0 {
		http.Error(w, "invalid fixture request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if body.Messages[len(body.Messages)-1].Role == "tool" {
		fmt.Fprint(w, "data: {\"id\":\"done\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fixture done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		return
	}
	for _, tool := range body.Tools {
		if !strings.HasSuffix(tool.Function.Name, "af_report") {
			continue
		}
		fmt.Fprintf(w, "data: {\"id\":\"mcp\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"fixture-report\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n", tool.Function.Name)
		fmt.Fprint(w, "data: {\"id\":\"mcp\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
		return
	}
	http.Error(w, "missing fixture MCP tool", http.StatusBadRequest)
}
