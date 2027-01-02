package usagesvc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// A /clear changes the log claude writes. What the one left had not been folded yet is counted, and
// nothing twice, also by a pass that only has the saved watermark to go on.
func TestClaudeResetCountsEachCallOnce(t *testing.T) {
	UseTempUsageDir(t)
	home := t.TempDir()
	cfg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	m := session.Meta{Name: "cleared1", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(m)
	t.Setenv("AF_SESSION_NAME", m.Name)
	slot := session.UUID(m.Dir, m.Name)
	const next = "44444444-0000-4000-8000-00000000000b"
	dir := filepath.Join(cfg, "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	logs := map[string]*strings.Builder{}
	exchange := func(id, req, ts string) {
		t.Helper()
		b := logs[id]
		if b == nil {
			b = &strings.Builder{}
			logs[id] = b
		}
		b.WriteString(`{"type":"user","uuid":"u` + req + `","timestamp":"` + ts + `","message":{"role":"user","content":"q"}}` + "\n")
		b.WriteString(`{"type":"assistant","uuid":"a` + req + `","requestId":"` + req + `","timestamp":"` + ts +
			`","message":{"role":"assistant","model":"claude-opus-5","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":7}}}` + "\n")
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	counted := func() (out int) {
		t.Helper()
		if _, err := commitSessionUsageFold(m, true); err != nil {
			t.Fatal(err)
		}
		seen := usageDedupIndex{}
		for _, r := range usagex.ReadRows() {
			at, _ := time.Parse(time.RFC3339Nano, r.TS)
			if seen.accept(r, at) {
				out += r.Out
			}
		}
		return out
	}

	exchange(slot, "r1", "2027-01-01T00:00:00Z")
	if got := counted(); got != 7 {
		t.Fatalf("before the reset: %d output tokens, want 7", got)
	}
	exchange(slot, "r2", "2027-01-01T00:01:00Z") // not folded when /clear arrives
	exchange(next, "r3", "2027-01-01T00:02:00Z")
	claude.NormalizeHookStartSID(next, "clear")
	if got := counted(); got != 21 {
		t.Fatalf("after the reset: %d, want 21", got)
	}
	if got := counted(); got != 21 {
		t.Fatalf("a second pass: %d, want 21", got)
	}
	exchange(next, "r4", "2027-01-01T00:03:00Z")
	if got := counted(); got != 28 {
		t.Fatalf("after one more call: %d, want 28", got)
	}
}
