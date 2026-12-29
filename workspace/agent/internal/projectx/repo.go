package projectx

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
)

// Identity is what a repository is recognised by after its folder was deleted and cloned again.
type Identity struct {
	VCS string `json:"vcs"` // "git" or "svn"
	// Remote is remoteKey of git's origin or of the svn URL. "" for none, or not known.
	Remote string `json:"remote,omitempty"`
	// Roots are the first commits of git's current branch (several when histories were merged),
	// or the svn repository's UUID. Empty when it is not known: no commit yet, a shallow clone,
	// more than maxRoots of them, or git did not answer.
	Roots []string `json:"roots,omitempty"`
}

// RepoState says whether an entry of the list can be used.
type RepoState string

const (
	RepoOK RepoState = "ok"
	// RepoMissing: no working copy in the folder, or only what is left of one.
	RepoMissing RepoState = "missing"
	// RepoReplaced: the folder holds something else than what was linked.
	RepoReplaced RepoState = "replaced"
	// RepoUnconfirmed: another clone is in the folder, and whether it is of the same repository
	// cannot be told. It is not usable either, but "replaced" would be a claim nobody checked.
	RepoUnconfirmed RepoState = "unconfirmed"
)

// State compares the entry with what is in its folder now. Only RepoOK may be launched from; the
// other states last until the member links the folder again, or the repository is back.
//
// The folder that was linked is known by its id, which asks git nothing: whether git still can
// work in it is for the launch to find out. A new clone has a new id and is accepted when it is a
// base working copy with the same remote and a first commit in common, so that listed
// repositories come back by themselves once they are cloned again after a Recreate. Without an
// answer before ctx ends that clone is RepoUnconfirmed.
func (r Repo) State(ctx context.Context) RepoState {
	if state, known := r.quickState(); known {
		return state
	}
	state, _ := r.lookState(ctx, rootsTimeout)
	return state
}

// quickState is State as far as it can be told without git or svn.
func (r Repo) quickState() (state RepoState, known bool) {
	dir, ok := gitx.ResolveRepoDir(r.Folder)
	if !ok {
		return RepoMissing, true
	}
	switch vcsOf(dir) {
	case "":
		return RepoMissing, true
	case r.Identity.VCS:
	default:
		return RepoReplaced, true
	}
	id := gitx.WorkingCopyID(dir)
	return RepoOK, id != "" && id == r.WorkingCopyID
}

// lookState is State for a folder that is not the linked one, with walk as in look. When the
// history was cut, more time may give another answer.
func (r Repo) lookState(ctx context.Context, walk time.Duration) (state RepoState, cut bool) {
	dir, ok := gitx.ResolveRepoDir(r.Folder)
	if !ok {
		return RepoMissing, false
	}
	is := look(ctx, dir, r.Identity.VCS, walk)
	switch {
	case !is.answered:
		return RepoUnconfirmed, false
	case is.worktree:
		return RepoReplaced, false
	}
	return r.Identity.compare(is.identity), is.cut
}

// compare says what a folder now holds, from its identity when linked and the one read now. Only
// histories with nothing in common prove another repository: a different address may be a fork,
// or the same repository reached another way.
func (was Identity) compare(is Identity) RepoState {
	if len(was.Roots) == 0 || len(is.Roots) == 0 {
		return RepoUnconfirmed
	}
	if !slices.ContainsFunc(was.Roots, func(c string) bool { return slices.Contains(is.Roots, c) }) {
		return RepoReplaced
	}
	if was.Remote == "" || was.Remote != is.Remote {
		return RepoUnconfirmed
	}
	return RepoOK
}

const (
	vcsGit = "git"
	vcsSVN = "svn"
)

// vcsOf says which working copy is in dir, "" for none. An empty .git or .svn is none: a deleted
// or half-made copy leaves one behind.
func vcsOf(dir string) string {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	switch {
	case gitx.IsGitRepo(dir):
		if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() && !has(".git/HEAD") {
			return ""
		}
		return vcsGit
	case svnx.IsRepo(dir) && has(".svn/wc.db"):
		return vcsSVN
	}
	return ""
}

// linkRepo records what is in the folder now, with walk as in look and cut as in lookState. old
// is the entry it replaces, if any: when that knows the first commits of this very clone and they
// cannot be told now (a fetch can make it shallow, too), the link fails. Saving none would lose
// them, and keeping them could pair them with a remote they do not belong to, since a fetch and a
// reset can change the history of a clone in place.
func linkRepo(ctx context.Context, folder string, old Repo, walk time.Duration) (r Repo, cut bool, err error) {
	dir, ok := gitx.ResolveRepoDir(folder)
	if !ok {
		return Repo{}, false, &RepoError{folder, ReasonBadFolder}
	}
	vcs := vcsOf(dir)
	if vcs == "" {
		return Repo{}, false, &RepoError{folder, ReasonMissing}
	}
	is := look(ctx, dir, vcs, walk)
	switch {
	case !is.answered:
		return Repo{}, false, &RepoError{folder, ReasonNoAnswer}
	case is.worktree:
		return Repo{}, false, &RepoError{folder, ReasonWorktree}
	case is.id == "" && (len(is.identity.Roots) == 0 || is.identity.Remote == ""):
		return Repo{}, is.cut, &RepoError{folder, ReasonNoID}
	case len(is.identity.Roots) == 0 && is.id != "" && is.id == old.WorkingCopyID && len(old.Identity.Roots) > 0:
		return Repo{}, is.cut, &RepoError{folder, ReasonNoAnswer}
	}
	return Repo{Folder: folder, WorkingCopyID: is.id, Identity: is.identity}, is.cut, nil
}

// seen is what one look at a folder found.
type seen struct {
	cut      bool // the walk of the history failed or took too long, so its first commits are not known
	answered bool // false: git or svn failed or took too long, or the folder changed meanwhile
	id       string
	worktree bool // a linked worktree, not a base working copy
	identity Identity
}

// look asks git or svn about dir. The answers come from several processes, so they count only
// when asking again gives the same: otherwise the commits of one state and the remote of the next
// would pass for a repository that never existed.
//
// The history is walked for at most the given time, and never into the last part of ctx, which
// asking again needs.
func look(ctx context.Context, dir, vcs string, walk time.Duration) seen {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	before, err := os.Stat(dir)
	if err != nil {
		return seen{}
	}
	id, f := gitx.WorkingCopyID(dir), readFacts(ctx, dir, vcs)
	if !f.answered {
		return seen{}
	}
	s := seen{answered: true, id: id, worktree: f.worktree, identity: Identity{VCS: vcs, Remote: remoteKey(f.remote)}}
	switch {
	case vcs == vcsSVN:
		s.identity.Roots = []string{f.head}
	case f.head != "" && !f.shallow: // in a shallow clone the walk ends at the cut, no first commit
		end, _ := ctx.Deadline()
		latest, stopLatest := context.WithDeadline(ctx, end.Add(rootsTimeout-lookTimeout))
		walking, stop := context.WithTimeout(latest, walk)
		var walked bool
		s.identity.Roots, walked = gitRoots(walking, dir, f.head)
		s.cut = !walked
		stopLatest()
		stop()
	}
	after, err := os.Stat(dir)
	if err != nil || !os.SameFile(before, after) || gitx.WorkingCopyID(dir) != id || readFacts(ctx, dir, vcs) != f {
		return seen{}
	}
	return s
}

// facts is what can change under a look.
type facts struct {
	answered, worktree, shallow bool
	remote                      string
	head                        string // git's head commit, or the svn repository's UUID
}

func readFacts(ctx context.Context, dir, vcs string) (f facts) {
	if vcs == vcsSVN {
		f.head, f.remote = svnx.RepoIdentity(ctx, dir)
		f.answered = f.head != ""
		return f
	}
	// The git directory and the shared one differ in a linked worktree only. Where they are says
	// nothing: --separate-git-dir puts them anywhere, and the path may hold a newline, so the two
	// are compared as the halves of the output.
	out, err := gitOut(ctx, dir, "rev-parse", "--path-format=absolute", "--is-shallow-repository", "--git-dir", "--git-common-dir")
	shallow, dirs, ok := strings.Cut(out, "\n")
	if err != nil || !ok {
		return f
	}
	half := len(dirs) / 2
	f.answered, f.shallow = true, shallow != "false"
	f.worktree = len(dirs)%2 == 0 || dirs[:half] != dirs[half+1:]
	// No origin and no commit are answers too.
	f.remote, _ = gitOut(ctx, dir, "remote", "get-url", "origin")
	f.head, _ = gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	return f
}

const (
	// lookTimeout bounds everything git or svn is asked about one folder, the walk of a whole
	// history included. Without an answer the entry is unconfirmed.
	lookTimeout = 20 * time.Second
	// maxRoots bounds what is stored of a history merged from very many. Past it none is: a cut
	// list can lack the very commit the two sides have in common.
	maxRoots = 64
	// rootsCacheMax bounds the cache; past it everything is forgotten.
	rootsCacheMax = 512
)

// rootsTimeout is the part of lookTimeout the walk may take. The rest, also of a shorter deadline
// of the caller, is for asking again after it: a history too long to walk must not keep a folder
// with a marker from being linked. A variable for the test only.
var rootsTimeout = 12 * time.Second

// eachWalk runs f for every folder like each, with the time it may walk the history. All get a
// short try first, in a quarter of rootsTimeout, so slow histories do not use up the time of the
// others, and those that were cut are run again with all that is left.
//
// A folder whose retry was cut has no short try the next time. One of these, the one cut
// soonest, runs beside the others from the start, so whatever they take, every request gives one
// long history all the time there is. What is read is remembered, and one cut again goes behind
// the rest: each that fits in a request gets its turn.
func eachWalk(folders []string, f func(i int, walk time.Duration) (cut bool)) {
	n := len(folders)
	if n <= lookers {
		each(n, func(i int) { f(i, rootsTimeout) })
		return
	}
	retry := func(i int) {
		start := time.Now()
		cut := f(i, rootsTimeout) // look ends it with the time of the request
		walkTried.Lock()
		defer walkTried.Unlock()
		if !cut {
			delete(walkTried.m, folders[i])
			return
		}
		if len(walkTried.m) >= rootsCacheMax {
			clear(walkTried.m)
		}
		walkTried.m[folders[i]] = max(walkTried.m[folders[i]], time.Since(start))
	}
	var first, again []int
	walkTried.Lock()
	for i, folder := range folders {
		if _, tried := walkTried.m[folder]; tried {
			again = append(again, i)
		} else {
			first = append(first, i)
		}
	}
	slices.SortStableFunc(again, func(a, b int) int {
		return cmp.Compare(walkTried.m[folders[a]], walkTried.m[folders[b]])
	})
	walkTried.Unlock()
	var beside sync.WaitGroup
	defer beside.Wait()
	if len(again) > 0 {
		i := again[0]
		again = again[1:]
		beside.Add(1)
		go func() {
			defer beside.Done()
			retry(i)
		}()
	}
	cut := make([]bool, n)
	each(len(first), func(k int) {
		cut[first[k]] = f(first[k], rootsTimeout*lookers/time.Duration(4*max(len(first), lookers)))
	})
	var fresh []int
	for _, i := range first {
		if cut[i] {
			fresh = append(fresh, i)
		}
	}
	again = append(fresh, again...)
	each(len(again), func(k int) { retry(again[k]) })
}

// walkTried remembers how long a retry ran, by folder, when it was cut.
var walkTried = struct {
	sync.Mutex
	m map[string]time.Duration
}{m: map[string]time.Duration{}}

// rootsCache remembers the first commits by folder and head commit. The walk reads every commit,
// and a clone that stands in for the linked one is compared at every listing.
var rootsCache = struct {
	sync.Mutex
	m map[string][]string
}{m: map[string][]string{}}

// gitRoots returns no commits when there are too many, and walked is false when it could not tell.
func gitRoots(ctx context.Context, dir, head string) (roots []string, walked bool) {
	key := dir + "\x00" + head
	rootsCache.Lock()
	roots, ok := rootsCache.m[key]
	rootsCache.Unlock()
	if ok {
		return roots, true
	}
	// The history as it was committed: a local replacement of a commit is not in another clone,
	// and would change the answer for the same head.
	out, err := gitOut(ctx, dir, "--no-replace-objects", "rev-list", "--max-parents=0", head)
	roots = strings.Fields(out)
	if err != nil || len(roots) == 0 {
		return nil, false
	}
	if len(roots) > maxRoots {
		return nil, true
	}
	rootsCache.Lock()
	defer rootsCache.Unlock()
	if len(rootsCache.m) >= rootsCacheMax {
		clear(rootsCache.m)
	}
	rootsCache.m[key] = roots
	return roots, true
}

// gitOut returns git's output without the newline at its end.
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitx.CmdContext(ctx, dir, args...)
	cmd.WaitDelay = time.Second // a child holding stdout must not outlive the bound
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
