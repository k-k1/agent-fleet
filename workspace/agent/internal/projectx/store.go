package projectx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// fileVersion is the format this Agent reads and writes.
const fileVersion = 1

// file is projects.json. It sits under AgentConfigDir, which survives Recreate and Clean home,
// and not in ui-prefs, which a tab loaded before a new field exists can write back without it
// (ADR 0158 decision 8).
type file struct {
	Version  int       `json:"version"`
	Projects []Project `json:"projects"`
}

func storePath() string { return filepath.Join(paths.AgentConfigDir(), "projects.json") }

func (f file) index(id string) int {
	return slices.IndexFunc(f.Projects, func(p Project) bool { return p.ID == id })
}

// load reads the store. Only a file that does not exist is an empty store: one that cannot be
// read is an error, because the next save would replace the member's projects with nothing. The
// same goes for a newer Agent's file, whose fields this one would drop.
func load() (file, error) {
	b, err := os.ReadFile(storePath())
	if errors.Is(err, fs.ErrNotExist) {
		return file{Version: fileVersion}, nil
	}
	if err != nil {
		return file{}, fmt.Errorf("read the projects: %w", err)
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return file{}, fmt.Errorf("read the projects: %w", err)
	}
	if f.Version != fileVersion {
		return file{}, fmt.Errorf("read the projects: format %d is not known to this Agent", f.Version)
	}
	return f, nil
}

// change runs fn on the stored projects and saves the result, unless fn fails. The file lock
// keeps out this process's other requests and a second Agent on the same store (two Fargate
// tasks can overlap).
func change(fn func(*file) error) error {
	unlock, err := fstore.Lock(storePath() + ".lock")
	if err != nil {
		return fmt.Errorf("lock the projects: %w", err)
	}
	defer unlock()
	f, err := load()
	if err != nil {
		return err
	}
	if err := fn(&f); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := fstore.WriteFileAtomic(storePath(), append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("save the projects: %w", err)
	}
	return nil
}
