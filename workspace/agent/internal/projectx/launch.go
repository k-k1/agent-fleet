package projectx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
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
}

// Copy is the working copy that a listed folder held when it was looked at.
type Copy struct {
	Dir string // "" for a folder that held none

	was, meta os.FileInfo // the copy and its version control data
	id        string
}

// copyIn notes what the folder holds. It has to be asked before the repositories are judged, so
// that one replaced meanwhile is not the one noted.
func copyIn(folder string) (c Copy) {
	dir, ok := gitx.ResolveRepoDir(folder)
	if !ok {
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
	l := Launch{Copy: copyIn(folder)}
	vs := views(ctx, []Project{p})
	if len(vs) == 0 {
		return Launch{}, ctx.Err()
	}
	at := -1
	repos := make([]BlockRepo, len(p.Repos))
	for i, r := range vs[0].Repos {
		dir, ok := gitx.ResolveRepoDir(r.Folder)
		if !ok {
			dir = filepath.Join(gitx.ReposRoot(), r.Folder)
		}
		repos[i] = BlockRepo{Path: dir, State: r.State}
		if r.Folder == folder {
			at = i
		}
	}
	switch {
	case at < 0:
		return Launch{}, ErrNotListed
	case repos[at].State != RepoOK || !l.Still():
		return Launch{}, ErrRepoNotUsable
	}
	l.Block = Block(p, repos)
	return l, nil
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
