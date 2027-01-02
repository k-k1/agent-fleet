package assistsrc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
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
	// LastMark is the mark of the result the attempt at LastRun left, empty when it left none: an
	// older result must not pass for one of that attempt.
	LastMark string `json:"lastMark,omitempty"`
	Fails    int    `json:"fails,omitempty"`
	// Last is why the latest read failed, "" when it did not.
	Last    string `json:"last,omitempty"`
	LastRun int64  `json:"lastRun,omitempty"` // unix nanoseconds

	// Order is a planned call's place in its server's plan.
	Order int `json:"order,omitempty"`
	// Vendor is whose model a planned call was made by, and so whose its results may go to.
	Vendor Vendor `json:"vendor,omitzero"`
	// Consent is the switch's mark for the tool when a planned call was made.
	Consent string `json:"consent,omitempty"`
	// Planned says which file it is of.
	Planned bool `json:"-"`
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
	// Gen tells one read from the next, which a save of the source does not.
	Gen string `json:"gen,omitempty"`
}

// mark names the read a result came from: of which save, and which read of it.
func (r Result) mark() string { return strconv.FormatInt(r.SavedAt, 10) + "." + r.Gen }

// file is the sources of both files: those saved by hand and the planned ones.
type file struct {
	Sources []Source `json:"sources"`
}

func (f file) byHand() []Source {
	return slices.DeleteFunc(slices.Clone(f.Sources), func(x Source) bool { return x.Planned })
}

func (s *Service) path() string { return filepath.Join(s.Dir, "sources.json") }

// resultPath is one save's result: saving a source again writes beside the earlier one.
func (s *Service) resultPath(id string, savedAt int64) string {
	return filepath.Join(s.Dir, "results", id+"."+strconv.FormatInt(savedAt, 10)+".json")
}

// loadLocked reads the sources. A file that cannot be read is an error, never "no sources":
// writing over it would drop what the member saved.
func (s *Service) loadLocked() (file, error) {
	var f, planned file
	for _, part := range []struct {
		path string
		into *file
	}{{s.path(), &f}, {s.plannedPath(), &planned}} {
		b, err := os.ReadFile(part.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return file{}, err
		default:
			if err := json.Unmarshal(b, part.into); err != nil {
				return file{}, err
			}
		}
	}
	for _, x := range planned.Sources {
		x.Planned = true
		f.Sources = append(f.Sources, x)
	}
	s.sweepLocked(f)
	return f, nil
}

// sweepLocked removes, once in the process's life, the raw results f does not name: a process
// that stopped between writing a result and naming it leaves one no later save would touch. Only
// after a successful read, so an unreadable file never costs a result.
func (s *Service) sweepLocked(f file) {
	if s.swept {
		return
	}
	s.swept = true
	named := map[string]bool{}
	for _, x := range f.Sources {
		named[s.resultPath(x.ID, x.SavedAt)] = true
	}
	dir := filepath.Join(s.Dir, "results")
	all, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.logf("the results could not be listed: %v", err)
	}
	for _, e := range all {
		if p := filepath.Join(dir, e.Name()); !named[p] {
			if err := removeFile(p); err != nil {
				s.logf("a result could not be removed: %v", err)
			}
		}
	}
}

// writeIfChanged leaves a file that already says v, and does not make one to say nothing.
func writeIfChanged(path string, v any, empty bool) error {
	old, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && empty {
		return nil
	}
	b, merr := json.Marshal(v)
	if merr != nil {
		return merr
	}
	if err == nil && bytes.Equal(old, b) {
		return nil
	}
	return writeJSONFile(path, v)
}

func writeJSONFile(path string, v any) error { return writeJSONChecked(path, v, nil) }

// writeJSONChecked publishes v at path only if check, run once v is staged beside it, agrees.
func writeJSONChecked(path string, v any, check func() error) error {
	defer sendgen.Write()()
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fstore.WriteFileAtomicChecked(path, b, 0o600, check)
}

// removeFile is the one removal of the store, as writeJSONChecked is the one write.
func removeFile(path string) error {
	defer sendgen.Write()()
	return os.Remove(path)
}

func (s *Service) saveLocked(f file) error {
	planned := slices.DeleteFunc(slices.Clone(f.Sources), func(x Source) bool { return !x.Planned })
	if err := writeIfChanged(s.plannedPath(), file{Sources: planned}, len(planned) == 0); err != nil {
		return err
	}
	byHand := f.byHand()
	return writeIfChanged(s.path(), file{Sources: byHand}, len(byHand) == 0)
}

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
		if err := removeFile(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.logf("a result could not be removed: %v", err)
		}
	}
}

func (f *file) index(id string) int {
	return slices.IndexFunc(f.Sources, func(x Source) bool { return x.ID == id })
}
