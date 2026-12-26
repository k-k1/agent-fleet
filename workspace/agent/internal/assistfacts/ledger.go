package assistfacts

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// mark is what makes two sightings of a fact the same occurrence.
type mark struct {
	// State is what holds. A change of it is a new occurrence.
	State string `json:"state"`
	// Detail tells two occurrences of one state apart: the commit, the asking, the turn. "" is
	// "not known at this sighting" and is no difference, because the commit of a pull request is
	// known only while the cache holds it, which after a restart it does not.
	Detail string `json:"detail,omitempty"`
}

type entry struct {
	Source  string `json:"source"`
	Mark    mark   `json:"mark"`
	Version string `json:"version"`
	Since   string `json:"since"`
}

// Ledger remembers which occurrence each fact is. A fact that is no longer seen is forgotten, so
// the same state returning gets another version; that needs a record, because a fingerprint of the
// state alone is the same both times. Only the holder of Collector.turn
// uses it.
type Ledger struct {
	Path func() string
}

// NewLedger is the Agent's ledger.
func NewLedger() *Ledger {
	return &Ledger{Path: func() string { return filepath.Join(paths.AgentStateDir(), "assistant-facts", "ledger.json") }}
}

func (l *Ledger) load() (map[string]entry, error) {
	b, err := os.ReadFile(l.Path())
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]entry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the ledger of facts could not be read: %w", err)
	}
	var m map[string]entry
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		// Unlike a failed read this does not mend by itself. What was put aside comes back once.
		log.Printf("assistant facts: the ledger is damaged and starts over: %v", err)
		return map[string]entry{}, nil
	}
	for k, e := range m {
		if e.Source == "" || e.Mark.State == "" || e.Version == "" || e.Since == "" {
			delete(m, k) // seen again, it gets a whole entry
		}
	}
	return m, nil
}

// version fills Version and Since of facts and records them.
func (l *Ledger) version(facts []Fact, sources []Source, now time.Time) error {
	old, err := l.load()
	if err != nil {
		return err
	}
	next := make(map[string]entry, len(facts))
	changed := false
	for i := range facts {
		f := &facts[i]
		e, ok := old[f.Key]
		if ok && f.unsure {
			f.mark.State = e.Mark.State
		}
		switch {
		case !ok || e.Mark.State != f.mark.State || (e.Mark.Detail != "" && f.mark.Detail != "" && e.Mark.Detail != f.mark.Detail):
			e = entry{Source: f.source, Mark: f.mark, Version: newVersion(), Since: stamp(now)}
			changed = true
		case e.Mark.Detail == "" && f.mark.Detail != "":
			e.Mark.Detail = f.mark.Detail
			changed = true
		}
		f.Version, f.Since = e.Version, e.Since
		next[f.Key] = e
	}
	// What was not seen because it could not be read has not ended.
	unread, gaps := map[string]bool{}, map[string]bool{}
	for _, s := range sources {
		unread[s.Name] = !s.Read
		for _, g := range s.Gaps {
			gaps[g.Key] = true
		}
	}
	for k, e := range old {
		if _, seen := next[k]; seen {
			continue
		}
		if unread[e.Source] || gaps[k] {
			next[k] = e
			continue
		}
		changed = true
	}
	if !changed {
		return nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := fstore.WriteFileAtomicChecked(l.Path(), b, 0o600, nil); err != nil {
		return fmt.Errorf("the ledger of facts could not be written: %w", err)
	}
	return nil
}

func newVersion() string {
	var b [9]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
