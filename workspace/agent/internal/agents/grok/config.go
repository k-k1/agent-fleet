package grok

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var terminalEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "StopCancelled", "Notification"}

func configureTerminal(home, cwd, exe string) error {
	return withConfigLock(home, func() error {
		if err := editTOML(filepath.Join(home, "config.toml"), func(doc map[string]any) error {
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
		return editTOML(filepath.Join(home, "trusted_folders.toml"), func(doc map[string]any) error {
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

// editTOML runs with the caller's lock held. The final check also catches an
// edit by the CLI or an editor that does not take the Agent's lock.
func editTOML(path string, edit func(map[string]any) error) error {
	mode := os.FileMode(0o600)
	var before []byte
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("Grok config is not a regular file: %s", path)
		}
		mode = info.Mode().Perm()
		before, err = os.ReadFile(path)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("Grok config path cannot be resolved: %s", path)
	}

	doc := make(map[string]any)
	if err := toml.Unmarshal(before, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	original, err := toml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := edit(doc); err != nil {
		return fmt.Errorf("update %s: %w", filepath.Base(path), err)
	}
	after, err := toml.Marshal(doc)
	if err != nil || bytes.Equal(original, after) {
		return err
	}
	return agents.WriteFileAtomicChecked(path, after, mode, func() error {
		now, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) && before == nil {
			return nil
		}
		if err != nil {
			return err
		}
		if before == nil || !bytes.Equal(now, before) {
			return fmt.Errorf("Grok config changed during update: %s", filepath.Base(path))
		}
		return nil
	})
}

func withLock(path string, update func() error) error {
	return withLockTimeout(path, time.Second, update)
}

func withConfigLock(home string, update func() error) error {
	return withLockTimeout(filepath.Join(home, ".agent-fleet.lock"), 10*time.Second, update)
}

func withLockTimeout(path string, wait time.Duration, update func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := cloudlogin.FlockEx(f, nil, time.Now().Add(wait)); err != nil {
		return fmt.Errorf("lock %s: %w", filepath.Base(path), err)
	}
	return update()
}
