package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// A codex subagent (spawn_agent) is a thread of its own with a rollout of its own, and its
// token_count totals start from zero. The parent's total_token_usage never includes it
// (measured on codex-cli 0.179.0: a parent that ended at 226,979 tokens had a child that spent
// another 114,990; the parent's last_token_usage values summed to exactly its own total). A
// usage figure that reads only the session's rollout leaves every subagent out of the usage view
// and of the per-session budget, so codex implements agents.SubagentUsageReader.
//
// The child's first line is a session_meta whose source names the parent:
//
//	{"subagent":{"thread_spawn":{"parent_thread_id":"<uuid>","depth":1,...}}}
//
// The parent's own rollout does not name the child (spawn_agent answers only a task path), so the
// children are found by reading the first line of the rollouts created after the parent.

var _ agents.SubagentUsageReader = agentImpl{}

// childSweepTTL is the longest a sweep's answer is reused. A sweep is also dropped as soon as the
// rollout of the parent, or of any child it found, changes: a new subagent always shows up as an
// append to its parent's rollout, so the TTL only bounds how long an answer is trusted when
// nothing was appended. The sessions tree is on a network mount and the usage reads that call
// SubagentLogs poll.
var childSweepTTL = 10 * time.Second

// startedWithin is how far a child's file name may be earlier than its parent's. File names carry
// the local time of creation, which can step back (daylight saving, a clock correction), so the
// name only narrows the candidates; the parent id in the child's first line decides.
const startedWithin = 24 * time.Hour

const stampLayout = "2006-01-02T15-04-05"

// spawnMeta is what a rollout's first line says about where the thread came from.
type spawnMeta struct {
	parent string // "" for a thread that is not a subagent
	// start is subagent_history_start_ordinal: the line index where the child's own events begin.
	// What precedes it is a copy of the parent's history, whose usage was charged to the parent.
	start int
}

// spawnEntry is a remembered first line, valid while the file still starts with the same bytes.
// The file's identity is not enough: a restore that overwrites a rollout in place keeps its inode,
// and a deleted one's inode is reused at once.
type spawnEntry struct {
	meta spawnMeta
	head []byte // the first bytes of the line, at most spawnHeadLen
}

const spawnHeadLen = 256

var spawnMetas sync.Map // rollout path -> spawnEntry; only a complete first line is stored

type childSweep struct {
	at     time.Time
	stamps map[string]string // rollout path -> size and mtime when the sweep ran
	paths  []string
}

var (
	childSweepsMu sync.Mutex
	childSweeps   = map[string]childSweep{} // sessions root + "\x00" + parent id
)

// SubagentLogs implements agents.SubagentUsageReader: one group per child thread (descendants
// of a child included), each holding that thread's rollout.
func (agentImpl) SubagentLogs(m session.Meta) [][]string {
	slot := session.UUID(m.Dir, m.Name)
	id := sids.Read(slot)
	parentPath := rolloutPath(id)
	if parentPath == "" || !spawnedAgent(parentPath, slot) {
		return nil
	}
	var out [][]string
	for _, p := range childRollouts(id, parentPath) {
		out = append(out, []string{p})
	}
	return out
}

// SubagentID implements agents.SubagentUsageReader: the child's thread id, which its file name
// ends with and which survives a move of the sessions directory.
func (agentImpl) SubagentID(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return threadIDOfRollout(paths[0])
}

// SubagentTurns implements agents.SubagentUsageReader. A child's file opens with a copy of the
// parent's history, up to subagent_history_start_ordinal: that part is fed to the parse as blank
// lines, so it neither counts as turns nor lends its assistant turns to a usage event of the
// child's (the shared parse attaches a token_count to the latest assistant turn). The parse is
// the child's own and is not cached with the chat's: a read that fails midway returns an error
// along with the turns before it, which the fold uses without recording it as complete.
//
// Every assistant turn gets an id of its own from its line number. Turns that share a task id
// would otherwise be read by the ledger as one turn that grew, which loses the usage of the part
// after a compaction that happens inside a task.
func (agentImpl) SubagentTurns(paths []string) ([]transcript.Turn, error) {
	var out []transcript.Turn
	var firstErr error
	for _, p := range paths {
		turns, err := readChildTurns(p)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		out = append(out, turns...)
	}
	return out, firstErr
}

func readChildTurns(p string) ([]transcript.Turn, error) {
	meta, _ := readSpawnMeta(p)
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rp := newRolloutParser()
	r := bufio.NewReaderSize(f, 256<<10)
	var readErr error
	for idx := 0; ; {
		ln, err := r.ReadBytes('\n')
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break // io.EOF with a partial line: left for the next read
		}
		if ln = bytes.TrimSpace(ln); len(ln) == 0 {
			continue
		}
		if idx < meta.start {
			ln = []byte("{}")
		}
		rp.feed(ln)
		idx++
	}
	turns, _, _, _ := rp.snapshot(time.Time{})
	for i := range turns {
		turns[i].Sidechain = true
		turns[i].AnchorID = fmt.Sprintf("L%d", turns[i].Idx)
	}
	return turns, readErr
}

// spawnedAgent reports whether the parent's rollout ever called spawn_agent, so a session that
// never delegated does not cost a sweep of the sessions tree. It reads through the chat's shared
// parse, which persists the images of a view_image result as it folds new lines in, so it must be
// given the session's slot: with none, the lines it consumed would never be persisted.
func spawnedAgent(parentPath, slot string) bool {
	spawned := false
	withRollout(parentPath, slot, func(p *rolloutParser) {
		for _, t := range p.turns {
			for _, part := range t.Parts {
				if part.Kind == "delegation" && strings.HasSuffix(part.Tool, "spawn_agent") {
					spawned = true
					return
				}
			}
		}
	})
	return spawned
}

// fileStamp is what a rollout's size and mtime say about whether it changed.
func fileStamp(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%d/%d", fi.Size(), fi.ModTime().UnixNano())
}

func (s childSweep) current() bool {
	if time.Since(s.at) >= childSweepTTL {
		return false
	}
	for p, st := range s.stamps {
		if fileStamp(p) != st {
			return false
		}
	}
	return true
}

// childRollouts lists the rollout of every descendant of parentID, oldest name first. Only
// regular files created no earlier than a day before the parent are opened. When one thread id
// has more than one file, the newest wins, the way rolloutPath picks a parent's.
func childRollouts(parentID, parentPath string) []string {
	root := filepath.Join(paths.HomeDir(), ".codex", "sessions")
	key := root + "\x00" + parentID
	childSweepsMu.Lock()
	s, ok := childSweeps[key]
	childSweepsMu.Unlock()
	if ok && s.current() {
		return s.paths
	}

	all, err := rolloutGlob(filepath.Join(root, "*", "*", "*", "rollout-*.jsonl"))
	if err != nil {
		return nil
	}
	since := ""
	if at, err := time.Parse(stampLayout, rolloutStamp(parentPath)); err == nil {
		since = at.Add(-startedWithin).Format(stampLayout)
	}
	// Stamps are taken before the files are read, so an append after that reads as a change.
	stamps := map[string]string{parentPath: fileStamp(parentPath)}
	type kid struct {
		path string
		mod  time.Time
	}
	byParent := map[string]map[string]kid{} // parent thread id -> child thread id -> newest file
	for _, p := range all {
		if p == parentPath || rolloutStamp(p) < since {
			continue
		}
		meta, ok := readSpawnMeta(p)
		if !ok || meta.parent == "" {
			continue
		}
		child := threadIDOfRollout(p)
		if child == "" {
			continue
		}
		var mod time.Time
		if fi, err := os.Stat(p); err == nil {
			mod = fi.ModTime()
		}
		if byParent[meta.parent] == nil {
			byParent[meta.parent] = map[string]kid{}
		}
		if old, dup := byParent[meta.parent][child]; !dup || mod.After(old.mod) {
			byParent[meta.parent][child] = kid{p, mod}
		}
	}
	var out []string
	seen := map[string]bool{parentID: true}
	queue := []string{parentID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for child, k := range byParent[id] {
			if seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, k.path)
			stamps[k.path] = fileStamp(k.path)
			queue = append(queue, child)
		}
	}
	sort.Strings(out)

	childSweepsMu.Lock()
	childSweeps[key] = childSweep{at: time.Now(), stamps: stamps, paths: out}
	childSweepsMu.Unlock()
	return out
}

// rolloutStamp is the creation timestamp in a rollout's file name, rollout-<stamp>-<id>.jsonl,
// which sorts as text. "" when the name does not have one.
func rolloutStamp(p string) string {
	name := strings.TrimPrefix(filepath.Base(p), "rollout-")
	if len(name) < len(stampLayout) {
		return ""
	}
	return name[:len(stampLayout)]
}

// threadIDOfRollout is the uuid a rollout's file name ends with.
func threadIDOfRollout(p string) string {
	name := strings.TrimSuffix(filepath.Base(p), ".jsonl")
	if len(name) < 36 {
		return ""
	}
	if id := name[len(name)-36:]; historyThreadID.MatchString(id) {
		return id
	}
	return ""
}

// readSpawnMeta reads the first line of a rollout. ok is false when the path is not a regular
// file (a named pipe with no writer would block the open for good), or the line is not there
// yet (codex is still creating the file) or not a session_meta; nothing is remembered then.
func readSpawnMeta(p string) (spawnMeta, bool) {
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return spawnMeta{}, false
	}
	f, err := os.Open(p)
	if err != nil {
		return spawnMeta{}, false
	}
	defer f.Close()
	if v, ok := spawnMetas.Load(p); ok {
		e := v.(spawnEntry)
		head := make([]byte, len(e.head))
		if n, _ := f.ReadAt(head, 0); n == len(head) && bytes.Equal(head, e.head) {
			return e.meta, true
		}
	}
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return spawnMeta{}, false // no newline yet: the line may be partial
	}
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Start  *int            `json:"subagent_history_start_ordinal"`
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &ev) != nil || ev.Type != "session_meta" {
		return spawnMeta{}, false
	}
	// source is the string "vscode" / "cli" for a top-level thread and an object for a subagent.
	var src struct {
		Subagent struct {
			ThreadSpawn struct {
				ParentThreadID string `json:"parent_thread_id"`
			} `json:"thread_spawn"`
		} `json:"subagent"`
	}
	_ = json.Unmarshal(ev.Payload.Source, &src)
	meta := spawnMeta{parent: src.Subagent.ThreadSpawn.ParentThreadID}
	if ev.Payload.Start != nil {
		meta.start = *ev.Payload.Start
	}
	spawnMetas.Store(p, spawnEntry{meta: meta, head: bytes.Clone(line[:min(len(line), spawnHeadLen)])})
	return meta, true
}
