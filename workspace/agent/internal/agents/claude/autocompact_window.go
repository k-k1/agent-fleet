package claude

import (
	"encoding/json"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// autoCompactWindowKey is the user-level settings.json key that sets where the CLI auto-compacts
// every model: "auto" or a token count. Absent reads as "auto". `/autocompact` writes the per-model
// entry under modelSettings instead, which wins over this key for its model.
const autoCompactWindowKey = "autoCompactWindow"

// autoCompactWindowEnv overrides both settings keys in the CLI, unless its value is unusable.
const autoCompactWindowEnv = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"

// autoCompactAutoWindow is where "auto" compacts a current 1M-context model since claude 2.1.334.
// The CLI rolls it out gradually and decides per model, so it is an estimate: a session that
// passes it without compacting is shown against the full window (usagex.CompactAwareWindow).
const autoCompactAutoWindow = 400_000

// autoCompactFullWindow is what the Console's off switch writes: compact only near the full 1M.
const autoCompactFullWindow = 1_000_000

// autoCompactMinWindow is the CLI's floor: an environment value below it is raised to it.
const autoCompactMinWindow = 100_000

// smallContextWindow is the window CLAUDE_CODE_DISABLE_1M_CONTEXT gives a 1M-by-default model.
const smallContextWindow = 200_000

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

// claudeEnv resolves a variable the way the CLI sees it: a settings.json env entry overwrites
// the value inherited from the launching process, and an empty string there cancels it. The
// CLI stringifies a JSON number or boolean there. The Desktop app and self-hosted runners invert
// the precedence, but Fleet launches the CLI itself.
func claudeEnv(m map[string]any, name string, lookup func(string) (string, bool)) string {
	if e, _ := m["env"].(map[string]any); e != nil {
		if v, ok := e[name]; ok {
			switch x := v.(type) {
			case string:
				return x
			case float64:
				return strconv.FormatFloat(x, 'f', -1, 64)
			case bool:
				return strconv.FormatBool(x)
			}
			return ""
		}
	}
	if lookup == nil {
		return ""
	}
	v, _ := lookup(name)
	return v
}

// envTruthy matches the spellings the CLI accepts for a boolean variable.
func envTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// maxWindow bounds a parsed size so the conversion to int can never wrap around; anything above
// it is no usable window and is ignored like garbage.
const maxWindow = 1 << 40

// groupingRe is a plain token count written with thousands separators the CLI recognizes: a
// comma, a space, a no-break space or a narrow no-break space, between groups of three digits.
var groupingRe = regexp.MustCompile(`^\d{1,3}(?:[, \x{00A0}\x{202F}]\d{3})+$`)

// stripGrouping removes thousands separators from s. ok is false when s has a separator but not
// in groups of three ("5,00000"), which the CLI does not read as a number either. One leading
// "+" is allowed, as ParseFloat allows it on an ungrouped value.
func stripGrouping(s string) (string, bool) {
	if !strings.ContainsAny(s, ", \u00a0\u202f") {
		return s, true
	}
	s = strings.TrimPrefix(s, "+")
	if !groupingRe.MatchString(s) {
		return "", false
	}
	return strings.NewReplacer(",", "", " ", "", "\u00a0", "", "\u202f", "").Replace(s), true
}

// parseWindow reads CLAUDE_CODE_AUTO_COMPACT_WINDOW the way the CLI does: a token count, with
// optional thousands separators and a k or M suffix, raised to the 100K floor. Empty, "auto",
// zero, negative, huge and garbage are 0 (the CLI ignores them).
func parseWindow(s string) int {
	s, ok := stripGrouping(strings.TrimSpace(s))
	if !ok {
		return 0
	}
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "k"), strings.HasSuffix(s, "K"):
		mult, s = 1_000, s[:len(s)-1]
	case strings.HasSuffix(s, "m"), strings.HasSuffix(s, "M"):
		mult, s = 1_000_000, s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f <= 0 || math.IsInf(f, 0) || math.IsNaN(f) || f*mult > maxWindow {
		return 0
	}
	n := int(f * mult)
	if n < autoCompactMinWindow {
		return autoCompactMinWindow
	}
	return n
}

// settingWindow reads an autoCompactWindow value from a settings file, whose schema is stricter
// than the variable's: an integer of at least 100K, or "auto" for the default. ok is false for
// anything else ("200k", a fraction, a small count), which the CLI ignores so the next source
// applies.
func settingWindow(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x >= autoCompactMinWindow && x <= maxWindow && x == math.Trunc(x) {
			return int(x), true
		}
	case string:
		if x == "auto" {
			return autoCompactAutoWindow, true
		}
	}
	return 0, false
}

// compactAtFrom is the token count the CLI compacts a 1M-context session of model at, under the
// user settings m and the launching process's environment; 0 when auto-compact is off. The
// per-model entry is matched by the transcript's model id exactly: the CLI's own alias logic is
// not reproduced, and a miss only leaves the gauge on the top-level value, which grows to the
// full window once the fill passes it.
func compactAtFrom(m map[string]any, model string, lookup func(string) (string, bool)) int {
	if off, ok := m["autoCompactEnabled"].(bool); ok && !off {
		return 0
	}
	// DISABLE_COMPACT turns off /compact as well, and auto-compaction with it.
	if envTruthy(claudeEnv(m, "DISABLE_AUTO_COMPACT", lookup)) || envTruthy(claudeEnv(m, "DISABLE_COMPACT", lookup)) {
		return 0
	}
	if n := parseWindow(claudeEnv(m, autoCompactWindowEnv, lookup)); n > 0 {
		return n
	}
	if ms, _ := m["modelSettings"].(map[string]any); ms != nil && model != "" {
		if e, _ := ms[model].(map[string]any); e != nil {
			if n, ok := settingWindow(e[autoCompactWindowKey]); ok {
				return n
			}
		}
	}
	if n, ok := settingWindow(m[autoCompactWindowKey]); ok {
		return n
	}
	return autoCompactAutoWindow
}

// settingsCache keeps the parsed user settings per file identity, mtime and size: the sessions
// list asks for every claude card on every poll, and a stat is all an unchanged file should cost.
// Only a file that read and decoded cleanly is cached, so a transient failure is retried.
var settingsCache struct {
	sync.Mutex
	st    os.FileInfo
	mtime time.Time
	size  int64
	m     map[string]any
}

// cachedSettings returns the user settings for reading only; nil when there are none or they
// cannot be read. Callers must not modify the map.
func cachedSettings() map[string]any {
	p := settingsPath()
	st, err := os.Stat(p)
	if err != nil {
		return nil
	}
	settingsCache.Lock()
	defer settingsCache.Unlock()
	c := &settingsCache
	if c.st != nil && os.SameFile(c.st, st) && st.ModTime().Equal(c.mtime) && st.Size() == c.size {
		return c.m
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	c.st, c.mtime, c.size, c.m = st, st.ModTime(), st.Size(), m
	return m
}

// gaugeLimits are the two points a claude session of model fills up to below its 1M window under
// the current settings: the window the model runs with (1M, or the 200K that
// CLAUDE_CODE_DISABLE_1M_CONTEXT gives it) and the auto-compact point inside that window (0 when
// nothing compacts below it). ok is false when the model is not a 1M-context one, where the
// settings change nothing.
func gaugeLimits(model string) (modelWindow, compactAt int, ok bool) {
	// The guess with no usage: its grow-to-fit fallback must not make an unknown id look 1M.
	if model == "" || usagex.WindowGuess(model, 0) != autoCompactFullWindow {
		return 0, 0, false
	}
	m := cachedSettings()
	modelWindow = autoCompactFullWindow
	if envTruthy(claudeEnv(m, "CLAUDE_CODE_DISABLE_1M_CONTEXT", os.LookupEnv)) {
		modelWindow = smallContextWindow
	}
	compactAt = compactAtFrom(m, model, os.LookupEnv)
	if compactAt >= modelWindow {
		compactAt = 0
	}
	return modelWindow, compactAt, true
}

// gaugeWindowFor applies the limits to a fill: the compaction point while the fill is below it,
// then the model's window, and the full 1M past that. A fill beyond a limit evidently was not
// held to it (the session started under other settings, or the CLI's default does not lower its
// model), so the gauge never reads over 100 %. The Console's agentWindow applies the same rule.
func gaugeWindowFor(modelWindow, compactAt, used int) int {
	if used > modelWindow {
		return autoCompactFullWindow
	}
	return usagex.CompactAwareWindow(modelWindow, compactAt, used)
}

// GaugeWindow is the window a claude session's context fill is shown against (gaugeWindowFor).
// ok is false when the model is not a 1M-context one and the caller keeps its own guess. A
// running session keeps the settings it started with, so after a change its gauge can be off
// until it is resumed.
func GaugeWindow(model string, used int) (window int, ok bool) {
	mw, at, ok := gaugeLimits(model)
	if !ok {
		return 0, false
	}
	return gaugeWindowFor(mw, at, used), true
}

// GaugeWindow implements agents.GaugeWindower.
func (agentImpl) GaugeWindow(model string, used int) (int, bool) { return GaugeWindow(model, used) }

// withGaugeWindow returns a copy of c carrying the estimated window, so the Console stops guessing
// 1M for a session that compacts at 400K. c itself may be the cached parse and is never written.
func withGaugeWindow(c *session.ContextUsage) *session.ContextUsage {
	if c == nil || c.Window > 0 {
		return c
	}
	mw, at, ok := gaugeLimits(c.Model)
	if !ok {
		return c
	}
	out := *c
	out.Window, out.WindowSource = gaugeWindowFor(mw, at, c.Read+c.Create+c.Fresh), "estimated"
	out.CompactAt = at
	if mw < autoCompactFullWindow {
		out.ModelWindow = mw
	}
	return &out
}
