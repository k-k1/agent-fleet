// Package userinstr owns the *user layer* of agent instructions (docs/log/60 / ADR 0042):
// one body of markdown the workspace's owner writes once, which agent-fleet delivers
// into every supported CLI's user-scope instruction position.
//
// It is the middle of three layers. Above it is the fleet policy (workspace-notes.md baked
// into the image, owned by the operator); below it are the project instructions (a working
// copy's CLAUDE.md / AGENTS.md, committed). This layer holds how one person works: the
// language of reports, how finely to confirm, which tools they want used.
//
// The package owns only reading/writing the source of truth and assembling the body; where
// in which CLI it gets delivered belongs to each internal/agents/<kind> and to package
// main's distributor (agent_instructions.go). The principle in docs/log/60 §60.5-6 — prefer
// an AF-owned file plus a reference over writing into someone else's file — takes a
// different form per kind, so collecting the spellings here would make this layer grow with
// every kind added.
package userinstr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// MaxBytes caps the body. The reason is cost, not truncation (docs/log/60 §60.9 — measured:
// codex's project_doc_max_bytes does not cover the global one). The fleet policy alone adds
// about 30KB of fixed cost per session; nothing unbounded is stacked on top of that.
const MaxBytes = 8 * 1024

// ErrTooLarge means the body is over MaxBytes. REST answers one reason with one code
// (docs/log/57 §4).
var ErrTooLarge = errors.New("too_large")

func notesPath() string { return filepath.Join(paths.AgentConfigDir(), "user-notes.md") }
func prefsPath() string { return filepath.Join(paths.AgentConfigDir(), "user-notes.json") }

// NotesPath exposes the durable locations (the Console never reads them
// directly — ~/.config/agent-fleet is denylisted in the file browser — but the REST
// snapshot names them so the user can see where their text lives).
func NotesPath() string { return notesPath() }

// Prefs selects where the body applies. Pointers distinguish unset (i.e. on by default)
// from an explicit false, the same way the rtk toggles do.
type Prefs struct {
	Enabled *bool            `json:"enabled"`
	Targets map[string]*bool `json:"targets"`
}

// State is a snapshot of the source of truth.
type State struct {
	Text  string
	Prefs Prefs
}

// mu is the snapshot boundary: a read sees the state before a save or after it, never the text of
// one and the switches of the other, and the writers do not interleave.
var mu sync.RWMutex

// ErrUnreadable is a file of the instructions that is there but cannot be read or understood. It
// is not "nothing written yet", and nothing is saved over it.
var ErrUnreadable = errors.New("the instructions cannot be read")

// Load reads the body and prefs for delivery. Absent files are not an error — they mean
// "the user has not written anything yet", which is the normal state. Unreadable ones deliver
// nothing: a body whose switches are unknown may be one the member turned off.
func Load() State {
	s, err := Read()
	if err != nil {
		return State{}
	}
	return s
}

// Read is Load for a caller that has to tell: on an error the state holds what could be read.
func Read() (State, error) {
	mu.RLock()
	defer mu.RUnlock()
	s, err := snapshot()
	return s.State, err
}

// SaveText writes the body (empty text removes the file, so "clear it" leaves no
// stale artifact behind).
func SaveText(text string) error {
	mu.Lock()
	defer mu.Unlock()
	if len(normalize(text)) > MaxBytes {
		return ErrTooLarge
	}
	return writeOrRemove(notesPath(), textBytes(text))
}

// SavePrefs replaces the pref document (the caller merges).
func SavePrefs(p Prefs) error {
	mu.Lock()
	defer mu.Unlock()
	b, err := prefsBytes(p)
	if err != nil {
		return err
	}
	return writeFile(prefsPath(), b, 0o600)
}

// textBytes is what the body file holds for text, nil for no file.
func textBytes(text string) []byte {
	if t := stored(text); t != "" {
		return []byte(t)
	}
	return nil
}

func prefsBytes(p Prefs) ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// readIfThere answers nil for a file that does not exist.
func readIfThere(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	case b == nil:
		b = []byte{}
	}
	return b, nil
}

// decodeObject is json.Unmarshal that also refuses a document that is no object, null included.
func decodeObject(path string, b []byte, v any) error {
	if t := bytes.TrimSpace(b); len(t) == 0 || t[0] != '{' {
		return fmt.Errorf("%w: %s is not a JSON object", ErrUnreadable, path)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnreadable, path, err)
	}
	return nil
}

// Enabled reports the master switch (unset ⇒ on: a user who wrote a body meant it).
func (s State) Enabled() bool { return boolOr(s.Prefs.Enabled, true) }

// TargetOn reports whether a kind should receive the body (unset ⇒ on).
func (s State) TargetOn(kind string) bool {
	if s.Prefs.Targets == nil {
		return true
	}
	return boolOr(s.Prefs.Targets[kind], true)
}

// Body is what actually gets delivered to `kind`: the rendered block, or "" when
// there is nothing to deliver (no text / master switch off / this kind unticked).
// Callers pass "" straight through to their applier, which removes the artifact —
// so turning a target off cleans up after itself.
func (s State) Body(kind string) string {
	if !s.Enabled() || !s.TargetOn(kind) {
		return ""
	}
	return Render(s.Text)
}

// header is the fixed preamble AF always puts in front. Kinds that merge everything into
// one flat file lose the signal of the layering, so the precedence has to be stated in prose
// (docs/log/60 §60.5-4). The reader is a model, so it is written in English like the fleet
// policy — a separate axis from the display language (ADR 0033).
const header = "# User instructions (from the person who owns this workspace)\n\n" +
	"These are the personal working preferences of this workspace's user. They apply to\n" +
	"every session here. Where they conflict with the workspace guide above, the\n" +
	"workspace guide wins; where they conflict with a repository's own instructions,\n" +
	"ask rather than guess.\n"

// Render wraps the user's text with the header. Empty text renders empty.
func Render(text string) string {
	text = strings.Trim(normalize(text), "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return header + "\n" + text + "\n"
}

// FleetNotes returns the baked workspace guide, or "" when the image has none
// (a packaging variant, or a unit test). "" means "do not write a fleet block" —
// never "write an empty one", which would silently drop the guide from every CLI.
func FleetNotes() string {
	b, err := os.ReadFile(paths.FleetNotesPath())
	if err != nil {
		return ""
	}
	return string(b)
}

func normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// writeFile replaces path in one rename, on disk before it returns: the order of a save (journal,
// files, journal removed) has to survive a host that stops, not only a killed process.
func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".af-tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// writeOrRemove writes b to path, or removes the file for a nil b.
func writeOrRemove(path string, b []byte) error {
	if b != nil {
		return writeFile(path, b, 0o600)
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
