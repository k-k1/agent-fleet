package codex

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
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

// spawnEntry is a remembered first line. While the file's identity, size and mtime are as they
// were it is served as it is; once any differs (an append, or a restore over the path, which may
// keep the inode) the whole first line is read again and compared by hash before it is trusted.
type spawnEntry struct {
	meta spawnMeta
	fi   os.FileInfo
	sum  [sha256.Size]byte // of the first line
}

var spawnMetas sync.Map // rollout path -> spawnEntry; only a complete first line is stored

type childSweep struct {
	at     time.Time
	stamps map[string]string // rollout path -> size and mtime when the sweep was taken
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
	f, _, err := openRegular(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rp := newRolloutParser()
	r := bufio.NewReaderSize(f, 256<<10)
	var readErr error
	start := 0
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
		if idx == 0 {
			// The boundary comes from the same read as the body, so a failure to read the first
			// line cannot leave the copied history counted.
			meta, ok := parseSpawnMeta(ln)
			if !ok {
				return nil, errors.New("codex subagent rollout has no session_meta first line: " + filepath.Base(p))
			}
			start = meta.start
		}
		if idx < start {
			ln = []byte("{}")
		}
		rp.feed(ln)
		idx++
	}
	if rp.next == 0 && readErr == nil {
		readErr = errors.New("codex subagent rollout has no complete first line yet: " + filepath.Base(p))
	}
	turns, _, _, _ := rp.snapshot(time.Time{})
	for i := range turns {
		turns[i].Sidechain = true
		turns[i].AnchorID = fmt.Sprintf("L%d", turns[i].Idx)
	}
	return turns, readErr
}

// openRegular opens a rollout without following a link and without waiting for a writer, and
// refuses anything but a regular file. The check is on the opened descriptor, so a path that was
// a file when it was listed and a named pipe when it is opened cannot hold the usage read.
//
// Only a descriptor that was read as something else is errNotRegular; a failure to read it at all
// is the error itself, which a caller may retry.
func openRegular(p string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) { // O_NOFOLLOW on a link
			return nil, nil, errNotRegular
		}
		return nil, nil, err
	}
	fi, err := statOpened(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, errNotRegular
	}
	return f, fi, nil
}

// statOpened is the stat of an opened rollout; tests make it fail once.
var statOpened = func(f *os.File) (os.FileInfo, error) { return f.Stat() }

var errNotRegular = errors.New("not a regular file")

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
//
// A sweep is memoized only when nothing it could have missed happened while it ran: the parent's
// rollout and the listing are read before the files are, and the listing is taken again after the
// stamps; a subagent created in between shows up in the second listing, one created later is an
// append to a rollout whose stamp was taken before. A directory that could not be read, or a
// rollout whose first line was not readable yet (codex is still creating it), also keeps the
// answer from being memoized: nothing watches what was missed. Otherwise the answer is returned
// but not kept.
func childRollouts(parentID, parentPath string) []string {
	root := filepath.Join(paths.HomeDir(), ".codex", "sessions")
	key := root + "\x00" + parentID
	childSweepsMu.Lock()
	s, ok := childSweeps[key]
	childSweepsMu.Unlock()
	if ok && s.current() {
		return s.paths
	}

	since := ""
	var from time.Time
	if at, err := time.Parse(stampLayout, rolloutStamp(parentPath)); err == nil {
		from = at.Add(-startedWithin)
		since = from.Format(stampLayout)
	}
	var out []string
	for range 3 {
		stamps := map[string]string{parentPath: fileStamp(parentPath)}
		listed, listedOK := listRollouts(root, from)
		var pending bool
		out, pending = descendants(parentID, parentPath, since, listed, stamps)
		again, againOK := listRollouts(root, from)
		if listedOK && againOK && !pending && slices.Equal(listed, again) {
			childSweepsMu.Lock()
			childSweeps[key] = childSweep{at: time.Now(), stamps: stamps, paths: out}
			childSweepsMu.Unlock()
			return out
		}
	}
	return out
}

// listDir is the directory read the sweep lists the sessions tree with; tests make it fail.
var listDir = os.ReadDir

// listRollouts lists the rollouts of the date directories that exist from the day of from on (all
// of them when from is zero), sorted. The present time is no bound: a machine clock that ran ahead
// leaves rollouts in directories of days that have not come yet. ok is false when a directory
// that exists could not be read, so the list may be short: filepath.Glob would drop that error
// and hand back a list that looks complete.
func listRollouts(root string, from time.Time) (all []string, ok bool) {
	ok = true
	floorY, floorM, floorD := "", "", ""
	if !from.IsZero() {
		floorY, floorM, floorD = from.Format("2006"), from.Format("2006/01"), from.Format("2006/01/02")
	}
	read := func(dir string) []os.DirEntry {
		ents, err := listDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			ok = false
		}
		return ents
	}
	for _, y := range read(root) {
		if !y.IsDir() || y.Name() < floorY {
			continue
		}
		for _, m := range read(filepath.Join(root, y.Name())) {
			if !m.IsDir() || y.Name()+"/"+m.Name() < floorM {
				continue
			}
			for _, d := range read(filepath.Join(root, y.Name(), m.Name())) {
				if !d.IsDir() || y.Name()+"/"+m.Name()+"/"+d.Name() < floorD {
					continue
				}
				dir := filepath.Join(root, y.Name(), m.Name(), d.Name())
				for _, f := range read(dir) {
					if n := f.Name(); strings.HasPrefix(n, "rollout-") && strings.HasSuffix(n, ".jsonl") {
						all = append(all, filepath.Join(dir, n))
					}
				}
			}
		}
	}
	sort.Strings(all)
	return all, ok
}

// descendants walks the parent→child links of the listed rollouts from parentID. The stamp of
// every file found is taken before its first line is read.
func descendants(parentID, parentPath, since string, listed []string, stamps map[string]string) (found []string, pending bool) {
	type kid struct {
		path  string
		mod   time.Time
		stamp string
	}
	byParent := map[string]map[string]kid{} // parent thread id -> child thread id -> newest file
	for _, p := range listed {
		if p == parentPath || rolloutStamp(p) < since {
			continue
		}
		stamp := fileStamp(p)
		meta, state := inspectSpawn(p)
		if state == spawnPending {
			pending = true
		}
		if state != spawnOK || meta.parent == "" {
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
			byParent[meta.parent][child] = kid{p, mod, stamp}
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
			stamps[k.path] = k.stamp
			queue = append(queue, child)
		}
	}
	sort.Strings(out)
	return out, pending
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

// spawnState is what looking at a rollout's first line came to.
type spawnState int

const (
	spawnOK      spawnState = iota // a session_meta, parsed
	spawnPending                   // not readable yet or just now: look again
	spawnForeign                   // not a regular file, or its first line is not a session_meta
)

// readSpawnMeta is inspectSpawn that reports whether the first line was read.
func readSpawnMeta(p string) (spawnMeta, bool) {
	meta, state := inspectSpawn(p)
	return meta, state == spawnOK
}

// inspectSpawn reads the first line of a rollout. Nothing is remembered unless it was read whole
// and is a session_meta.
func inspectSpawn(p string) (spawnMeta, spawnState) {
	f, fi, err := openRegular(p)
	if errors.Is(err, errNotRegular) {
		return spawnMeta{}, spawnForeign
	}
	if err != nil {
		return spawnMeta{}, spawnPending
	}
	defer f.Close()
	cached, have := spawnMetas.Load(p)
	if have {
		if e := cached.(spawnEntry); sameStat(e.fi, fi) {
			return e.meta, spawnOK
		}
	}
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return spawnMeta{}, spawnPending // no newline yet: the line may be partial
	}
	line = bytes.TrimSpace(line)
	sum := sha256.Sum256(line)
	if have {
		if e := cached.(spawnEntry); e.sum == sum {
			spawnMetas.Store(p, spawnEntry{meta: e.meta, fi: fi, sum: sum})
			return e.meta, spawnOK
		}
	}
	meta, ok := parseSpawnMeta(line)
	if !ok {
		return spawnMeta{}, spawnForeign
	}
	spawnMetas.Store(p, spawnEntry{meta: meta, fi: fi, sum: sum})
	return meta, spawnOK
}

func sameStat(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// parseSpawnMeta reads a session_meta line.
func parseSpawnMeta(line []byte) (spawnMeta, bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Start  *int            `json:"subagent_history_start_ordinal"`
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "session_meta" {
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
	return meta, true
}
