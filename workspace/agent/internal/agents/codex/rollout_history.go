package codex

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"regexp"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Paginated forks store only new events. The byte offset is local to the
// referenced file, while ordinals count from the root of the conversation.
type historyBase struct {
	ThreadID   string `json:"thread_id"`
	EndOrdinal int    `json:"end_ordinal_exclusive"`
	EndOffset  int64  `json:"end_byte_offset"`
}

type rolloutHistory struct {
	turns   []transcript.Turn
	turnIDs []string
}

var historyThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// inherited runs under the child's rollout lock. Cache only a complete,
// immutable prefix. Never acquire a second rollout lock or read a parent's
// live tail: it can contain turns that the user forked away from.
func (p *rolloutParser) inherited(slot string) (rolloutHistory, bool) {
	if p.base == nil {
		return rolloutHistory{}, true
	}
	if p.prefix == nil {
		var h rolloutHistory
		if !h.load(p.base, map[string]bool{p.threadID: true}) {
			return rolloutHistory{}, false
		}
		persistViewImages(h.turns, slot)
		p.prefix = &h
	}
	return *p.prefix, true
}

// Each segment has its own parser so pending questions, lifecycle events,
// tool calls and token updates cannot cross the fork boundary.
func (h *rolloutHistory) load(base *historyBase, seen map[string]bool) bool {
	const maxDepth = 64
	id := base.ThreadID
	if len(seen) > maxDepth || seen[id] || !historyThreadID.MatchString(id) {
		return false
	}
	if base.EndOffset <= 0 || base.EndOrdinal <= 0 {
		return false
	}
	seen[id] = true
	f, err := os.Open(rolloutPath(id))
	if err != nil {
		return false
	}
	defer f.Close()
	// Avoid parsing a large, incomplete parent on every poll.
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() < base.EndOffset {
		return false
	}
	limit := &io.LimitedReader{R: f, N: base.EndOffset}
	r := bufio.NewReaderSize(limit, 256<<10)
	part := newRolloutParser()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A truncated file or an offset inside a line is not a valid prefix.
			if err != io.EOF || limit.N != 0 || len(line) != 0 {
				return false
			}
			break
		}
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		part.feed(line)
		if part.next != 1 {
			continue
		}
		if part.threadID != id {
			return false
		}
		if part.base != nil {
			if part.base.EndOrdinal >= base.EndOrdinal || !h.load(part.base, seen) {
				return false
			}
			part.next += part.base.EndOrdinal
		}
	}
	if part.next != base.EndOrdinal {
		return false
	}
	h.turns = append(h.turns, part.turns...)
	h.turnIDs = append(h.turnIDs, part.turnIDs...)
	return true
}
