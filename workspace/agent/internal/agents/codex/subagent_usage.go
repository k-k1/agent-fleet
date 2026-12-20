package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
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

// childSweepTTL bounds how often one parent triggers a sweep of the sessions tree. ~/.codex lives
// on a network mount, and the usage reads that call SubagentLogs poll. A new subagent is picked
// up within one TTL.
var childSweepTTL = 10 * time.Second

// spawnMeta is what a rollout's first line says about where the thread came from. The line is
// written once when the file is created, so it is remembered by path for good.
type spawnMeta struct {
	id     string
	parent string // "" for a thread that is not a subagent
	// start is subagent_history_start_ordinal: the line index where the child's own events begin.
	// What precedes it is a copy of the parent's history, whose usage was charged to the parent.
	start int
}

var spawnMetas sync.Map // rollout path -> spawnMeta; only complete first lines are stored

type childSweep struct {
	at    time.Time
	paths []string
}

var (
	childSweepsMu sync.Mutex
	childSweeps   = map[string]childSweep{} // sessions root + "\x00" + parent id
)

// SubagentLogs implements agents.SubagentUsageReader: one group per child thread (descendants
// of a child included), each holding that thread's single rollout.
func (agentImpl) SubagentLogs(m session.Meta) [][]string {
	id := sids.Read(session.UUID(m.Dir, m.Name))
	parentPath := rolloutPath(id)
	if parentPath == "" || !spawnedAgent(parentPath) {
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

// SubagentTurns implements agents.SubagentUsageReader. A child holds only its own token_count
// events, but its file opens with a copy of the parent's history: that copy carries no usage of
// its own to count, and any it did carry is dropped, since the parent's rollout holds it.
func (agentImpl) SubagentTurns(paths []string) ([]transcript.Turn, error) {
	var out []transcript.Turn
	var firstErr error
	for _, p := range paths {
		var turns []transcript.Turn
		found, fresh := withRolloutFresh(p, "", func(rp *rolloutParser) {
			turns, _, _, _ = rp.snapshot(time.Time{})
		})
		if !found || !fresh {
			if firstErr == nil {
				firstErr = errors.New("codex subagent rollout could not be read: " + filepath.Base(p))
			}
		}
		meta, _ := readSpawnMeta(p)
		for i := range turns {
			turns[i].Sidechain = true
			if turns[i].Idx < meta.start {
				turns[i].InTok, turns[i].OutTok, turns[i].CacheRead, turns[i].CacheCreate = 0, 0, 0, 0
			}
		}
		out = append(out, turns...)
	}
	return out, firstErr
}

// spawnedAgent reports whether the parent's rollout ever called spawn_agent, so a session that
// never delegated does not cost a sweep of the sessions tree.
func spawnedAgent(parentPath string) bool {
	spawned := false
	withRollout(parentPath, "", func(p *rolloutParser) {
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

// childRollouts lists the rollouts of every descendant of parentID, oldest first. A child is
// created after its parent, so only files whose name timestamp is not earlier than the parent's
// are opened.
func childRollouts(parentID, parentPath string) []string {
	root := filepath.Join(paths.HomeDir(), ".codex", "sessions")
	key := root + "\x00" + parentID
	childSweepsMu.Lock()
	if s, ok := childSweeps[key]; ok && time.Since(s.at) < childSweepTTL {
		childSweepsMu.Unlock()
		return s.paths
	}
	childSweepsMu.Unlock()

	all, err := rolloutGlob(filepath.Join(root, "*", "*", "*", "rollout-*.jsonl"))
	if err != nil {
		return nil
	}
	since := rolloutStamp(parentPath)
	byParent := map[string][]string{} // parent thread id -> its children's paths
	for _, p := range all {
		if p == parentPath || rolloutStamp(p) < since {
			continue
		}
		meta, ok := readSpawnMeta(p)
		if !ok || meta.parent == "" {
			continue
		}
		byParent[meta.parent] = append(byParent[meta.parent], p)
	}
	var out []string
	seen := map[string]bool{parentID: true}
	queue := []string{parentID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, p := range byParent[id] {
			child := threadIDOfRollout(p)
			if child == "" || seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, p)
			queue = append(queue, child)
		}
	}
	sort.Strings(out)

	childSweepsMu.Lock()
	childSweeps[key] = childSweep{at: time.Now(), paths: out}
	childSweepsMu.Unlock()
	return out
}

// rolloutStamp is the creation timestamp in a rollout's file name, rollout-<stamp>-<id>.jsonl,
// which sorts as text. "" when the name does not have one.
func rolloutStamp(p string) string {
	name := strings.TrimPrefix(filepath.Base(p), "rollout-")
	if len(name) < len("2006-01-02T15-04-05") {
		return ""
	}
	return name[:len("2006-01-02T15-04-05")]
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

// readSpawnMeta reads the first line of a rollout. ok is false when the line is not there yet
// (codex is still creating the file) or not a session_meta; nothing is remembered then.
func readSpawnMeta(p string) (spawnMeta, bool) {
	if v, ok := spawnMetas.Load(p); ok {
		return v.(spawnMeta), true
	}
	f, err := os.Open(p)
	if err != nil {
		return spawnMeta{}, false
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return spawnMeta{}, false // no newline yet: the line may be partial
	}
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			ID     string          `json:"id"`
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
	meta := spawnMeta{id: ev.Payload.ID, parent: src.Subagent.ThreadSpawn.ParentThreadID}
	if ev.Payload.Start != nil {
		meta.start = *ev.Payload.Start
	}
	spawnMetas.Store(p, meta)
	return meta, true
}
