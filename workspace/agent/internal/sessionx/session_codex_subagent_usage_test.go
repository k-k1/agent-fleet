package sessionx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A codex subagent spends in a rollout of its own and the parent's total never includes it, so
// the session's usage (and with it the per-session budget) has to add it from there.
func TestCodexSubagentUsageIsCounted(t *testing.T) {
	isolateAgentState(t)
	const parent = "01a293bc-fb88-7a30-a415-90fbfa2b8200"
	const child = "01a293be-8bb4-7df2-b3bf-83d094fbadd7"
	m := session.Meta{Name: "cx-sub", Kind: session.KindCodex, Driver: session.DriverManaged, Dir: t.TempDir(), Title: "Sub"}
	codex.RememberSid(session.UUID(m.Dir, m.Name), parent)
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(stamp, id, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "rollout-"+stamp+"-"+id+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("2026-12-20T22-56-05", parent, `{"type":"session_meta","payload":{"id":"`+parent+`","source":"vscode"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"response_item","payload":{"type":"function_call","name":"spawn_agent","call_id":"c1","arguments":"{\"task_name\":\"x\",\"message\":\"go\"}"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"spawned"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1000,"output_tokens":20}}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}
`)
	write("2026-12-20T22-57-48", child, `{"type":"session_meta","payload":{"id":"`+child+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"`+parent+`","depth":1}}},"subagent_history_start_ordinal":3}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"copied from the parent"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":9000,"output_tokens":900}}}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"c1"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"summary"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":3000,"output_tokens":400}}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"c1"}}
`)

	srcs := SubagentUsageSources(m)
	if len(srcs) != 1 || srcs[0].ID != child {
		t.Fatalf("SubagentUsageSources = %+v, want the one child %s", srcs, child)
	}
	turns, err := srcs[0].Turns()
	if err != nil {
		t.Fatal(err)
	}
	if got := AggregateUsage(turns).Cumulative; got.Turns != 1 || got.OutTok != 400 {
		t.Fatalf("child usage = %+v, want its own 1 turn / 400 out, not the copied history", got)
	}

	t.Cleanup(func() {
		subagentUsageFolds.mu.Lock()
		delete(subagentUsageFolds.m, m.Name)
		subagentUsageFolds.mu.Unlock()
	})
	var u sessionUsage
	addSubagentUsage(&u, m)
	if u.Subagents == nil || u.Subagents.OutTok != 400 {
		t.Fatalf("session usage Subagents = %+v, want the child's 400 out tokens", u.Subagents)
	}
}
