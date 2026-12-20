package usagesvc

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// A codex subagent is folded into the ledger as its own agent. A compaction inside one task splits
// the child's turns in two rows that carry the same task id; the second must be added to the
// first, not read as the first one growing.
func TestFoldCodexSubagentAcrossACompactionInOneTask(t *testing.T) {
	UseTempUsageDir(t)
	t.Setenv("HOME", t.TempDir())
	const parent = "01a293bc-fb88-7a30-a415-90fbfa2b8200"
	const child = "01a293be-8bb4-7df2-b3bf-83d094fbadd7"
	m := session.Meta{Name: "cxsub6472", Dir: t.TempDir(), Kind: session.KindCodex, Model: "gpt-6.2-sol", CreatedAt: "2026-12-20T13:56:00Z"}
	codex.RememberSid(session.UUID(m.Dir, m.Name), parent)
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(stamp, id, body string, appendTo bool) {
		t.Helper()
		flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendTo {
			flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(filepath.Join(dir, "rollout-"+stamp+"-"+id+".jsonl"), flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(body); err != nil {
			t.Fatal(err)
		}
	}
	task := `{"timestamp":"2026-12-20T13:57:49.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"c1"}}` + "\n"
	say := func(at, text string) string {
		return `{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}` + "\n"
	}
	tok := func(at string, in, out int) string {
		return `{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":` +
			strconv.Itoa(in) + `,"output_tokens":` + strconv.Itoa(out) + `}}}}` + "\n"
	}
	write("2026-12-20T22-56-05", parent, `{"type":"session_meta","payload":{"id":"`+parent+`","source":"vscode"}}
{"type":"response_item","payload":{"type":"function_call","name":"spawn_agent","call_id":"c1","arguments":"{\"task_name\":\"x\",\"message\":\"go\"}"}}
`+say("2026-12-20T13:56:10.000Z", "spawned")+tok("2026-12-20T13:56:11.000Z", 1000, 20), false)
	childHead := `{"type":"session_meta","payload":{"id":"` + child + `","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `","depth":1}}},"subagent_history_start_ordinal":3}}` + "\n" +
		say("2026-12-20T13:57:48.000Z", "copied") + tok("2026-12-20T13:57:48.100Z", 5000, 500)
	write("2026-12-20T22-57-48", child, childHead+task+
		say("2026-12-20T13:57:50.000Z", "before")+tok("2026-12-20T13:57:51.000Z", 100, 40)+
		`{"timestamp":"2026-12-20T13:57:52.000Z","type":"compacted","payload":{"message":"summary"}}`+"\n"+
		say("2026-12-20T13:57:53.000Z", "after")+tok("2026-12-20T13:57:54.000Z", 120, 60), false)

	fold := func() int {
		t.Helper()
		usageFoldMu.Lock()
		defer usageFoldMu.Unlock()
		st := readUsageFoldState()
		n, dirty, err := foldSessionUsageLocked(m, &st, true)
		if err != nil {
			t.Fatal(err)
		}
		if dirty {
			if err := writeUsageFoldState(st); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	sidechain := func() (out, in int) {
		for _, r := range usagex.ReadRows() {
			if r.Ref == m.Name && r.Sidechain {
				out += r.Out
				in += r.In
			}
		}
		return
	}
	fold()
	if out, in := sidechain(); out != 100 || in != 220 {
		t.Fatalf("child in the ledger: out=%d in=%d, want 100 and 220 (both halves of the task, none of the copied history)", out, in)
	}
	if n := fold(); n != 0 {
		t.Fatalf("re-fold wrote %d rows", n)
	}
	// The child grows after the compaction: only the new call is added.
	write("2026-12-20T22-57-48", child, say("2026-12-20T13:58:00.000Z", "more")+tok("2026-12-20T13:58:01.000Z", 130, 25), true)
	fold()
	if out, in := sidechain(); out != 125 || in != 230 {
		t.Fatalf("child after growth: out=%d in=%d, want 125 and 230 (a row holds the latest input of its calls)", out, in)
	}
	if n := fold(); n != 0 {
		t.Fatalf("second re-fold wrote %d rows", n)
	}
	if got := sessionx.AggregateUsage(sessionx.UsageTurns(m)).Cumulative; got.OutTok != 20 {
		t.Fatalf("the parent's own figure moved: %+v", got)
	}
}
