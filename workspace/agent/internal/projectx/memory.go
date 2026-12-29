package projectx

import (
	"context"
	"log"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// ListedDirs are the base working copies the project lists whose folder still holds what was
// linked, in the project's order. Of a project that is gone, none.
func ListedDirs(ctx context.Context, id string) []string {
	p, err := Get(id)
	if err != nil {
		if err != ErrNotFound {
			log.Printf("projects: the list of a session's project cannot be read: %v", err)
		}
		return nil
	}
	var dirs []string
	for _, v := range views(ctx, []Project{p}) {
		for _, r := range v.Repos {
			if dir, ok := gitx.ResolveRepoDir(r.Folder); ok && r.State == RepoOK {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}
