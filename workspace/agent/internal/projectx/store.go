package projectx

import (
	"context"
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
	// Ended has the pauses of deleted projects, by project. What one of them holds back would
	// otherwise start sessions as soon as the project is gone.
	Ended map[string]*Pause `json:"ended_pauses,omitempty"`
	// Deleted has the deleted sessions of projects, the oldest first.
	Deleted []DeletedSession `json:"deleted_sessions,omitempty"`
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

// Hold runs fn while the project id is there and cannot be changed or deleted. fn must not write
// projects.
func Hold(ctx context.Context, id string, fn func() error) error {
	unlock, err := fstore.LockContext(ctx, storePath()+".lock")
	if err != nil {
		if ctx.Err() != nil {
			return ErrBusy
		}
		return fmt.Errorf("lock the projects: %w", err)
	}
	defer unlock()
	if _, err := Get(id); err != nil {
		return err
	}
	return fn()
}

// change runs fn on the stored projects and saves the result, unless fn fails. The file lock
// keeps out this process's other requests and a second Agent on the same store (two Fargate
// tasks can overlap). A change whose turn comes after ctx ended is not made: its caller has
// already been told that it failed, or has gone.
func change(ctx context.Context, fn func(*file) error) error {
	unlock, err := fstore.LockContext(ctx, storePath()+".lock")
	if err != nil {
		if ctx.Err() != nil {
			return ErrBusy
		}
		return fmt.Errorf("lock the projects: %w", err)
	}
	defer unlock()
	inTime := func() error {
		if ctx.Err() != nil {
			return ErrBusy
		}
		return nil
	}
	if err := inTime(); err != nil {
		return err
	}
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
	if err := fstore.WriteFileAtomicChecked(storePath(), append(b, '\n'), 0o600, inTime); err != nil {
		return fmt.Errorf("save the projects: %w", err)
	}
	return nil
}
