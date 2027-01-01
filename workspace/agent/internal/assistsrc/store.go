package assistsrc

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

// Source is one saved call, with what it was bound to when the member ran it.
type Source struct {
	ID       string `json:"id"`
	ServerID string `json:"serverId"`
	Server   string `json:"server"` // the name at the time it was saved, for the Console
	Tool     string `json:"tool"`
	// Args are the canonical arguments, placeholders unfilled.
	Args json.RawMessage `json:"args"`
	// ReadOnly: the member stated that a tool declaring nothing only reads.
	ReadOnly bool `json:"readOnly,omitempty"`
	// SavedAt also tells one save of a source from the next.
	SavedAt int64 `json:"savedAt"`

	ServerHash string `json:"serverHash"`
	SignIn     string `json:"signIn,omitempty"`
	ToolHash   string `json:"toolHash"`

	// Stopped is why the source is not read any more, until it is run by hand and saved again.
	Stopped string `json:"stopped,omitempty"`
	Fails   int    `json:"fails,omitempty"`
	// Last is why the latest read failed, "" when it did not.
	Last    string `json:"last,omitempty"`
	LastRun int64  `json:"lastRun,omitempty"` // unix nanoseconds
}

// Result is what the latest read of a source answered. It holds the raw result, so it stays here.
type Result struct {
	SourceID string `json:"sourceId"`
	SavedAt  int64  `json:"savedAt"`
	ReadAt   int64  `json:"readAt"` // unix seconds
	Text     string `json:"text,omitempty"`
	// Structured is the server's structuredContent, when it gave one.
	Structured json.RawMessage `json:"structured,omitempty"`
	KeyedBy    string          `json:"keyedBy"`
	Records    []Record        `json:"records,omitempty"`
	Truncated  bool            `json:"truncated,omitempty"`
}

type file struct {
	Sources []Source `json:"sources"`
}

func (s *Service) path() string { return filepath.Join(s.Dir, "sources.json") }

// resultPath is one save's result: saving a source again writes beside the earlier one.
func (s *Service) resultPath(id string, savedAt int64) string {
	return filepath.Join(s.Dir, "results", id+"."+strconv.FormatInt(savedAt, 10)+".json")
}

// loadLocked reads the sources. A file that cannot be read is an error, never "no sources":
// writing over it would drop what the member saved.
func (s *Service) loadLocked() (file, error) {
	var f file
	b, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	err = json.Unmarshal(b, &f)
	return f, err
}

func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fstore.WriteFileAtomic(path, b, 0o600)
}

func (s *Service) saveLocked(f file) error { return writeJSONFile(s.path(), f) }

// dropResult removes the raw results of a source that is gone or stopped.
func (s *Service) dropResult(id string) { s.dropResultsExcept(id, "") }

func (s *Service) dropResultsExcept(id, keep string) {
	all, err := filepath.Glob(filepath.Join(s.Dir, "results", id+".*"))
	if err != nil {
		s.logf("a result could not be looked up: %v", err)
	}
	for _, p := range all {
		if p == keep {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.logf("a result could not be removed: %v", err)
		}
	}
}

func (f *file) index(id string) int {
	return slices.IndexFunc(f.Sources, func(x Source) bool { return x.ID == id })
}
