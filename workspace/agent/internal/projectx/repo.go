package projectx

import (
	"context"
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
	// Remote is git's origin or the svn URL, normalised and without credentials. "" for none.
	Remote string `json:"remote,omitempty"`
	// Roots are the first commits of git's current branch (several when histories were merged),
	// or the svn repository's UUID. Empty when it is not known: no commit yet, a shallow clone,
	// or git did not answer.
	Roots []string `json:"roots,omitempty"`
}

// RepoState says whether an entry of the list can be used.
type RepoState string

const (
	RepoOK RepoState = "ok"
	// RepoMissing: no working copy in the folder.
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
// The folder that was linked is known by its id. A new clone has a new id and is accepted when it
// is a base working copy with the same remote and a first commit in common, so that listed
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
	if vcs == vcsGit && gitx.IsLinkedWorktree(dir) {
		return RepoReplaced
	}
	return r.Identity.compare(identify(dir, vcs))
}

// compare says what a folder now holds, from its identity when linked and the one read now.
func (was Identity) compare(is Identity) RepoState {
	// A remote that could not be read is empty, so only two known ones can differ for sure.
	if was.Remote != "" && is.Remote != "" && was.Remote != is.Remote {
		return RepoReplaced
	}
	if len(was.Roots) == 0 || len(is.Roots) == 0 {
		return RepoUnconfirmed
	}
	if !slices.ContainsFunc(was.Roots, func(c string) bool { return slices.Contains(is.Roots, c) }) {
		return RepoReplaced
	}
	if was.Remote != is.Remote {
		return RepoUnconfirmed
	}
	return RepoOK
}

const (
	vcsGit = "git"
	vcsSVN = "svn"
)

func vcsOf(dir string) string {
	switch {
	case gitx.IsGitRepo(dir):
		return vcsGit
	case svnx.IsRepo(dir):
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
	if vcs == vcsGit && gitx.IsLinkedWorktree(dir) {
		return Repo{}, &RepoError{folder, ReasonWorktree}
	}
	r := Repo{Folder: folder, WorkingCopyID: gitx.WorkingCopyID(dir), Identity: identify(dir, vcs)}
	if r.WorkingCopyID == "" && len(r.Identity.Roots) == 0 {
		return Repo{}, &RepoError{folder, ReasonNoID}
	}
	return r, nil
}

func identify(dir, vcs string) Identity {
	if vcs == vcsSVN {
		uuid, url := svnx.RepoIdentity(dir)
		id := Identity{VCS: vcs, Remote: gitx.RemoteKey(url)}
		if uuid != "" {
			id.Roots = []string{uuid}
		}
		return id
	}
	id := Identity{VCS: vcs, Roots: gitRoots(dir)}
	if origin, ok := gitx.GitOriginURL(dir); ok {
		id.Remote = gitx.RemoteKey(origin)
	}
	return id
}

const (
	// rootsTimeout bounds the walk of a whole history. Without an answer the entry is
	// unconfirmed, which the member can settle by linking it again.
	rootsTimeout = 20 * time.Second
	// maxRoots bounds what is stored of a history merged from very many.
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

func gitRoots(dir string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), rootsTimeout)
	defer cancel()
	// In a shallow clone the walk ends at the cut, which is no first commit.
	out, err := gitLines(ctx, dir, "rev-parse", "--is-shallow-repository", "HEAD")
	if err != nil || len(out) != 2 || out[0] != "false" {
		return nil
	}
	key := dir + "\x00" + out[1]
	rootsCache.Lock()
	roots, ok := rootsCache.m[key]
	rootsCache.Unlock()
	if ok {
		return roots
	}
	roots, err = gitLines(ctx, dir, "rev-list", "--max-parents=0", out[1])
	if err != nil || len(roots) == 0 {
		return nil
	}
	slices.Sort(roots)
	roots = roots[:min(len(roots), maxRoots)]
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
	return strings.Fields(string(out)), nil
}
