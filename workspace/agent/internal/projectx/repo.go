package projectx

import (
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
// repositories come back by themselves once they are cloned again after a Recreate.
func (r Repo) State() RepoState {
	dir, ok := gitx.ResolveRepoDir(r.Folder)
	if !ok {
		return RepoMissing
	}
	vcs := vcsOf(dir)
	if vcs == "" {
		return RepoMissing
	}
	if vcs != r.Identity.VCS {
		return RepoReplaced
	}
	if id := gitx.WorkingCopyID(dir); id != "" && id == r.WorkingCopyID {
		return RepoOK
	}
	is := look(dir, vcs)
	switch {
	case !is.answered:
		return RepoUnconfirmed
	case is.worktree:
		return RepoReplaced
	}
	return r.Identity.compare(is.identity)
}

// compare says what a folder now holds, from its identity when linked and the one read now. It
// answers RepoOK or RepoReplaced only from facts known on both sides.
func (was Identity) compare(is Identity) RepoState {
	remotes := was.Remote != "" && is.Remote != ""
	if remotes && was.Remote != is.Remote {
		return RepoReplaced
	}
	if len(was.Roots) == 0 || len(is.Roots) == 0 {
		return RepoUnconfirmed
	}
	if !slices.ContainsFunc(was.Roots, func(c string) bool { return slices.Contains(is.Roots, c) }) {
		return RepoReplaced
	}
	if !remotes {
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

// linkRepo records what is in the folder now.
func linkRepo(folder string) (Repo, error) {
	dir, ok := gitx.ResolveRepoDir(folder)
	if !ok {
		return Repo{}, &RepoError{folder, ReasonBadFolder}
	}
	vcs := vcsOf(dir)
	if vcs == "" {
		return Repo{}, &RepoError{folder, ReasonMissing}
	}
	is := look(dir, vcs)
	switch {
	case !is.answered:
		return Repo{}, &RepoError{folder, ReasonNoAnswer}
	case is.worktree:
		return Repo{}, &RepoError{folder, ReasonWorktree}
	case is.id == "" && len(is.identity.Roots) == 0:
		return Repo{}, &RepoError{folder, ReasonNoID}
	}
	return Repo{Folder: folder, WorkingCopyID: is.id, Identity: is.identity}, nil
}

// seen is what one look at a folder found.
type seen struct {
	answered bool // false: git or svn failed or took too long, or the folder changed meanwhile
	id       string
	worktree bool // a linked worktree, not a base working copy
	identity Identity
}

// look asks git or svn about dir. The answers come from several processes, so they count only
// when the same folder was there before and after: otherwise the commits of one clone and the
// remote of the next would pass for a repository that never existed.
func look(dir, vcs string) seen {
	ctx, cancel := context.WithTimeout(context.Background(), lookTimeout)
	defer cancel()
	before, err := os.Stat(dir)
	if err != nil {
		return seen{}
	}
	s := seen{id: gitx.WorkingCopyID(dir), identity: Identity{VCS: vcs}}
	if vcs == vcsSVN {
		uuid, url := svnx.RepoIdentity(ctx, dir)
		s.answered = uuid != ""
		s.identity.Remote, s.identity.Roots = remoteKey(url), []string{uuid}
	} else {
		s.lookGit(ctx, dir)
	}
	after, err := os.Stat(dir)
	if !s.answered || err != nil || !os.SameFile(before, after) || gitx.WorkingCopyID(dir) != s.id {
		return seen{}
	}
	return s
}

func (s *seen) lookGit(ctx context.Context, dir string) {
	// The git directory and the shared one differ in a linked worktree only. Where they are says
	// nothing: --separate-git-dir puts them anywhere.
	out, err := gitLines(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--is-shallow-repository")
	if err != nil || len(out) != 3 {
		return
	}
	s.answered, s.worktree = true, out[0] != out[1]
	if origin, err := gitLines(ctx, dir, "remote", "get-url", "origin"); err == nil && len(origin) == 1 {
		s.identity.Remote = remoteKey(origin[0])
	}
	// In a shallow clone the walk ends at the cut, which is no first commit.
	if out[2] == "false" {
		s.identity.Roots = gitRoots(ctx, dir)
	}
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

// rootsCache remembers the first commits by folder and head commit. The walk reads every commit,
// and a clone that stands in for the linked one is compared at every listing.
var rootsCache = struct {
	sync.Mutex
	m map[string][]string
}{m: map[string][]string{}}

func gitRoots(ctx context.Context, dir string) []string {
	head, err := gitLines(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil || len(head) != 1 {
		return nil
	}
	key := dir + "\x00" + head[0]
	rootsCache.Lock()
	roots, ok := rootsCache.m[key]
	rootsCache.Unlock()
	if ok {
		return roots
	}
	roots, err = gitLines(ctx, dir, "rev-list", "--max-parents=0", head[0])
	if err != nil || len(roots) > maxRoots {
		return nil
	}
	rootsCache.Lock()
	defer rootsCache.Unlock()
	if len(rootsCache.m) >= rootsCacheMax {
		clear(rootsCache.m)
	}
	rootsCache.m[key] = roots
	return roots
}

func gitLines(ctx context.Context, dir string, args ...string) ([]string, error) {
	cmd := gitx.CmdContext(ctx, dir, args...)
	cmd.WaitDelay = time.Second // a child holding stdout must not outlive the bound
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), nil
}
