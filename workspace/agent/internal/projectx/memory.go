package projectx

import (
	"context"
	"log"
	"slices"
)

// Exists reports whether the project is still there. A session keeps the id of a deleted one.
func Exists(id string) bool {
	_, err := Get(id)
	return err == nil
}

// listedJudged is a test seam between judging the repositories and checking them again. Nil in
// production.
var listedJudged func()

// ListedCopies are the base working copies the project lists whose folder holds what was linked,
// in the project's order. Of a project that is gone, none. Looking at one repository can take
// long, so the others are checked again at the end, and so is the list: the caller asks Still
// once more right before it relies on a copy.
func ListedCopies(ctx context.Context, id string) []Copy {
	p, err := Get(id)
	if err != nil {
		if err != ErrNotFound {
			log.Printf("projects: the list of a session's project cannot be read: %v", err)
		}
		return nil
	}
	copies := make([]Copy, len(p.Repos))
	for i, r := range p.Repos {
		copies[i] = copyIn(r.Folder)
	}
	vs := views(ctx, []Project{p})
	if listedJudged != nil {
		listedJudged()
	}
	now, err := Get(id)
	if len(vs) == 0 || err != nil {
		return nil
	}
	var out []Copy
	for i, r := range vs[0].Repos {
		listed := slices.ContainsFunc(now.Repos, func(n Repo) bool { return n.Folder == r.Folder })
		if r.State == RepoOK && listed && copies[i].Still() {
			out = append(out, copies[i])
		}
	}
	return out
}
