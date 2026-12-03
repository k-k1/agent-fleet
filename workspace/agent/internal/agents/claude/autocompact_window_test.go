package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestCompactAtFrom(t *testing.T) {
	cases := []struct {
		name string
		m    map[string]any
		env  string
		want int
	}{
		{"absent is auto", nil, "", autoCompactAutoWindow},
		{"auto", map[string]any{autoCompactWindowKey: "auto"}, "", autoCompactAutoWindow},
		{"count", map[string]any{autoCompactWindowKey: float64(1_000_000)}, "", 1_000_000},
		{"settings env wins over the key", map[string]any{autoCompactWindowKey: float64(1_000_000), "env": map[string]any{autoCompactWindowEnv: "600000"}}, "", 600_000},
		{"process env wins over both", map[string]any{"env": map[string]any{autoCompactWindowEnv: "600000"}}, "700000", 700_000},
		{"garbage env is ignored", map[string]any{autoCompactWindowKey: float64(1_000_000)}, "auto", 1_000_000},
	}
	for _, c := range cases {
		if got := compactAtFrom(c.m, c.env); got != c.want {
			t.Errorf("%s: compactAtFrom = %d, want %d", c.name, got, c.want)
		}
	}
}

// TestGaugeWindowFollowsSetting drives the real settings file: the lowered window shows 400K and
// widens past it, the switch's off state shows 1M, and a rewrite of the file is picked up.
func TestGaugeWindowFollowsSetting(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv(autoCompactWindowEnv, "")
	const model = "claude-opus-5-5"

	if w, ok := GaugeWindow(model, 100_000); !ok || w != 400_000 {
		t.Fatalf("no settings: GaugeWindow = %d, %v; want 400000", w, ok)
	}
	if w, _ := GaugeWindow(model, 450_000); w != 1_000_000 {
		t.Fatalf("past the point: GaugeWindow = %d, want 1000000", w)
	}
	if _, ok := GaugeWindow("claude-haiku-4-5", 10); ok {
		t.Fatal("a 200k model must keep the caller's guess")
	}
	if _, ok := GaugeWindow("", 10); ok {
		t.Fatal("an unknown model must keep the caller's guess")
	}

	p := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(p, []byte(`{"autoCompactWindow":1000000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The cache is keyed by mtime and size; move the mtime so a same-second rewrite is seen.
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(p, future, future)
	if w, _ := GaugeWindow(model, 100_000); w != 1_000_000 {
		t.Fatalf("switched off: GaugeWindow = %d, want 1000000", w)
	}

	c := &session.ContextUsage{Read: 50_000, Model: model}
	if err := os.WriteFile(p, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, future.Add(time.Minute), future.Add(time.Minute))
	got := withGaugeWindow(c)
	if got.Window != 400_000 || got.WindowSource != "estimated" {
		t.Fatalf("withGaugeWindow = %+v, want window 400000 estimated", got)
	}
	if c.Window != 0 {
		t.Fatal("withGaugeWindow wrote through to the cached reading")
	}
	recorded := &session.ContextUsage{Read: 50_000, Model: model, Window: 200_000, WindowSource: "recorded"}
	if withGaugeWindow(recorded) != recorded {
		t.Fatal("a reading that already carries a window must be left alone")
	}
}
