package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestParseWindow(t *testing.T) {
	cases := map[string]int{
		"":             0,
		"auto":         0,
		"garbage":      0,
		"0":            0,
		"-5":           0,
		"200000":       200_000,
		"200k":         200_000,
		"200K":         200_000,
		"1M":           1_000_000,
		"1.5m":         1_500_000,
		" 600000":      600_000,
		"50000":        autoCompactMinWindow, // the CLI raises a small value to its floor
		"200":          autoCompactMinWindow, // no suffix means tokens, unlike /autocompact 200
		"500,000":      500_000,
		"1,000,000":    1_000_000,
		"500 000":      500_000,
		"500\u00a0000": 500_000, // no-break space
		"500\u202f000": 500_000, // narrow no-break space
		"+500,000":     500_000,
		"5,00000":      0, // not grouped in threes
		"500 000k":     0,
		"1e20":         0, // beyond any window: ignored, not wrapped into a small int
	}
	for in, want := range cases {
		if got := parseWindow(in); got != want {
			t.Errorf("parseWindow(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestCompactAtFrom(t *testing.T) {
	const model = "claude-opus-5-5"
	env := func(kv ...string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1], true
				}
			}
			return "", false
		}
	}
	perModel := func(v any) map[string]any {
		return map[string]any{"modelSettings": map[string]any{model: map[string]any{autoCompactWindowKey: v}}}
	}
	cases := []struct {
		name   string
		m      map[string]any
		lookup func(string) (string, bool)
		want   int
	}{
		{"absent is auto", nil, nil, autoCompactAutoWindow},
		{"auto", map[string]any{autoCompactWindowKey: "auto"}, nil, autoCompactAutoWindow},
		{"count", map[string]any{autoCompactWindowKey: float64(1_000_000)}, nil, 1_000_000},
		{"count below the floor is ignored", map[string]any{autoCompactWindowKey: float64(5)}, nil, autoCompactAutoWindow},
		{"settings env wins over the key", map[string]any{autoCompactWindowKey: float64(1_000_000), "env": map[string]any{autoCompactWindowEnv: "600000"}}, nil, 600_000},
		{"settings env overwrites the process env", map[string]any{"env": map[string]any{autoCompactWindowEnv: "600000"}}, env(autoCompactWindowEnv, "700000"), 600_000},
		{"empty settings env cancels the process env", map[string]any{autoCompactWindowKey: float64(1_000_000), "env": map[string]any{autoCompactWindowEnv: ""}}, env(autoCompactWindowEnv, "700000"), 1_000_000},
		{"process env wins over the key", map[string]any{autoCompactWindowKey: float64(1_000_000)}, env(autoCompactWindowEnv, "200k"), 200_000},
		{"small env is raised to the floor", nil, env(autoCompactWindowEnv, "50000"), autoCompactMinWindow},
		{"unusable env is ignored", map[string]any{autoCompactWindowKey: float64(1_000_000)}, env(autoCompactWindowEnv, "auto"), 1_000_000},
		{"per-model entry wins over the key", func() map[string]any {
			m := perModel(float64(1_000_000))
			m[autoCompactWindowKey] = "auto"
			return m
		}(), nil, 1_000_000},
		{"per-model auto wins over the key", func() map[string]any {
			m := perModel("auto")
			m[autoCompactWindowKey] = float64(1_000_000)
			return m
		}(), nil, autoCompactAutoWindow},
		{"another model's entry is not used", map[string]any{"modelSettings": map[string]any{"claude-sonnet-5": map[string]any{autoCompactWindowKey: float64(1_000_000)}}}, nil, autoCompactAutoWindow},
		{"env wins over the per-model entry", perModel(float64(1_000_000)), env(autoCompactWindowEnv, "300000"), 300_000},
		{"auto-compact off", map[string]any{"autoCompactEnabled": false}, nil, 0},
		{"DISABLE_AUTO_COMPACT", nil, env("DISABLE_AUTO_COMPACT", "1"), 0},
		{"DISABLE_AUTO_COMPACT in settings env", map[string]any{"env": map[string]any{"DISABLE_AUTO_COMPACT": "true"}}, nil, 0},
		{"DISABLE_COMPACT", nil, env("DISABLE_COMPACT", "1"), 0},
		{"JSON number in settings env", map[string]any{"env": map[string]any{autoCompactWindowEnv: float64(500_000)}}, nil, 500_000},
		{"per-model suffix string is ignored", func() map[string]any {
			m := perModel("200k")
			m[autoCompactWindowKey] = float64(1_000_000)
			return m
		}(), nil, 1_000_000},
		{"fractional count is ignored", map[string]any{autoCompactWindowKey: 500_000.5}, nil, autoCompactAutoWindow},
	}
	for _, c := range cases {
		if got := compactAtFrom(c.m, model, c.lookup); got != c.want {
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
	t.Setenv("DISABLE_AUTO_COMPACT", "")
	t.Setenv("DISABLE_COMPACT", "")
	t.Setenv("CLAUDE_CODE_DISABLE_1M_CONTEXT", "")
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
	if _, ok := GaugeWindow("gateway-model", 250_000); ok {
		t.Fatal("an id that reads as 1M only through grow-to-fit must keep the caller's guess")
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

	// The file's own env turns the 1M window off: the model is shown against 200K.
	if err := os.WriteFile(p, []byte(`{"env":{"CLAUDE_CODE_DISABLE_1M_CONTEXT":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, future.Add(30*time.Second), future.Add(30*time.Second))
	if w, _ := GaugeWindow(model, 150_000); w != smallContextWindow {
		t.Fatalf("1M context off: GaugeWindow = %d, want %d", w, smallContextWindow)
	}
	// The 400K default lies beyond the 200K window, so it is no step the Console may use.
	if got := withGaugeWindow(&session.ContextUsage{Read: 150_000, Model: model}); got.CompactAt != 0 || got.ModelWindow != smallContextWindow || got.Window != smallContextWindow {
		t.Fatalf("1M context off: withGaugeWindow = %+v, want compactAt 0, modelWindow and window 200000", got)
	}
	// A reading taken before the switch, already past 200K, keeps the full window.
	if w, _ := GaugeWindow(model, 250_000); w != 1_000_000 {
		t.Fatalf("1M context off, older 250K reading: GaugeWindow = %d, want 1000000", w)
	}
	// A compaction point inside the 200K window is a step of its own.
	if err := os.WriteFile(p, []byte(`{"env":{"CLAUDE_CODE_DISABLE_1M_CONTEXT":"1","CLAUDE_CODE_AUTO_COMPACT_WINDOW":"100000"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, future.Add(40*time.Second), future.Add(40*time.Second))
	for used, want := range map[int]int{80_000: 100_000, 150_000: 200_000, 250_000: 1_000_000} {
		if w, _ := GaugeWindow(model, used); w != want {
			t.Fatalf("1M context off, compact at 100K, fill %d: GaugeWindow = %d, want %d", used, w, want)
		}
	}
	if got := withGaugeWindow(&session.ContextUsage{Read: 80_000, Model: model}); got.CompactAt != 100_000 || got.ModelWindow != smallContextWindow {
		t.Fatalf("withGaugeWindow = %+v, want compactAt 100000, modelWindow 200000", got)
	}

	c := &session.ContextUsage{Read: 50_000, Model: model}
	if err := os.WriteFile(p, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, future.Add(time.Minute), future.Add(time.Minute))
	got := withGaugeWindow(c)
	if got.Window != 400_000 || got.WindowSource != "estimated" || got.CompactAt != 400_000 {
		t.Fatalf("withGaugeWindow = %+v, want window 400000 estimated, compactAt 400000", got)
	}
	if past := withGaugeWindow(&session.ContextUsage{Read: 450_000, Model: model}); past.Window != 1_000_000 || past.CompactAt != 400_000 {
		t.Fatalf("withGaugeWindow past the point = %+v, want window 1000000, compactAt 400000", past)
	}
	if c.Window != 0 {
		t.Fatal("withGaugeWindow wrote through to the cached reading")
	}
	recorded := &session.ContextUsage{Read: 50_000, Model: model, Window: 200_000, WindowSource: "recorded"}
	if withGaugeWindow(recorded) != recorded {
		t.Fatal("a reading that already carries a window must be left alone")
	}
}

// TestSettingsCacheRetriesFailures pins that a read that failed is not cached: the file below keeps
// its mtime and size while it becomes readable, and the value must still be picked up.
func TestSettingsCacheRetriesFailures(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv(autoCompactWindowEnv, "")
	t.Setenv("DISABLE_AUTO_COMPACT", "")
	t.Setenv("DISABLE_COMPACT", "")
	t.Setenv("CLAUDE_CODE_DISABLE_1M_CONTEXT", "")
	p := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(p, []byte(`{"autoCompactWindow":1000000}`), 0o000); err != nil {
		t.Fatal(err)
	}
	if w, _ := GaugeWindow("claude-opus-5-5", 100_000); w != 400_000 {
		t.Fatalf("unreadable: GaugeWindow = %d, want the 400000 default", w)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if w, _ := GaugeWindow("claude-opus-5-5", 100_000); w != 1_000_000 {
		t.Fatalf("readable again: GaugeWindow = %d, want 1000000", w)
	}
}
