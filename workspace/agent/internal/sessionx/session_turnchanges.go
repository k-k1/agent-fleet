package sessionx

// Files the working copy says a turn changed (transcript.TurnChange), laid over the ones the
// transcript names. The overlay is rebuilt on every call and never folded into the cache: a
// comparison is recorded after its turn ends, so it can arrive when that turn is already folded,
// and before the turn's last transcript line.

import (
	"path/filepath"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Bounds on what one response carries of turnChanges. A turn past its own is marked partial;
// past the total the oldest turns are left out of it, and only the session's file list has theirs.
const (
	maxTurnChangeFiles  = 200
	maxTurnChangesTotal = 5000
)

// turnFile is one file (resolved absolute path) in one of the agent's turns.
type turnFile struct{ turn, abs string }

// turnChangeWire is one turn's entry of `turnChanges` in /messages: the files it changed that no
// edit call of the same turn names. The Console finds the turn by Turn.AnchorID.
type turnChangeWire struct {
	Turn    string               `json:"turn"`
	Files   []turnChangeFileWire `json:"files,omitempty"`
	Partial bool                 `json:"partial,omitempty"` // files may be missing
}

type turnChangeFileWire struct {
	Path string `json:"path"` // as FileTouch.Path
	Verb string `json:"verb"`
}

// overlayTurnChanges folds changes (oldest first) into e's rows and returns the per-turn lists.
//
// A file the same turn's transcript names is one change, not two: the row keeps its count and its
// +/-, and takes only the verb, because the comparison saw what the file was when the turn ended.
func overlayTurnChanges(e *fileAggEntry, changes []transcript.TurnChange, lastIdx map[string]int, roots fileRoots) []turnChangeWire {
	if len(changes) == 0 {
		return nil
	}
	fresh := map[string]*transcript.FileTouch{}
	var order []string
	top := map[string]string{} // Root → resolved, once per call even for a copy that is gone
	turns := make([]turnChangeWire, 0, len(changes))
	for _, c := range changes {
		root, ok := top[c.Root]
		if !ok {
			root = resolvedRoot(c.Root)
			top[c.Root] = root
		}
		// The transcript's own format, because rows are ordered by comparing the strings.
		ts := c.EndedAt.UTC().Format("2006-01-02T15:04:05.000Z")
		if c.EndedAt.IsZero() {
			ts = ""
		}
		wire := turnChangeWire{Turn: c.Turn, Partial: c.Partial}
		for _, f := range c.Files {
			// git does not descend through a symlinked directory, so root is all there is to resolve.
			abs := filepath.Join(root, filepath.FromSlash(f.Path))
			named := e.named[turnFile{c.Turn, abs}]
			row := e.acc[abs]
			if row == nil {
				row = fresh[abs]
			}
			if row == nil {
				repo, rel := repoRelOf(abs, roots.repos)
				row = &transcript.FileTouch{Path: browsePathOf(abs, abs, roots), Repo: repo, Rel: rel, Compared: true}
				fresh[abs] = row
				order = append(order, abs)
			}
			if !named {
				row.Count++
				row.Sidechain = false // who made this one is not known
				if len(wire.Files) < maxTurnChangeFiles {
					wire.Files = append(wire.Files, turnChangeFileWire{Path: row.Path, Verb: f.Verb})
				} else {
					wire.Partial = true
				}
			}
			if !laterThan(row.LastTS, ts) {
				row.Verb = f.Verb
				if !named {
					row.LastTS, row.LastIdx = ts, lastIdx[c.Turn]
				}
			}
		}
		if len(wire.Files) > 0 || wire.Partial {
			turns = append(turns, wire)
		}
	}
	// The newest first: they are the ones to keep when the list is full.
	slices.SortStableFunc(order, func(a, b string) int {
		switch ta, tb := fresh[a].LastTS, fresh[b].LastTS; {
		case ta > tb:
			return -1
		case ta < tb:
			return 1
		}
		return 0
	})
	for _, abs := range order[:min(len(order), max(0, maxTrackedFiles-len(e.acc)))] {
		e.acc[abs] = fresh[abs]
		e.order = append(e.order, abs)
	}
	return newestTurnChanges(turns)
}

// newestTurnChanges drops the oldest turns once the files of the later ones fill the total.
func newestTurnChanges(turns []turnChangeWire) []turnChangeWire {
	total := 0
	for i := len(turns) - 1; i >= 0; i-- {
		if total += len(turns[i].Files); total > maxTurnChangesTotal {
			return turns[i+1:]
		}
	}
	return turns
}

// laterThan compares two transcript timestamps, which may differ in precision.
func laterThan(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA != nil || errB != nil {
		return a > b
	}
	return ta.After(tb)
}

// lastTurnIdx is the transcript index each of the agent's turns ends at.
func lastTurnIdx(all []transcript.Turn) map[string]int {
	last := map[string]int{}
	for _, t := range all {
		if t.AnchorID != "" {
			last[t.AnchorID] = t.Idx
		}
	}
	return last
}
