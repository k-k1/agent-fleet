package claude

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// autoCompactWindowKey is the user-level settings.json key that sets where the CLI auto-compacts:
// "auto" or a token count (`/autocompact` writes it). Absent reads as "auto".
const autoCompactWindowKey = "autoCompactWindow"

// autoCompactWindowEnv overrides autoCompactWindowKey in the CLI, whether it comes from the
// process environment or the settings file's env block.
const autoCompactWindowEnv = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"

// autoCompactAutoWindow is where "auto" compacts a current 1M-context model since claude 2.1.334.
// The CLI rolls it out gradually and decides per model, so it is an estimate: a session that
// passes it without compacting is shown against the full window (usagex.CompactAwareWindow).
const autoCompactAutoWindow = 400_000

// autoCompactFullWindow is what the Console's off switch writes: compact only near the full 1M.
const autoCompactFullWindow = 1_000_000

// autoCompactAuto reports whether the settings leave the window at the CLI's "auto", the state
// the Console shows as on.
func autoCompactAuto(m map[string]any) bool {
	switch v := m[autoCompactWindowKey].(type) {
	case nil:
		return true
	case string:
		return v == "auto"
	}
	return false
}

// compactAtFrom is the token count the CLI compacts a 1M-context session at under these settings.
// Per-model entries (modelSettings.<model>.autoCompactWindow) are not read: matching their keys to
// a transcript's model id is the CLI's own alias logic, and a miss only leaves the gauge on the
// "auto" estimate, which grows to the full window once the fill passes it.
func compactAtFrom(m map[string]any, env string) int {
	if n := positiveTokens(env); n > 0 {
		return n
	}
	if e, _ := m["env"].(map[string]any); e != nil {
		if s, _ := e[autoCompactWindowEnv].(string); positiveTokens(s) > 0 {
			return positiveTokens(s)
		}
	}
	if f, ok := m[autoCompactWindowKey].(float64); ok && f > 0 {
		return int(f)
	}
	return autoCompactAutoWindow
}

// positiveTokens reads an environment value as a token count; "auto", empty and garbage are 0.
func positiveTokens(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// compactAtCache keeps the parsed setting per settings.json mtime: the sessions list asks for every
// claude card on every poll, and a stat is all an unchanged file should cost.
var compactAtCache struct {
	sync.Mutex
	mtime time.Time
	size  int64
	ok    bool
	val   int
}

// autoCompactAt is the compaction point of a claude session launched now. A running session keeps
// the value it started with, so after the setting changes its gauge can be off until it is
// resumed; the grow-past-the-point rule keeps that from ever showing more than 100 %.
func autoCompactAt() int {
	env := os.Getenv(autoCompactWindowEnv)
	st, err := os.Stat(settingsPath())
	if err != nil {
		return compactAtFrom(nil, env)
	}
	compactAtCache.Lock()
	defer compactAtCache.Unlock()
	if !compactAtCache.ok || !st.ModTime().Equal(compactAtCache.mtime) || st.Size() != compactAtCache.size {
		m := map[string]any{}
		if b, err := os.ReadFile(settingsPath()); err == nil {
			_ = json.Unmarshal(b, &m)
		}
		compactAtCache.mtime, compactAtCache.size, compactAtCache.ok = st.ModTime(), st.Size(), true
		compactAtCache.val = compactAtFrom(m, "")
	}
	if n := positiveTokens(env); n > 0 {
		return n
	}
	return compactAtCache.val
}

// GaugeWindow is the window a claude session's context fill is shown against: the model's native
// window, lowered to the auto-compact point while the fill is below it. ok is false when the model
// is not a 1M-context one, where the setting changes nothing and the caller keeps its own guess.
func GaugeWindow(model string, used int) (window int, ok bool) {
	native := usagex.WindowGuess(model, used)
	if model == "" || native != autoCompactFullWindow {
		return 0, false
	}
	return usagex.CompactAwareWindow(native, autoCompactAt(), used), true
}

// GaugeWindow implements agents.GaugeWindower.
func (agentImpl) GaugeWindow(model string, used int) (int, bool) { return GaugeWindow(model, used) }

// withGaugeWindow returns a copy of c carrying the estimated window, so the Console stops guessing
// 1M for a session that compacts at 400K. c itself may be the cached parse and is never written.
func withGaugeWindow(c *session.ContextUsage) *session.ContextUsage {
	if c == nil || c.Window > 0 {
		return c
	}
	w, ok := GaugeWindow(c.Model, c.Read+c.Create+c.Fresh)
	if !ok {
		return c
	}
	out := *c
	out.Window, out.WindowSource = w, "estimated"
	return &out
}
