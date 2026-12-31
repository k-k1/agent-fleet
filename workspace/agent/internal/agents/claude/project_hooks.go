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
	ProjectParts = 8
)

// withProjectHooks adds the hooks to a session's `--settings`. They are not in settings.json: only a
// coordinator has something to present, and every other session would run them for nothing.
func withProjectHooks(settings string) string {
	var doc map[string]any
	if json.Unmarshal([]byte(settings), &doc) != nil {
		return settings
	}
	var list []any
	for i := range ProjectParts {
		list = append(list, map[string]any{"type": "command",
			"command": fmt.Sprintf("%s %s %d", session.ShellQuote(paths.ConfigExePath()), ProjectHookSubcommand, i)})
	}
	doc["hooks"] = map[string]any{"SessionStart": []any{map[string]any{"matcher": "compact", "hooks": list}}}
	b, err := json.Marshal(doc)
	if err != nil {
		return settings
	}
	return string(b)
}
