package usagesvc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// A reset moves a codex session to another thread. What the ledger holds of the old one stays, what
// was not folded of it is folded, and nothing is counted twice, also by an Agent started after it.
func TestFoldCodexAcrossAResetCountsEachCallOnce(t *testing.T) {
	UseTempUsageDir(t)
	t.Setenv("HOME", t.TempDir())
	const before = "01a293bc-fb88-7a30-a415-90fbfa2b8201"
	const after = "01a293bc-fb88-7a30-a415-90fbfa2b8202"
	m := session.Meta{Name: "cxreset7632", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	slot := session.UUID(m.Dir, m.Name)
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exchange := func(minute, out int) string {
		at := fmt.Sprintf("2026-12-20T13:%02d:00.000Z", minute)
		return `{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]}}` + "\n" +
			`{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]}}` + "\n" +
			`{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"output_tokens":` + fmt.Sprint(out) + `}}}}` + "\n"
	}
	write := func(id, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-20T22-00-00-"+id+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fold := func() {
		t.Helper()
		usageFoldMu.Lock()
		defer usageFoldMu.Unlock()
		st := readUsageFoldState() // from disk, as after a restart
		_, dirty, err := foldSessionUsageLocked(m, &st, true)
		if err != nil {
			t.Fatal(err)
		}
		if dirty {
			if err := writeUsageFoldState(st); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := func(when string, rows, out int) {
		t.Helper()
		n, sum := 0, 0
		for _, r := range usagex.ReadRows() {
			if r.Ref == m.Name {
				n, sum = n+1, sum+r.Out
			}
		}
		if n != rows || sum != out {
			t.Fatalf("%s: %d rows, %d out, want %d and %d", when, n, sum, rows, out)
		}
	}
	codex.RememberSid(slot, before)
	write(before, exchange(1, 10))
	fold()
	want("before the reset", 1, 10)

	write(before, exchange(1, 10)+exchange(2, 20)) // not folded yet when the reset comes
	ledger := filepath.Join(paths.AgentStateDir(), "codex-conversations")
	if err := os.MkdirAll(ledger, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledger, slot+".json"), []byte(`[{"id":"`+before+`","at":"2026-12-20T13:03:00Z","span":9}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	codex.RememberSid(slot, after)
	fold()
	want("reset, nothing said yet", 2, 30)

	write(after, exchange(4, 40))
	fold()
	fold()
	want("after it", 3, 70)
}
