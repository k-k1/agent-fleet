package agy

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// Models enumerates agy's launch-time model choices via `agy models`.
//
// ⚠️ The output shape changed under us, and BOTH forms have to keep working:
//
//	1.1.17:  Gemini 3.5 Flash (Medium)                       ← display name only
//	1.1.19:  gemini-3.5-flash-low<TAB>Gemini 3.5 Flash (Low) ← id, then display name
//
// The pin is 1.1.19 now, but that does not make the old form dead code. `~/.local` is
// a persistent home: a workspace boot-installed under an older image still has 1.1.17
// on disk until the REPIN path pulls it forward, and every workspace built before the
// AGY_CLI_DISABLE_AUTO_UPDATE fix self-updated in the field (the value was `1`, which
// agy ignores — only `true` works; docs/log/70 §70.14.9). Whichever way a box drifts, the
// parser has to cope.
//
// On the old form the display name IS the id — `agy --model` accepts it verbatim
// (verified on a real machine 2026-07-20). On the new one it is not, and passing the whole line is what
// the CLI answered with, on a real workspace (docs/log/70 §70.14.8):
//
//	⚠ model gemini-3.5-flash-low    Gemini 3.5 Flash (Low) is not recognized as a
//	  known model or custom model in settings. Using "Gemini 3.7 Flash (High)" instead.
//
// Note what that failure looked like: the session started and worked, on a silently
// different model from the one that was picked. Nothing errored.
//
// Effort variants are baked into the names (Medium/High/Low), so no separate
// efforts metadata. Returns nil when the CLI is absent, unauthenticated
// ("Please sign in"), or on an unsupported host — the picker then offers the default entry.
//
// Cached briefly with stale-if-error, mirroring codex.Models(): the Console
// fetches on every launch-modal open.
// modelsMu guards the cached list only; modelsFetchMu serializes the CLI runs. A reader of the
// cached list (a transcript badge, a resume, a card's model name) must never wait on the
// command, which may take its whole 15 s timeout.
var modelsMu sync.Mutex
var modelsFetchMu sync.Mutex
var modelsAt time.Time
var modelsList []agents.ModelChoice

func Models() []agents.ModelChoice {
	if list, fresh := cachedModels(); fresh {
		return list
	}
	modelsFetchMu.Lock()
	defer modelsFetchMu.Unlock()
	if list, fresh := cachedModels(); fresh {
		return list // another caller fetched while this one waited
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := modelsCommand(ctx)
	if err == nil {
		if list := parseModels(out); list != nil {
			modelsMu.Lock()
			modelsList = list
			modelsAt = time.Now()
			modelsMu.Unlock()
		}
	}
	// stale-if-error: an expired cache still beats an empty picker
	list, _ := cachedModels()
	return list
}

// modelsCommand runs `agy models`; tests replace it.
var modelsCommand = func(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "agy", "models")
	cmd.Env = Env(os.Environ())
	return cmd.Output()
}

func cachedModels() (list []agents.ModelChoice, fresh bool) {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	return modelsList, modelsList != nil && time.Since(modelsAt) < time.Minute
}

// parseModels turns the line-per-model output into choices, defensively
// skipping anything that doesn't look like a model name (a future banner or
// error text would otherwise pollute the picker).
func parseModels(b []byte) []agents.ModelChoice {
	var list []agents.ModelChoice
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimRight(ln, "\r")
		name := strings.TrimSpace(ln)
		if name == "" || strings.Contains(name, "sign in") {
			continue
		}
		// A TAB means the newer two-column form. Split on the FIRST tab only: the
		// display name is free text and may well grow one of its own.
		if id, label, ok := strings.Cut(ln, "\t"); ok {
			id, label = strings.TrimSpace(id), strings.TrimSpace(label)
			if id != "" && label != "" {
				list = append(list, agents.ModelChoice{ID: id, Label: label})
				continue
			}
		}
		// No tab: the old form, where the display name is the id.
		list = append(list, agents.ModelChoice{ID: name, Label: name})
	}
	return list
}
