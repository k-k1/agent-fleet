package codex

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func rolloutLine(ts time.Time, payload string) string {
	return `{"timestamp":"` + ts.UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"` + payload + `"}}` + "\n"
}

func TestTurnStartedSince(t *testing.T) {
	typed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		rollout      string // "" = no file
		remember     bool
		wantSeen, ok bool
	}{
		{name: "turn started after the keys", remember: true, wantSeen: true, ok: true,
			rollout: rolloutLine(typed.Add(-time.Minute), "task_complete") + rolloutLine(typed.Add(2*time.Second), "task_started")},
		{name: "only an earlier turn", remember: true, ok: true,
			rollout: rolloutLine(typed.Add(-time.Minute), "task_started")},
		{name: "rollout holds no turn yet", remember: true, ok: true,
			rollout: rolloutLine(typed.Add(time.Second), "token_count")},
		{name: "session id not known yet", rollout: rolloutLine(typed.Add(time.Second), "task_started")},
		{name: "rollout not written yet", remember: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			m := session.Meta{Name: "cx-" + t.Name(), Dir: home, Kind: session.KindCodex}
			id := "0199aaaa-0000-7000-8000-" + time.Now().Format("150405.000000")[7:]
			if tc.remember {
				RememberSid(session.UUID(m.Dir, m.Name), id)
			}
			if tc.rollout != "" {
				dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-20T10-00-00-"+id+".jsonl"), []byte(tc.rollout), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			seen, known := TurnStartedSince(m, typed)
			if seen != tc.wantSeen || known != tc.ok {
				t.Fatalf("seen=%v known=%v, want seen=%v known=%v", seen, known, tc.wantSeen, tc.ok)
			}
		})
	}
}
