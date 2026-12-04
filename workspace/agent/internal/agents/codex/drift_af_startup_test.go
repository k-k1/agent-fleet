//go:build contract

package codex

import "testing"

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
		testAFName: map[string]any{"command": "/bin/false"},
		"user_srv": map[string]any{"command": "/bin/false"},
	}})
	watchAFStartup(dead, "driftdead01")
	slow := startDriftThread(t, cl, map[string]any{"mcp_servers": map[string]any{
		testAFName: map[string]any{"command": "/bin/sh", "args": []any{"-c", "exec sleep 30"}, "startup_timeout_sec": 1.0},
	}})
	watchAFStartup(slow, "driftslow01")

	g := waitAFFailures(t, got, 2)
	seen := map[string]afFailure{}
	for _, f := range g {
		if f.server != testAFName {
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
