package turnchange

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	// maxChanges bounds the paths one record keeps (Comparison.Truncated).
	maxChanges = 2000
	// maxReflog bounds how far back the HEAD reflog is read for one turn.
	maxReflog = 1000
	// ctimeSlack is how much older than the baseline a file's ctime must be before the file counts
	// as untouched: the kernel's coarse clock lags, and a network volume has a clock of its own.
	ctimeSlack = 5 * time.Second
)

// Change is one file the turn left different. Verb uses the transcript's vocabulary
// (transcript.EditVerb); a rename is a delete and an add.
type Change struct {
	Path string `json:"path"` // relative to the working copy's root, slash-separated
	Verb string `json:"verb"` // "edit" | "add" | "delete"
}

// Comparison is what differs between a Baseline and the working copy now.
type Comparison struct {
	Head    string   `json:"head,omitempty"`
	Changes []Change `json:"changes,omitempty"` // sorted by path
	// HistoryUnknown: HEAD moved and its reflog does not say how, so committed paths are left out
	// rather than guessed at (they may all belong to a branch update).
	HistoryUnknown bool `json:"historyUnknown,omitempty"`
	Truncated      bool `json:"truncated,omitempty"` // more than maxChanges
}

// Compare reports what changed in b's working copy since b was taken.
//
// A path that was dirty at the start is compared by content, so an edit the member already had
// there is not the turn's even when the turn commits it. A path that was clean had Head's content,
// so git compares it with that tree. When it is clean again at the end, only a commit made in the
// turn can have changed it on the turn's account; otherwise a branch update did.
func Compare(ctx context.Context, b Baseline) (Comparison, error) {
	end, err := readStatus(ctx, b.Root)
	if err != nil {
		return Comparison{}, err
	}
	fromStart, err := diffWorktree(ctx, b.Root, b.Head)
	if err != nil {
		return Comparison{}, err
	}
	c := Comparison{Head: end.head}
	changes := map[string]string{}

	before := make([]string, 0, len(b.Dirty))
	for p := range b.Dirty {
		before = append(before, p)
	}
	now, err := fingerprints(ctx, b.Root, before)
	if err != nil {
		return Comparison{}, err
	}
	for p, was := range b.Dirty {
		if is := now[p]; !was.same(is) {
			changes[p] = verbOf(was.Kind != kindAbsent, is.Kind != kindAbsent)
		}
	}

	var committed map[string]bool
	if end.head != b.Head {
		var known bool
		if committed, known, err = committedInTurn(ctx, b, end.head); err != nil {
			return Comparison{}, err
		}
		c.HistoryUnknown = !known
	}
	merging, err := mergeInProgress(ctx, b.Root)
	if err != nil {
		return Comparison{}, err
	}
	root, err := os.OpenRoot(b.Root)
	if err != nil {
		return Comparison{}, err
	}
	defer root.Close()

	for p, status := range fromStart {
		if _, wasDirty := b.Dirty[p]; wasDirty {
			continue
		}
		untracked, dirty := end.dirty[p]
		switch {
		case !dirty && !committed[p]:
			continue
		case dirty && merging != nil && !merging[p]:
			continue // staged as it is on the branch being merged
		case untracked && untouchedSince(root, p, b.At):
			continue // dropped from the index only
		}
		changes[p] = verbOf(status != 'A', status != 'D' || untracked)
	}
	for p, untracked := range end.dirty {
		_, wasDirty := b.Dirty[p]
		_, seen := fromStart[p]
		if wasDirty || seen || !untracked || untouchedSince(root, p, b.At) {
			continue
		}
		changes[p] = "add"
	}

	for p, verb := range changes {
		if verb != "" {
			c.Changes = append(c.Changes, Change{Path: p, Verb: verb})
		}
	}
	slices.SortFunc(c.Changes, func(x, y Change) int { return strings.Compare(x.Path, y.Path) })
	if len(c.Changes) > maxChanges {
		c.Changes, c.Truncated = c.Changes[:maxChanges:maxChanges], true
	}
	return c, nil
}

func verbOf(before, after bool) string {
	switch {
	case before && after:
		return "edit"
	case after:
		return "add"
	case before:
		return "delete"
	}
	return ""
}

// diffWorktree compares the tracked files on disk with a commit's tree (the empty tree for "") and
// returns git's status letter per path. autoRefreshIndex is what drops a file whose mtime alone
// moved.
func diffWorktree(ctx context.Context, root, commit string) (map[string]byte, error) {
	if commit == "" {
		out, err := runGit(ctx, root, "hash-object", "-t", "tree", "/dev/null")
		if err != nil {
			return nil, err
		}
		commit = strings.TrimSpace(string(out))
	}
	out, err := runGit(ctx, root, "-c", "diff.autoRefreshIndex=true", "diff", "--raw", "-z",
		"--no-renames", "--no-ext-diff", "--no-textconv", "--no-relative", "--ignore-submodules=all", commit, "--")
	if err != nil {
		return nil, err
	}
	changed := map[string]byte{}
	f := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(f); i += 2 {
		// ":<mode> <mode> <sha> <sha> <status>", then the path.
		col := strings.Fields(f[i])
		if len(col) != 5 {
			return nil, fmt.Errorf("git diff: unexpected record %q", f[i])
		}
		if p := f[i+1]; utf8.ValidString(p) && col[0] != ":160000" && col[1] != "160000" {
			changed[p] = col[4][0]
		}
	}
	return changed, nil
}

// mergeInProgress returns the paths that differ from the branch being merged, nil when no merge
// is waiting. A turn that ends on a conflict leaves everything the merge brought staged.
func mergeInProgress(ctx context.Context, root string) (map[string]bool, error) {
	out, err := runGit(ctx, root, "rev-parse", "-q", "--verify", "MERGE_HEAD^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	diff, err := diffWorktree(ctx, root, strings.TrimSpace(string(out)))
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool, len(diff))
	for p := range diff {
		paths[p] = true
	}
	return paths, nil
}

// untouchedSince reports a file that was there before at and was not written or moved since: an
// ignore rule or the index changed around it. A moved directory leaves its files' ctime alone and
// updates its own, so every directory above the file has to be old as well.
func untouchedSince(root *os.Root, p string, at time.Time) bool {
	for ; p != "."; p = path.Dir(p) {
		fi, err := root.Lstat(p)
		if err != nil {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Ctim.Nano() >= at.Add(-ctimeSlack).UnixNano() {
			return false
		}
	}
	return true
}

// reflogEntry is one move of HEAD: the commit it arrived at, that commit's parents, when, and what
// git says did it.
type reflogEntry struct {
	commit  string
	parents int
	at      int64 // unix seconds
	action  string
	detail  string
}

// committedInTurn returns the paths touched by the commits made in the working copy since b, from
// the HEAD reflog. The graph alone cannot answer: once the turn pushes, its own commits look the
// same as the ones a pull brought. known=false when the reflog does not lead from b.Head to head
// (disabled, expired, or longer than maxReflog).
func committedInTurn(ctx context.Context, b Baseline, head string) (paths map[string]bool, known bool, err error) {
	if head == "" {
		return nil, false, nil // an unborn branch has no reflog to read
	}
	entries, err := readReflog(ctx, b.Root, maxReflog)
	if err != nil {
		return nil, false, err
	}
	moves, known := movesSince(entries, b, head)
	if !known {
		return nil, false, nil
	}
	var made []string
	for _, e := range moves {
		if e.madeHere() && !slices.Contains(made, e.commit) {
			made = append(made, e.commit)
		}
	}
	paths = map[string]bool{}
	if len(made) == 0 {
		return paths, true, nil
	}
	// remerge-diff: of a merge commit, only what differs from git's own automatic merge (a resolved
	// conflict) was written here.
	args := append([]string{"-c", "log.showRoot=true", "log", "--no-walk=unsorted", "-z", "--format=",
		"--name-only", "--no-renames", "--remerge-diff", "--no-relative", "--no-ext-diff", "--no-textconv",
		"--no-show-signature"}, made...)
	out, err := runGit(ctx, b.Root, append(args, "--")...)
	if err != nil {
		return nil, false, err
	}
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			paths[p] = true
		}
	}
	return paths, true, nil
}

// readReflog returns HEAD's newest moves, the newest first.
func readReflog(ctx context.Context, root string, limit int) ([]reflogEntry, error) {
	out, err := runGit(ctx, root, "log", "-g", "-z", "-n", strconv.Itoa(limit), "--date=unix",
		"--no-show-signature", "--format=%H%x09%P%x09%gd%x09%gs", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	return parseReflog(string(out))
}

func parseReflog(out string) ([]reflogEntry, error) {
	var entries []reflogEntry
	for rec := range strings.SplitSeq(out, "\x00") {
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\t", 4)
		if len(f) != 4 {
			return nil, fmt.Errorf("git log -g: unexpected record %q", rec)
		}
		at, err := strconv.ParseInt(strings.TrimSuffix(f[2][strings.LastIndexByte(f[2], '{')+1:], "}"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("git log -g: unexpected date %q", f[2])
		}
		e := reflogEntry{commit: f[0], parents: len(strings.Fields(f[1])), at: at}
		e.action, e.detail, _ = strings.Cut(f[3], ": ")
		entries = append(entries, e)
	}
	return entries, nil
}

// reflogMark is a position in the reflog. An entry has no id and its time counts in seconds, so
// the position is the newest entry's second and how many entries share it: a commit made just
// before the turn, in the second it started, must not count as the turn's.
type reflogMark struct {
	At int64 `json:"at"`
	N  int   `json:"n"`
}

func markReflog(ctx context.Context, root, head string) (*reflogMark, error) {
	if head == "" {
		return nil, nil
	}
	entries, err := readReflog(ctx, root, maxReflog)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	m := &reflogMark{At: entries[0].at}
	for m.N < len(entries) && entries[m.N].at == m.At {
		m.N++
	}
	return m, nil
}

// movesSince cuts the newest-first reflog down to the moves after the baseline, up to the one that
// arrived at head. The entry at the mark has to be the baseline's commit; anything else means the
// reflog was cut or rewritten in between.
func movesSince(entries []reflogEntry, b Baseline, head string) ([]reflogEntry, bool) {
	last := slices.IndexFunc(entries, func(e reflogEntry) bool { return e.commit == head })
	if last < 0 {
		return nil, false
	}
	cut := len(entries) >= maxReflog // older moves exist that were not read
	if b.Reflog == nil {
		return entries[last:], b.Head == "" && !cut
	}
	first := 0
	for first < len(entries) && entries[first].at >= b.Reflog.At {
		first++
	}
	if first == len(entries) && cut {
		return nil, false
	}
	first -= b.Reflog.N
	if first < last || entries[first].commit != b.Head {
		return nil, false
	}
	return entries[last:first], true
}

var (
	reflogCommit   = regexp.MustCompile(`^(commit|cherry-pick|revert|am)( \([a-z-]+\))?$`)
	reflogContinue = regexp.MustCompile(`^(rebase|pull)\b.* \(continue\)$`)
	reflogMerge    = regexp.MustCompile(`^(merge|pull)\b`)
	reflogStep     = regexp.MustCompile(` \([a-z-]+\)$`)
)

// madeHere reports a move that wrote a new commit out of this working copy. The rest move HEAD to
// commits that existed (checkout, reset, fast-forward) or replay them (a rebase's picks); a
// rebase step continued after a conflict carries the resolution, which was written here.
//
// It is an allowlist: an action it does not know leaves a path out instead of claiming one.
func (e reflogEntry) madeHere() bool {
	switch {
	case reflogCommit.MatchString(e.action), reflogContinue.MatchString(e.action):
		return true
	case reflogMerge.MatchString(e.action) && !reflogStep.MatchString(e.action):
		return e.parents > 1 && e.detail != "Fast-forward"
	}
	return false
}
