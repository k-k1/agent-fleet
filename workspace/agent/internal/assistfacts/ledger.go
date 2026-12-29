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
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// mark is what makes two sightings of a fact the same occurrence.
type mark struct {
	// State is what holds, the reasons joined by commas. A change of it is a new occurrence.
	State string `json:"state"`
	// Detail tells two occurrences of one state apart: the commit, the asking, the turn. "" is
	// "not known at this sighting" and is no difference, because the commit of a pull request is
	// known only while the cache holds it, which after a restart it does not.
	Detail string `json:"detail,omitempty"`
	// Of is the subject's own id where the key is only its place: a folder can hold another clone
	// later. "" is "not known", as for Detail.
	Of string `json:"of,omitempty"`
	// Held are earlier reasons no read has judged since.
	Held string `json:"held,omitempty"`
	// At is when the subject was read, where the source can hand out an older read after a newer one
	// (the pull request links of several sessions); "" elsewhere.
	At string `json:"at,omitempty"`
}

// readKept is how long the time of a read outlives its subject, from when that was first missed: the read
// of a merged pull request is old already, because nothing reads it again. A link that comes back
// later is told as last seen, with its gap.
const readKept = 30 * 24 * time.Hour

// before reports that m is of an older read than the one recorded as old.
func (m mark) before(old mark) bool {
	at, err := time.Parse(time.RFC3339, m.At)
	held, err2 := time.Parse(time.RFC3339, old.At)
	return err == nil && err2 == nil && at.Before(held)
}

// follow reports whether a fact seen as m, of which unknown could not be judged, is the occurrence
// recorded as old, and answers the mark to record for it. A reason that is missing now has ended
// only if it was judged; until then it is held, through a new occurrence too, so that it is no news
// when it can be read again. Another commit or another clone starts over.
func (old mark) follow(m mark, unknown []string) (keep mark, same bool) {
	keep, same = old, true
	for _, x := range []struct {
		held *string
		seen string
	}{{&keep.Detail, m.Detail}, {&keep.Of, m.Of}} {
		if x.seen == "" {
			continue
		}
		if *x.held != "" && *x.held != x.seen {
			return m, false
		}
		*x.held = x.seen
	}
	had, held, has := split(old.State), split(old.Held), split(m.State)
	for _, r := range has {
		if !slices.Contains(had, r) && !slices.Contains(held, r) {
			same = false
		}
	}
	var hold []string
	for _, r := range append(slices.Clone(had), held...) {
		switch {
		case slices.Contains(has, r):
		case slices.Contains(unknown, r):
			hold = append(hold, r)
		default:
			same = false
		}
	}
	keep.State, keep.Held, keep.At = m.State, join(hold), m.At
	return keep, same
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

type entry struct {
	Source  string `json:"source"`
	Mark    mark   `json:"mark"`
	Version string `json:"version"`
	Since   string `json:"since"`
	// Gone is when the subject was first missed, "" while it is there (readKept).
	Gone string `json:"gone,omitempty"`
}

// Ledger remembers which occurrence each fact is. A fact that is no longer seen is forgotten, so
// the same state returning gets another version; that needs a record, because a fingerprint of the
// state alone is the same both times. Only the holder of Collector.turn
// uses it, under lock.
type Ledger struct {
	Path func() string
	// Seed is the ledger of an Agent from before the lock, read once while there is none at Path. Such
	// an Agent can still write while a deployment rolls, so the two do not share a file.
	Seed func() string
}

// NewLedger is the Agent's ledger.
func NewLedger() *Ledger {
	in := func(name string) func() string {
		return func() string { return filepath.Join(paths.AgentStateDir(), "assistant-facts", name) }
	}
	return &Ledger{Path: in("versions.json"), Seed: in("ledger.json")}
}

// lock keeps a second Agent, which shares the ledger while a deployment rolls, from collecting. Both
// would give one occurrence different versions, or the older read would take the ledger back.
func (l *Ledger) lock() (unlock func(), err error) {
	if unlock, err = fstore.Lock(l.Path() + ".lock"); err != nil {
		return nil, fmt.Errorf("the ledger of facts could not be locked: %w", err)
	}
	return unlock, nil
}

func (l *Ledger) load() (map[string]entry, error) {
	b, err := os.ReadFile(l.Path())
	if errors.Is(err, fs.ErrNotExist) && l.Seed != nil {
		b, err = os.ReadFile(l.Seed())
	}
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
		if e.Source == "" || e.Mark.State+e.Mark.Held+e.Mark.At == "" || e.Version == "" || e.Since == "" {
			delete(m, k) // seen again, it gets a whole entry
		}
	}
	return m, nil
}

// Over reports that the occurrence version of key has ended, after which no fact has it again. One
// whose source could not be read has not.
func (l *Ledger) Over(key, version string) bool {
	m, err := l.load()
	if err != nil {
		return false
	}
	e, ok := m[key]
	return !ok || e.Version != version || e.Gone != ""
}

// version fills Version and Since of facts and records them. A fact without reasons is no fact to
// tell: it says what was judged of its subject. One of an older read than the ledger has seen is
// marked superseded and changes nothing.
func (l *Ledger) version(facts []Fact, sources []Source, now time.Time) error {
	old, err := l.load()
	if err != nil {
		return err
	}
	next, told := make(map[string]entry, len(facts)), map[string]bool{}
	// Written at once when there is none, also without a change: until then the seed is read again,
	// with what the earlier Agent wrote to it since.
	_, err = os.Stat(l.Path())
	changed := l.Seed != nil && errors.Is(err, fs.ErrNotExist)
	for i := range facts {
		f := &facts[i]
		e, ok := old[f.Key]
		told[f.Key] = true
		if e.Gone != "" {
			e.Gone, changed = "", true
		}
		if ok && f.mark.before(e.Mark) {
			f.superseded = true
			next[f.Key] = e
			continue
		}
		m, same := f.mark, false
		if ok {
			m, same = e.Mark.follow(f.mark, f.unknown)
		}
		if m.State+m.Held+m.At == "" {
			changed = changed || ok
			continue
		}
		if !same {
			e = entry{Source: f.source, Version: newVersion(), Since: stamp(now)}
		}
		if !same || e.Mark != m {
			e.Mark = m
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
		if told[k] {
			continue
		}
		if unread[e.Source] || gaps[k] {
			next[k] = e
			continue
		}
		// The occurrence is over. The time of its read stays, because a session that comes back from the
		// archive brings the links it left with.
		was := e
		e.Mark = mark{At: e.Mark.At}
		if e.Gone == "" {
			e.Gone = stamp(now)
		}
		if gone, err := time.Parse(time.RFC3339, e.Gone); err == nil && e.Mark.At != "" && now.Sub(gone) < readKept {
			changed = changed || e != was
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
