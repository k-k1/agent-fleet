package codex

import (
	"bufio"
	"bytes"
	"io"
	"maps"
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
	turns      []transcript.Turn
	turnIDs    []string
	askReplies map[askRef]string // a call's questions can be answered on both sides of a fork
}

var historyThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var openHistoryRollout = os.Open

// A bad ordinal can cost a full parse before it fails. Remember every
// file involved so a repaired ancestor anywhere in the chain gets a retry.
type historyFiles map[string]os.FileInfo

func (files historyFiles) unchanged() bool {
	for id, old := range files {
		fi, err := os.Stat(rolloutPath(id))
		if err != nil || !os.SameFile(old, fi) || fi.Size() != old.Size() || !fi.ModTime().Equal(old.ModTime()) {
			return false
		}
	}
	return len(files) != 0
}

// inherited runs under the child's rollout lock. Cache only a complete,
// immutable prefix. Never acquire a second rollout lock or read a parent's
// live tail: it can contain turns that the user forked away from.
func (p *rolloutParser) inherited(slot string) (rolloutHistory, bool) {
	if p.base == nil {
		return rolloutHistory{}, true
	}
	if p.prefix == nil {
		if p.invalidBase.unchanged() {
			return rolloutHistory{}, false
		}
		var h rolloutHistory
		files := historyFiles{p.threadID: nil} // include the child in cycle detection
		if !h.load(p.base, files) {
			delete(files, p.threadID)
			p.invalidBase = files
			return rolloutHistory{}, false
		}
		p.invalidBase = nil
		persistViewImages(h.turns, slot)
		p.prefix = &h
	}
	return *p.prefix, true
}

// Each segment has its own parser so pending questions, lifecycle events,
// tool calls and token updates cannot cross the fork boundary.
func (h *rolloutHistory) load(base *historyBase, files historyFiles) bool {
	const maxDepth = 64
	id := base.ThreadID
	if _, seen := files[id]; len(files) > maxDepth || seen || !historyThreadID.MatchString(id) {
		return false
	}
	if base.EndOffset <= 0 || base.EndOrdinal <= 0 {
		return false
	}
	f, err := openHistoryRollout(rolloutPath(id))
	if err != nil {
		clear(files) // Missing files and transient I/O failures must retry on the next poll.
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		clear(files)
		return false
	}
	files[id] = fi
	if !fi.Mode().IsRegular() || fi.Size() < base.EndOffset {
		return false
	}
	limit := &io.LimitedReader{R: f, N: base.EndOffset}
	r := bufio.NewReaderSize(limit, 256<<10)
	part := newRolloutParser()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A truncated file or an offset inside a line is not a valid prefix.
			if err != io.EOF {
				clear(files)
				return false
			}
			if limit.N != 0 || len(line) != 0 {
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
			if part.base.EndOrdinal >= base.EndOrdinal || !h.load(part.base, files) {
				return false
			}
			part.next += part.base.EndOrdinal
		}
	}
	if part.next != base.EndOrdinal {
		return false
	}
	h.turns = append(h.turns, part.turns...)
	part.prefix = h
	part.fillAskAnswers(h.turns)
	if h.askReplies == nil {
		h.askReplies = map[askRef]string{}
	}
	maps.Copy(h.askReplies, part.askReplies)
	h.turnIDs = append(h.turnIDs, part.turnIDs...)
	return true
}
