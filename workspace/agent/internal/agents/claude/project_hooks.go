package claude

import (
	"encoding/json"
	"fmt"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	// ProjectHookSubcommand is the agent subcommand that prints one part of a coordinator's project
	// block after a compaction.
	ProjectHookSubcommand = "session-project-block"
	// ProjectPartSize is the size of a part. Claude takes 10,000 characters of a hook's context and
	// shows only a preview of anything longer (measured, ADR 0158).
	ProjectPartSize = 9000
	// ProjectParts is how many hooks a coordinator has, one for each part. The block's own limits keep
	// it within them (TestTheLargestBlockFitsTheHooks).
	ProjectParts = 10
	// ProjectGuardSubcommand is the agent subcommand that refuses a coordinator's edit of a
	// repository file.
	ProjectGuardSubcommand = "session-project-guard"
	// projectGuardTools are claude's tools that edit a file.
	projectGuardTools = "Edit|Write|MultiEdit|NotebookEdit"
	// projectGuardTimeout bounds the seconds an edit waits for the guard; past it claude goes on.
	projectGuardTimeout = 10
)

// withProjectHooks adds the hooks of a project role to a session's `--settings`: the block after a
// compaction or a reset, and for a coordinator (guarded is its name) the refusal of an edit. They are
// not in settings.json: every other session would run them for nothing, and a fault in the guard would
// reach all of them.
//
// pending is the launch of a conversation a reset started and that does not hold the block yet: to
// claude it is a "startup" with no log, and a "resume" with one.
func withProjectHooks(settings, guarded string, pending bool) string {
	sources := "compact|clear"
	if pending {
		sources += "|startup|resume"
	}
	var doc map[string]any
	if json.Unmarshal([]byte(settings), &doc) != nil {
		return settings
	}
	var list []any
	for i := range ProjectParts {
		list = append(list, map[string]any{"type": "command",
			"command": fmt.Sprintf("%s %s %d", session.ShellQuote(paths.ConfigExePath()), ProjectHookSubcommand, i)})
	}
	hooks := map[string]any{"SessionStart": []any{map[string]any{"matcher": sources, "hooks": list}}}
	if guarded != "" {
		// `|| true`: exit 2 refuses the call, and an Agent from before the guard answers an unknown
		// subcommand with it. A refusal is on stdout with exit 0.
		guard := map[string]any{"type": "command", "timeout": projectGuardTimeout,
			"command": fmt.Sprintf("%s %s %s || true", session.ShellQuote(paths.ConfigExePath()), ProjectGuardSubcommand, session.ShellQuote(guarded))}
		hooks["PreToolUse"] = []any{map[string]any{"matcher": projectGuardTools, "hooks": []any{guard}}}
	}
	doc["hooks"] = hooks
	b, err := json.Marshal(doc)
	if err != nil {
		return settings
	}
	return string(b)
}
