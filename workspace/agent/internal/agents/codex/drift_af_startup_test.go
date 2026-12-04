//go:build contract

package codex

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestDriftCodexAFStartupFailureIsReported pins what the af-missing notice (#5803) stands on: the
// real app-server tells the connection that started a thread when one of its MCP servers fails to
// start, by thread id and server name, and the driver turns that into AFServerFailed. If codex
// renames the notification or drops a field, a managed session loses af's tools silently again.
//
// Both ways a stdio server fails are covered — it exits at once, or it misses its
// startup_timeout_sec — and a user's server failing beside it must not be taken for af's.
// Credential-free: no turn is started, so no model is called.
func TestDriftCodexAFStartupFailureIsReported(t *testing.T) {
	got := captureAFFailures(t)
	cl := startDriftAppServer(t)

	dead := startDriftThread(t, cl, map[string]any{"mcp_servers": map[string]any{
		testAFName(): map[string]any{"command": "/bin/false"},
		"user_srv":   map[string]any{"command": "/bin/false"},
	}})
	watchAFStartup(dead, "driftdead01")
	slow := startDriftThread(t, cl, map[string]any{"mcp_servers": map[string]any{
		testAFName(): map[string]any{"command": "/bin/sh", "args": []any{"-c", "exec sleep 30"}, "startup_timeout_sec": 1.0},
	}})
	watchAFStartup(slow, "driftslow01")

	g := waitAFFailures(t, got, 2)
	seen := map[string]afFailure{}
	for _, f := range g {
		if f.server != testAFName() {
			t.Fatalf("reported %+v: a user's server failing was taken for af's", f)
		}
		seen[f.session] = f
	}
	for _, s := range []string{"driftdead01", "driftslow01"} {
		if seen[s].reason == "" {
			t.Fatalf("no failure reported for %s (got %+v): codex no longer sends "+
				"mcpServer/startupStatus/updated {threadId, name, status: failed} for a thread", s, g)
		}
	}
	t.Logf("codex reasons: exit = %q; timeout = %q", seen["driftdead01"].reason, seen["driftslow01"].reason)
}

// TestDriftCodexConnectsToAFsOwnServer is #5803's root cause pinned: the real codex app-server
// must reach af's own stdio server (this tree's `workspace-agent mcp-stdio --self-report`, the
// way every session launches it) and list its tools. codex 0.173 opens a stdio server with
// server/discover and fails the whole server when the answer is not a DiscoverResult it can
// read, so a change to that answer on either side shows here as af failing on every thread.
// Credential-free: no turn is started.
func TestDriftCodexConnectsToAFsOwnServer(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "workspace-agent")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/k-k1/agent-fleet/workspace/agent").CombinedOutput(); err != nil {
		t.Fatalf("build workspace-agent: %v\n%s", err, out)
	}
	cl := startDriftAppServer(t)
	tid := startDriftThread(t, cl, map[string]any{"mcp_servers": map[string]any{
		testAFName(): map[string]any{"command": bin, "args": []any{"mcp-stdio", "--self-report"}, "startup_timeout_sec": 30.0},
	}})

	type serverStatus struct {
		Name          string         `json:"name"`
		RuntimeStatus string         `json:"runtimeStatus"`
		ToolsError    any            `json:"toolsError"`
		Tools         map[string]any `json:"tools"`
	}
	var last serverStatus
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		res, err := cl.call("mcpServerStatus/list", map[string]any{"threadId": tid, "detail": "toolsAndAuthOnly"}, 30*time.Second)
		if err != nil {
			t.Fatalf("mcpServerStatus/list: %v", err)
		}
		var v struct {
			Data []serverStatus `json:"data"`
		}
		if err := json.Unmarshal(res, &v); err != nil {
			t.Fatalf("mcpServerStatus/list answer: %v: %s", err, res)
		}
		for _, d := range v.Data {
			if d.Name == testAFName() {
				last = d
			}
		}
		if last.RuntimeStatus != "" && last.RuntimeStatus != "starting" {
			break
		}
	}
	if last.RuntimeStatus != "connected" {
		t.Fatalf("af's own server on a codex thread: status %q, error %v; every codex session would run "+
			"without af's tools (#5803)", last.RuntimeStatus, last.ToolsError)
	}
	var sawReport bool
	for name := range last.Tools {
		if name == "af_report" {
			sawReport = true
		}
	}
	if !sawReport {
		t.Fatalf("connected, but af_report is not among codex's tools: %v", last.Tools)
	}
}
