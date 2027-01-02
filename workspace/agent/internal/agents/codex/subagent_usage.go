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
	"sync/atomic"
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

// spawnEntry is a remembered first line. While the file's identity, size, mtime and ctime are as
// they were it is served as it is; once any differs (an append, or a restore over the path, which
// may keep the inode) the whole first line is read again and compared by hash before it is trusted.
type spawnEntry struct {
	meta spawnMeta
	fi   os.FileInfo
	sum  [sha256.Size]byte // of the first line
	used time.Time         // last time a sweep asked for this path; see pruneSpawnMetas
}

var spawnMetas sync.Map // rollout path -> spawnEntry; only a complete first line is stored

const (
	// spawnMetaIdle is how long an entry may go unasked before a prune drops it: a rollout that
	// no sweep lists any more (archived, deleted, a finished session's) would otherwise stay for
	// the life of the Agent.
	spawnMetaIdle = time.Hour
	// spawnMetaTouch bounds how often a hit rewrites its entry to note the use.
	spawnMetaTouch = time.Minute
	// spawnMetaPruneEvery bounds how often a sweep walks the whole map.
	spawnMetaPruneEvery = 10 * time.Minute
)

var spawnMetasPrunedAt atomic.Int64 // unix nanoseconds of the last prune

// childSweep is one memoized answer: the groups SubagentLogs returns, one per child thread.
type childSweep struct {
	at     time.Time
	stamps map[string]string // rollout path -> size and mtime when the sweep was taken
	groups [][]string
}

// childFlight is a sweep in progress for one key; done is closed when it ends.
type childFlight struct{ done chan struct{} }

var (
	childSweepsMu sync.Mutex
	childSweeps   = map[string]childSweep{}   // sessions root + "\x00" + parent id
	childFlights  = map[string]*childFlight{} // the same keys, while a sweep is running
)

// SubagentLogs implements agents.SubagentUsageReader: one group per child thread (descendants
// of a child included), each holding that thread's rollout.
func (agentImpl) SubagentLogs(m session.Meta) [][]string {
	slot := session.UUID(m.Dir, m.Name)
	id := sids.Read(slot)
	ids := []string{id}
	for _, t := range left(slot, id) {
		ids = append(ids, t.ID)
	}
	var out [][]string
	for _, id := range ids {
		if parentPath := rolloutPath(id); parentPath != "" && spawnedAgent(parentPath, slot) {
			out = append(out, cloneGroups(childRollouts(id, parentPath))...)
		}
	}
	return out
}

// cloneGroups copies what the memo holds, so a caller that sorts or edits its answer cannot
// change the next one.
func cloneGroups(groups [][]string) [][]string {
	out := make([][]string, len(groups))
	for i, g := range groups {
		out[i] = slices.Clone(g)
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
// Several files of one thread are copies of one agent: the lines they share are counted once (see
// mergeChildCopies), and a line that any copy's ordinal puts in the parent's history is blanked in
// all of them (see blankHistory). One unreadable copy does not hide the others.
//
// Every assistant turn gets an id of its own from its line number. Turns that share a task id
// would otherwise be read by the ledger as one turn that grew, which loses the usage of the part
// after a compaction that happens inside a task.
func (agentImpl) SubagentTurns(paths []string) ([]transcript.Turn, error) {
	rp := newRolloutParser()
	var readErr error
	if len(paths) == 1 {
		// Nothing to compare against: feed the parse as the file is read.
		readErr = readChildLines(paths[0], func(ln []byte, inherited bool) {
			if inherited {
				ln = blankLine
			}
			rp.feed(ln)
		})
	} else {
		var copies []childCopy
		for _, p := range paths {
			var c childCopy
			readErr = errors.Join(readErr, readChildLines(p, func(ln []byte, inherited bool) {
				c.lines = append(c.lines, ln)
				if inherited {
					c.inherited++
				}
			}))
			if len(c.lines) > 0 {
				copies = append(copies, c)
			}
		}
		for _, ln := range mergeChildCopies(blankHistory(copies)) {
			rp.feed(ln)
		}
	}
	turns, _, _, _ := rp.snapshot(time.Time{})
	for i := range turns {
		turns[i].Sidechain = true
		turns[i].AnchorID = fmt.Sprintf("L%d", turns[i].Idx)
	}
	return turns, readErr
}

// readChildLines reads one rollout's complete non-blank lines in file order, saying of each whether
// the file's own ordinal puts it in the copied history. The boundary comes from the same read as
// the body, so a failure to read the first line cannot leave the copied history counted. A partial
// last line is left for the next read; a read that fails midway returns an error after the lines
// before it.
func readChildLines(p string, emit func(ln []byte, inherited bool)) error {
	f, _, err := openRegular(p)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256<<10)
	var readErr error
	start, idx := 0, 0
	for {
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
			meta, ok := parseSpawnMeta(ln)
			if !ok {
				return errors.New("codex subagent rollout has no session_meta first line: " + filepath.Base(p))
			}
			start = meta.start
		}
		emit(ln, idx < start)
		idx++
	}
	if idx == 0 && readErr == nil {
		readErr = errors.New("codex subagent rollout has no complete first line yet: " + filepath.Base(p))
	}
	return readErr
}

// blankLine stands for a line of the copied history: it keeps the line's place, which the turn ids
// are numbered by, and gives the parse nothing.
var blankLine = []byte("{}")

// childCopy is one file of a thread as read: its lines, the first inherited of which its own
// ordinal puts in the parent's history.
type childCopy struct {
	lines     [][]byte
	inherited int
}

// blankHistory blanks, in every copy, what any copy's ordinal puts in the parent's history. Copies
// that disagree on the ordinal would otherwise count the stretch only one of them blanked, which
// was already charged to the parent; erring towards the larger ordinal is the side that never
// charges it twice. Lines are matched whole, as often as the copy that has them most in its
// history, so it does not matter how the session_meta lines sort against the history. History
// that differs in its bytes between copies is not matched. The first line of every copy goes with
// the history: it is the session_meta, which differs when the ordinals do, and kept it would shift
// the ids of the turns after it.
func blankHistory(copies []childCopy) [][][]byte {
	history := map[[sha256.Size]byte]int{}
	own := make([]map[[sha256.Size]byte]int, len(copies))
	anyHistory := false
	for i, c := range copies {
		own[i] = map[[sha256.Size]byte]int{}
		for _, ln := range c.lines[:c.inherited] {
			own[i][sha256.Sum256(ln)]++
		}
		for k, n := range own[i] {
			history[k] = max(history[k], n)
		}
		anyHistory = anyHistory || c.inherited > 0
	}
	out := make([][][]byte, len(copies))
	for i, c := range copies {
		taken := own[i] // occurrences of each history line this copy has blanked
		out[i] = make([][]byte, len(c.lines))
		for j, ln := range c.lines {
			if j < c.inherited || (j == 0 && anyHistory) {
				out[i][j] = blankLine
				continue
			}
			if k := sha256.Sum256(ln); taken[k] < history[k] {
				taken[k]++
				ln = blankLine
			}
			out[i][j] = ln
		}
	}
	return out
}

// mergeChildCopies joins copies of one thread's rollout. A line a copy has as often as an earlier
// copy had it is a common event and is dropped: lines are compared whole (their timestamp is part
// of the line), and a line that repeats inside one copy is kept as many times as the copy
// repeats it. The rest are stable-sorted by timestamp, a line without one taking the previous
// line's in its own copy so it stays where its copy put it. A single copy is returned as read.
func mergeChildCopies(copies [][][]byte) [][]byte {
	switch len(copies) {
	case 0:
		return nil
	case 1:
		return copies[0]
	}
	type keyed struct {
		line []byte
		at   time.Time
	}
	have := map[[sha256.Size]byte]int{} // occurrences kept from the copies before this one
	var out []keyed
	for _, lines := range copies {
		seen := map[[sha256.Size]byte]int{}
		var last time.Time
		for _, ln := range lines {
			var ev struct {
				Timestamp string `json:"timestamp"`
			}
			_ = json.Unmarshal(ln, &ev)
			if at, err := time.Parse(time.RFC3339Nano, ev.Timestamp); err == nil {
				last = at
			}
			k := sha256.Sum256(ln)
			seen[k]++
			if seen[k] > have[k] {
				out = append(out, keyed{ln, last})
			}
		}
		for k, n := range seen {
			have[k] = max(have[k], n)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	merged := make([][]byte, len(out))
	for i, k := range out {
		merged[i] = k.line
	}
	return merged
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

// fileStamp is what a rollout's size, mtime and change time say about whether it changed. The
// change time is what shows a same-size restore that put the old mtime back (see sameStat).
func fileStamp(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return "-"
	}
	st := fmt.Sprintf("%d/%d", fi.Size(), fi.ModTime().UnixNano())
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st += fmt.Sprintf("/%d.%d", sys.Ctim.Sec, sys.Ctim.Nsec)
	}
	return st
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

// childRollouts lists the rollouts of every descendant of parentID, one group per child thread
// holding every file of that thread (oldest name first), the groups ordered by their first name.
// Only regular files created no earlier than a day before the parent are opened.
//
// A caller that finds the memo stale while a sweep of the same parent is running waits for it and
// uses its answer when that still holds, rather than each reading the tree.
func childRollouts(parentID, parentPath string) [][]string {
	root := filepath.Join(paths.HomeDir(), ".codex", "sessions")
	key := root + "\x00" + parentID
	for {
		groups, seen, ok := memoizedSweep(key)
		if ok {
			return groups
		}
		memoMissed()
		childSweepsMu.Lock()
		if fl, busy := childFlights[key]; busy {
			childSweepsMu.Unlock()
			<-fl.done
			if groups, _, ok := memoizedSweep(key); ok {
				return groups
			}
			// The sweep we waited for left no answer that still holds (it met a fault, or the
			// parent grew since it started): read the tree ourselves, unshared.
			return sweepChildren(root, key, parentID, parentPath)
		}
		if childSweeps[key].at.Equal(seen) {
			break // the lock is still held
		}
		// A sweep ended between the look and the lock: look at its answer before reading the tree.
		// Not checked under the lock, which every parent shares: the check stats files.
		childSweepsMu.Unlock()
	}
	fl := &childFlight{done: make(chan struct{})}
	childFlights[key] = fl
	childSweepsMu.Unlock()
	defer func() {
		// Closed before it is removed: a reader that arrives in between waits on a closed channel
		// and goes on to the memo, instead of starting a sweep of its own.
		close(fl.done)
		childSweepsMu.Lock()
		delete(childFlights, key)
		childSweepsMu.Unlock()
	}()
	return sweepChildren(root, key, parentID, parentPath)
}

// memoizedSweep returns the remembered answer for key when it still holds. Held or not, at is when
// the entry it looked at was stored (zero without one), which shows a later store apart.
func memoizedSweep(key string) (groups [][]string, at time.Time, ok bool) {
	childSweepsMu.Lock()
	s, found := childSweeps[key]
	childSweepsMu.Unlock()
	if found && s.current() {
		return s.groups, s.at, true
	}
	return nil, s.at, false
}

// memoMissed runs between a reader's miss and its taking the lock; tests end a sweep there.
var memoMissed = func() {}

// sweepChildren reads the sessions tree for the descendants of parentID.
//
// A sweep is memoized only when nothing it could have missed happened while it ran: the parent's
// rollout and the listing are read before the files are, and the listing is taken again after the
// stamps; a subagent created in between shows up in the second listing, one created later is an
// append to a rollout whose stamp was taken before. A directory that could not be read, or a
// rollout whose first line was not readable yet (codex is still creating it), also keeps the
// answer from being memoized: nothing watches what was missed. Otherwise the answer is returned
// but not kept.
//
// A new copy of a thread that is already known is not an append to the parent, so it is seen at
// the latest when the TTL ends.
func sweepChildren(root, key, parentID, parentPath string) [][]string {
	since := ""
	var from time.Time
	if at, err := time.Parse(stampLayout, rolloutStamp(parentPath)); err == nil {
		from = at.Add(-startedWithin)
		since = from.Format(stampLayout)
	}
	var out [][]string
	for range 3 {
		stamps := map[string]string{parentPath: fileStamp(parentPath)}
		listed, listedOK := listRollouts(root, from)
		var pending bool
		out, pending = descendants(parentID, parentPath, since, listed, stamps)
		again, againOK := listRollouts(root, from)
		if listedOK && againOK && !pending && slices.Equal(listed, again) {
			now := time.Now()
			childSweepsMu.Lock()
			for k, old := range childSweeps {
				if now.Sub(old.at) >= childSweepTTL {
					delete(childSweeps, k) // never served again: current() refuses it
				}
			}
			childSweeps[key] = childSweep{at: now, stamps: stamps, groups: out}
			childSweepsMu.Unlock()
			pruneSpawnMetas(now)
			return out
		}
	}
	return out
}

// pruneSpawnMetas drops the remembered first lines no sweep has asked for in spawnMetaIdle, at
// most once per spawnMetaPruneEvery.
func pruneSpawnMetas(now time.Time) {
	last := spawnMetasPrunedAt.Load()
	if now.UnixNano()-last < int64(spawnMetaPruneEvery) || !spawnMetasPrunedAt.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	spawnMetas.Range(func(k, v any) bool {
		if now.Sub(v.(spawnEntry).used) >= spawnMetaIdle {
			spawnMetas.Delete(k)
		}
		return true
	})
}

// listDir is the directory read the sweep lists the sessions tree with; tests make it fail.
var listDir = os.ReadDir

// listRollouts lists the rollouts of the date directories that exist from the day of from on (all
// of them when from is zero), sorted. The present time is no bound: a machine clock that ran ahead
// leaves rollouts in directories of days that have not come yet. ok is false when a directory
// that exists could not be read, so the list may be short: filepath.Glob would drop that error
// and hand back a list that looks complete. A directory that its parent listed and that is gone
// when it is read also makes ok false: only a missing root means there is nothing, and the caller
// lists again to settle the other.
func listRollouts(root string, from time.Time) (all []string, ok bool) {
	ok = true
	floorY, floorM, floorD := "", "", ""
	if !from.IsZero() {
		floorY, floorM, floorD = from.Format("2006"), from.Format("2006/01"), from.Format("2006/01/02")
	}
	read := func(dir string, listed bool) []os.DirEntry {
		ents, err := listDir(dir)
		if err != nil && (listed || !errors.Is(err, fs.ErrNotExist)) {
			ok = false
		}
		return ents
	}
	for _, y := range read(root, false) {
		if !y.IsDir() || y.Name() < floorY {
			continue
		}
		for _, m := range read(filepath.Join(root, y.Name()), true) {
			if !m.IsDir() || y.Name()+"/"+m.Name() < floorM {
				continue
			}
			for _, d := range read(filepath.Join(root, y.Name(), m.Name()), true) {
				if !d.IsDir() || y.Name()+"/"+m.Name()+"/"+d.Name() < floorD {
					continue
				}
				dir := filepath.Join(root, y.Name(), m.Name(), d.Name())
				for _, f := range read(dir, true) {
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

// descendants walks the parent→child links of the listed rollouts from parentID. A child thread
// is one group holding every file of that thread whose first line names the same parent. The stamp
// of every file found is taken before its first line is read.
func descendants(parentID, parentPath, since string, listed []string, stamps map[string]string) (found [][]string, pending bool) {
	type kid struct {
		paths  []string // listed order, so oldest name first
		stamps []string
	}
	byParent := map[string]map[string]*kid{} // parent thread id -> child thread id -> its files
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
		if byParent[meta.parent] == nil {
			byParent[meta.parent] = map[string]*kid{}
		}
		k := byParent[meta.parent][child]
		if k == nil {
			k = &kid{}
			byParent[meta.parent][child] = k
		}
		k.paths = append(k.paths, p)
		k.stamps = append(k.stamps, stamp)
	}
	var out [][]string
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
			out = append(out, k.paths)
			for i, p := range k.paths {
				stamps[p] = k.stamps[i]
			}
			queue = append(queue, child)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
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
	now := time.Now()
	cached, have := spawnMetas.Load(p)
	if have {
		if e := cached.(spawnEntry); sameStat(e.fi, fi) {
			if now.Sub(e.used) >= spawnMetaTouch {
				e.used = now
				spawnMetas.Store(p, e)
			}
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
			spawnMetas.Store(p, spawnEntry{meta: e.meta, fi: fi, sum: sum, used: now})
			return e.meta, spawnOK
		}
	}
	meta, ok := parseSpawnMeta(line)
	if !ok {
		return spawnMeta{}, spawnForeign
	}
	spawnMetas.Store(p, spawnEntry{meta: meta, fi: fi, sum: sum, used: now})
	return meta, spawnOK
}

// sameStat is true when b is the file a was, unchanged. The change time is part of it: it moves
// on every write and cannot be set from userspace, so an in-place restore of the same size that
// puts the old mtime back (cp -p, rsync -t, touch -r) still differs. Where it is not available the
// comparison falls back to inode, size and mtime.
func sameStat(a, b os.FileInfo) bool {
	if !os.SameFile(a, b) || a.Size() != b.Size() || !a.ModTime().Equal(b.ModTime()) {
		return false
	}
	as, aok := a.Sys().(*syscall.Stat_t)
	bs, bok := b.Sys().(*syscall.Stat_t)
	return !aok || !bok || as.Ctim == bs.Ctim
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
