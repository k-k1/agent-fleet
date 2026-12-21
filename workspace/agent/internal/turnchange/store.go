package turnchange

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Budgets for the two ends of a turn. The start delays the turn itself, so it gets the short one.
const (
	beginBudget  = 2 * time.Second
	finishBudget = 10 * time.Second
	// pause is how long a slot goes without comparisons after its working copy proved too slow or too
	// large, so that one that always is does not delay every turn.
	pause = 10 * time.Minute
)

// Turn is the stored result of one turn.
type Turn struct {
	Thread    string    `json:"thread"`
	Turn      string    `json:"turn"`
	Root      string    `json:"root"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	StartHead string    `json:"startHead,omitempty"`
	Comparison
}

// openTurn is a turn that has started and not ended.
type openTurn struct {
	Thread string   `json:"thread"`
	Turn   string   `json:"turn"`
	Base   Baseline `json:"base"`
}

// A slot has at most one open turn (<slot>.open.json) and a log of finished ones, a JSON line
// each (<slot>.jsonl). The log is appended to because it lives as long as the session does.
var openTurns = fstore.JSON[openTurn](paths.AgentStateDir, "turn-changes", ".open.json")

func logPath(slot string) string { return filepath.Join(openTurns.Dir(), slot+".jsonl") }

var (
	mu          sync.Mutex // the files above and the maps below; never held while git runs
	pausedUntil = map[string]time.Time{}
	// parsed is each slot's log as last read: the mirror asks for it on every poll.
	parsed = map[string]parsedLog{}
)

// parsedLog is identified by the file's size and mtime. The log only grows or is removed.
type parsedLog struct {
	size  int64
	mtime time.Time
	turns []Turn
}

// Start is a baseline taken for a turn whose id is not known yet.
type Start struct {
	slot string
	base Baseline
}

// Begin takes the baseline of slot's next turn. It drops a turn still open from before: its end
// was never seen, and reading it now would give it everything written since.
func Begin(ctx context.Context, slot, dir string) (*Start, error) {
	mu.Lock()
	err := openTurns.Delete(slot)
	paused := time.Now().Before(pausedUntil[slot])
	mu.Unlock()
	if err != nil {
		return nil, err
	}
	if paused {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, beginBudget)
	defer cancel()
	base, err := Take(ctx, dir)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTooManyChanges) {
			mu.Lock()
			pausedUntil[slot] = time.Now().Add(pause)
			mu.Unlock()
		}
		return nil, err
	}
	return &Start{slot: slot, base: base}, nil
}

// Bind stores the baseline under the turn the runtime started. A nil Start does nothing.
func (s *Start) Bind(thread, turn string) error {
	if s == nil || thread == "" || turn == "" {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	return openTurns.Write(s.slot, openTurn{Thread: thread, Turn: turn, Base: s.base})
}

// Finish compares and records the turn if it is the slot's open one, and does nothing otherwise.
// A comparison that fails leaves no record: "not compared" must not read as "changed nothing".
func Finish(ctx context.Context, slot, thread, turn string) error {
	mu.Lock()
	open, ok := openTurns.Read(slot)
	mu.Unlock()
	if !ok || open.Thread != thread || open.Turn != turn {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, finishBudget)
	defer cancel()
	c, cmpErr := Compare(ctx, open.Base)

	mu.Lock()
	defer mu.Unlock()
	// The slot may have been removed, or the turn finished by another call, in the meantime.
	if cur, ok := openTurns.Read(slot); !ok || cur.Thread != thread || cur.Turn != turn {
		return nil
	}
	// The turn is closed even when its record could not be written: comparing again on a later call
	// would count what was edited after the end.
	if cmpErr == nil {
		cmpErr = appendTurn(slot, Turn{
			Thread: thread, Turn: turn, Root: open.Base.Root,
			StartedAt: open.Base.At, EndedAt: time.Now(), StartHead: open.Base.Head, Comparison: c,
		})
	}
	return errors.Join(cmpErr, openTurns.Delete(slot))
}

// appendTurn starts the record on a line of its own, so that one cut short by a crash spoils only
// itself.
func appendTurn(slot string, t Turn) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath(slot), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(slices.Concat([]byte("\n"), b, []byte("\n")))
	return errors.Join(err, f.Close())
}

// Turns returns slot's finished turns, oldest first. The slice is shared: read it only.
func Turns(slot string) ([]Turn, error) {
	mu.Lock()
	defer mu.Unlock()
	fi, err := os.Stat(logPath(slot))
	if errors.Is(err, os.ErrNotExist) {
		delete(parsed, slot)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p, ok := parsed[slot]; ok && p.size == fi.Size() && p.mtime.Equal(fi.ModTime()) {
		return p.turns, nil
	}
	b, err := os.ReadFile(logPath(slot))
	if err != nil {
		return nil, err
	}
	var turns []Turn
	seen := map[[2]string]bool{}
	for line := range bytes.Lines(b) {
		var t Turn
		if json.Unmarshal(line, &t) != nil || t.Turn == "" {
			continue
		}
		// A crash between the append and the open turn's removal can finish a turn twice. The first
		// record is the one read at its end.
		if key := [2]string{t.Thread, t.Turn}; !seen[key] {
			seen[key] = true
			turns = append(turns, t)
		}
	}
	parsed[slot] = parsedLog{size: fi.Size(), mtime: fi.ModTime(), turns: turns}
	return turns, nil
}

// Remove drops everything stored for slot.
func Remove(slot string) error {
	mu.Lock()
	defer mu.Unlock()
	delete(pausedUntil, slot)
	delete(parsed, slot)
	err := os.Remove(logPath(slot))
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return errors.Join(err, openTurns.Delete(slot))
}
