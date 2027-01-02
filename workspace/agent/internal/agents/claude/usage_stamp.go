package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var _ agents.UsageSourcer = agentImpl{}

// UsageSource implements agents.UsageSourcer. One jsonlPaths lookup serves both the stamp (path,
// size and mtime of every sibling UsageTurns can choose between) and the read, so the stamp
// describes the files the turns came from. A session with no transcript gets a source with no
// stamp and no turns, and costs no second search.
func (agentImpl) UsageSource(m session.Meta) (agents.UsageSource, bool) {
	slot := session.UUID(m.Dir, m.Name)
	live, segs := conversations(slot)
	paths := rawJSONLPathsIn(live, session.CWDForUUID(slot))
	var left []string
	for _, s := range segs {
		if p := s.path(); p != "" {
			left = append(left, p)
		}
	}
	// A conversation that was just reset has no log yet, and what was said before it is still spend.
	if len(paths) == 0 && len(left) == 0 {
		return agents.UsageSource{Turns: func() ([]transcript.Turn, bool) { return nil, true }}, true
	}
	type file struct {
		path string
		mod  time.Time
	}
	files := make([]file, 0, len(paths))
	var sb strings.Builder
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return agents.UsageSource{}, false // a stale memo entry: let the plain read search again
		}
		files = append(files, file{p, fi.ModTime()})
		fmt.Fprintf(&sb, "%s\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano())
	}
	// Attribution is part of what the rows are made from: a switch changes it without touching
	// the transcript, and a stamp that ignored it would keep rows filed under the old route.
	cur, routeOK := withCurrentRoute(m)
	if !routeOK {
		return agents.UsageSource{}, false
	}
	if b, err := json.Marshal([]any{cur.Route, cur.RouteSwitches}); err == nil {
		sb.Write(b)
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	// What was said before a reset is still the session's spend, and what of it the ledger had not
	// folded is counted from here.
	for _, p := range left {
		fi, err := os.Stat(p)
		if err != nil {
			return agents.UsageSource{}, false
		}
		fmt.Fprintf(&sb, "%s\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano())
	}
	ordered := make([]string, len(files))
	for i, f := range files {
		ordered[i] = f.path
	}
	return agents.UsageSource{
		Stamp: sb.String(),
		Turns: func() ([]transcript.Turn, bool) {
			lines, _, ok := readConversation(ordered, false)
			turns, routed := stampRouteChecked(m, CollectUsageTurns(withLeftLines(left, lines)))
			return turns, ok && routed
		},
	}, true
}

// withLeftLines is the lines of the left logs and of the current conversation, merged by time; a
// line two of them hold counts once.
func withLeftLines(left []string, current [][]byte) [][]byte {
	if len(left) == 0 {
		return current
	}
	copies := make([][][]byte, 0, len(left)+1)
	for _, p := range left {
		copies = append(copies, readJSONLLines(p))
	}
	return mergeCopies(append(copies, current))
}
