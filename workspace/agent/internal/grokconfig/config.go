// Package grokconfig shares the native Grok Build configuration lock across writers.
package grokconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Home is the default Grok Build state and credential root used by the Workspace.
func Home() string { return filepath.Join(paths.HomeDir(), ".grok") }

// WithLock holds the common lock for writes to the user's Grok configuration.
func WithLock(home string, update func() error) error {
	return WithFileLock(filepath.Join(home, ".agent-fleet.lock"), 10*time.Second, update)
}

// EditTOML runs with the caller's lock held. The final check also catches an
// edit by the CLI or an editor that does not take the Agent's lock.
func EditTOML(path string, edit func(map[string]any) error) error {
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
	return fstore.WriteFileAtomicChecked(path, after, mode, func() error {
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

// WithFileLock serializes cross-process read-modify-write operations.
func WithFileLock(path string, wait time.Duration, update func() error) error {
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
