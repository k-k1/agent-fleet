package grok

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/grokconfig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var terminalEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "StopCancelled", "Notification"}

func configureTerminal(home, cwd, exe string) error {
	return grokconfig.WithLock(home, func() error {
		if err := grokconfig.EditTOML(filepath.Join(home, "config.toml"), func(doc map[string]any) error {
			if err := disableUpdater(doc); err != nil {
				return err
			}
			hooks, err := table(doc, "hooks")
			if err != nil {
				return err
			}
			for _, event := range terminalEvents {
				if err := ensureHook(hooks, exe, event); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		return grokconfig.EditTOML(filepath.Join(home, "trusted_folders.toml"), func(doc map[string]any) error {
			folders, err := table(doc, "folders")
			if err != nil {
				return err
			}
			folder, err := table(folders, cwd)
			if err != nil {
				return err
			}
			decidedAt, _ := folder["decided_at"].(int64)
			if folder["trusted"] != true || decidedAt <= 0 {
				folder["trusted"] = true
				folder["decided_at"] = time.Now().Unix()
			}
			return nil
		})
	})
}

func disableUpdater(doc map[string]any) error {
	cli, err := table(doc, "cli")
	if err != nil {
		return err
	}
	cli["auto_update"] = false
	return nil
}

func table(parent map[string]any, name string) (map[string]any, error) {
	if v, ok := parent[name]; ok {
		if t, ok := v.(map[string]any); ok {
			return t, nil
		}
		return nil, fmt.Errorf("Grok config: %q is not a TOML table", name)
	}
	t := make(map[string]any)
	parent[name] = t
	return t, nil
}

func ensureHook(hooks map[string]any, exe, event string) error {
	suffix := " " + HookSubcommand + " " + event
	command := session.ShellQuote(exe) + suffix
	var groups []any
	if v, exists := hooks[event]; exists {
		var ok bool
		groups, ok = v.([]any)
		if !ok {
			// Terminal cannot capture a conversation or track turn state without these hooks.
			return fmt.Errorf("hooks.%s must be an array of matcher groups", event)
		}
	}
	for _, group := range groups {
		matcher, _ := group.(map[string]any)
		entries, _ := matcher["hooks"].([]any)
		for _, entry := range entries {
			hook, _ := entry.(map[string]any)
			if old, _ := hook["command"].(string); strings.HasSuffix(old, suffix) && hook["type"] == "command" {
				hook["command"] = command
				return nil
			}
		}
	}
	hooks[event] = append(groups, map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": command},
	}})
	return nil
}

func withLock(path string, update func() error) error {
	return grokconfig.WithFileLock(path, time.Second, update)
}
