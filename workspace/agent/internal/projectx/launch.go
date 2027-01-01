package projectx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

var (
	// ErrNotListed means the project does not list the repository.
	ErrNotListed = errors.New("the project does not list this repository")
	// ErrRepoNotUsable means the folder is missing, holds another repository or could not be
	// confirmed, so nothing can be launched from it until it is linked again.
	ErrRepoNotUsable = errors.New("this repository has to be linked again before a session can start from it")
)

// Launch is what a session started from a project needs of it.
type Launch struct {
	Copy
	Block string
	// Revision is the project's when it was read.
	Revision int64
}

// Copy is the working copy that a listed folder held when it was looked at.
type Copy struct {
	Dir string // "" for a folder that held none

	was, meta os.FileInfo // the copy and its version control data
	id        string
}

// CopyIn notes what the folder holds. It has to be asked before the repositories are judged, so
// that one replaced meanwhile is not the one noted.
func CopyIn(folder string) (c Copy) {
	dir, ok := gitx.ResolveRepoDir(folder)
	if !ok {
		return c
	}
	return CopyAt(dir)
}

// CopyAt notes the working copy whose root is dir, a worktree included.
func CopyAt(dir string) (c Copy) {
	if dir == "" {
		return c
	}
	was, err := os.Stat(dir)
	meta, gone := os.Stat(gitx.MetadataDir(dir))
	if err != nil || gone != nil {
		return c
	}
	return Copy{Dir: dir, was: was, meta: meta, id: gitx.WorkingCopyID(dir)}
}

// Still says whether Dir holds the very working copy that was noted. Whoever acts on it asks
// again right before: checking the other repositories and making a worktree take time.
func (l Copy) Still() bool {
	if l.Dir == "" {
		return false
	}
	is, err := os.Stat(l.Dir)
	if err != nil || !os.SameFile(l.was, is) {
		return false
	}
	// The id is empty for data that could not be marked, so the data itself is compared too.
	meta, err := os.Stat(gitx.MetadataDir(l.Dir))
	return err == nil && os.SameFile(l.meta, meta) && gitx.WorkingCopyID(l.Dir) == l.id
}

// ForLaunch checks that a session can start from the project in the listed repository, and
// composes the block as the project is now.
func ForLaunch(ctx context.Context, id, folder string) (Launch, error) {
	p, err := Get(id)
	if err != nil {
		return Launch{}, err
	}
	l := Launch{Copy: CopyIn(folder), Revision: p.Revision}
	repos, err := blockRepos(ctx, p)
	if err != nil {
		return Launch{}, err
	}
	at := slices.IndexFunc(p.Repos, func(r Repo) bool { return r.Folder == folder })
	switch {
	case at < 0:
		return Launch{}, ErrNotListed
	case repos[at].State != RepoOK || !l.Still():
		return Launch{}, ErrRepoNotUsable
	}
	l.Block = Block(p, repos)
	return l, nil
}

// blockRepos is the project's list as a block tells it, in the same order.
func blockRepos(ctx context.Context, p Project) ([]BlockRepo, error) {
	vs := views(ctx, []Project{p})
	if len(vs) == 0 {
		return nil, ctx.Err()
	}
	repos := make([]BlockRepo, len(p.Repos))
	for i, r := range vs[0].Repos {
		dir, ok := gitx.ResolveRepoDir(r.Folder)
		if !ok {
			dir = filepath.Join(gitx.ReposRoot(), r.Folder)
		}
		repos[i] = BlockRepo{Path: dir, State: r.State}
	}
	return repos, nil
}

// coordinatorsFolder holds the folders coordinators run in, one for each project. It is outside
// ~/repos, which Recreate deletes, and ~/spaces, whose folders are the member's. A folder is named
// by the project's id and never moves: a session's id derives from its directory.
const coordinatorsFolder = ".af-projects"

// ForCoordinator makes sure the project's own folder is there and composes the block. A repository
// that is missing does not stand in the way: the coordinator does not run in one.
func ForCoordinator(ctx context.Context, id string) (dir, block string, err error) {
	p, err := Get(id)
	if err != nil {
		return "", "", err
	}
	repos, err := blockRepos(ctx, p)
	if err != nil {
		return "", "", err
	}
	dir = filepath.Join(paths.HomeDir(), coordinatorsFolder, p.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("make the project's folder: %w", err)
	}
	return dir, WithRole(Block(p, repos)), nil
}

// WithoutBlock is a first prompt without the block it starts with, for what is derived from the
// task alone. Text that does not start with a whole block is returned as it is.
func WithoutBlock(text string) string {
	if !strings.HasPrefix(text, blockOpen) {
		return text
	}
	_, task, ok := strings.Cut(text, "\n"+blockClose)
	if !ok {
		return text
	}
	return strings.TrimSpace(task)
}
