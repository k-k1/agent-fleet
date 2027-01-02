package codex

import (
	"fmt"
	"os"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var _ agents.UsageSourcer = agentImpl{}

// UsageTurns excludes inherited events: they were charged to the source thread.
// The stamped and unstamped usage paths must agree on the local turn count.
// What was said before a reset is still the session's spend.
func (agentImpl) UsageTurns(m session.Meta) []transcript.Turn {
	slot := session.UUID(m.Dir, m.Name)
	cur := sids.Read(slot)
	past, _ := pastUsage(slot, left(slot, cur))
	td, _ := readThreadFresh(m, cur, false)
	return append(past, td.Turns...)
}

// TextTurns includes inherited messages so search sees the same conversation as the mirror.
// The conversations a reset left are searched too, numbered as the mirror numbers them.
func (a agentImpl) TextTurns(m session.Meta) []transcript.Turn {
	td, _ := readTranscript(m)
	return a.WithPast(m, td).Turns
}

// UsageSource implements agents.UsageSourcer: the rollout's path, size and mtime (found through
// the memoized rolloutPath), and local turns, reported not-ok when the shared parse could
// not be brought up to date and a cached one was served instead.
func (agentImpl) UsageSource(m session.Meta) (agents.UsageSource, bool) {
	slot := session.UUID(m.Dir, m.Name)
	cur := sids.Read(slot)
	p := rolloutPath(cur)
	// One reading of where the session is: the stamp and the turns are of the same threads.
	before := left(slot, cur)
	var past []string
	for _, t := range before {
		if lp := rolloutPath(t.ID); lp != "" {
			past = append(past, lp)
		}
	}
	// A thread just reset has no log yet, and what was said before it is still spend.
	if p == "" && len(past) == 0 {
		return agents.UsageSource{}, false
	}
	var stamp strings.Builder
	for _, f := range append(past, p) {
		if f == "" {
			continue
		}
		fi, err := os.Stat(f)
		if err != nil {
			return agents.UsageSource{}, false
		}
		fmt.Fprintf(&stamp, "%s\x00%d\x00%d", f, fi.Size(), fi.ModTime().UnixNano())
	}
	return agents.UsageSource{
		Stamp: stamp.String(),
		Turns: func() ([]transcript.Turn, bool) {
			turns, ok := pastUsage(slot, before)
			if p == "" {
				return turns, ok
			}
			td, fresh := readThreadFresh(m, cur, false)
			return append(turns, td.Turns...), ok && fresh
		},
	}, true
}
