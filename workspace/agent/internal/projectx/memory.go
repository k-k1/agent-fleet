package projectx

import (
	"context"
	"log"
	"reflect"
	"slices"
	"sync"
)

// Exists reports whether the project is still there. A session keeps the id of a deleted one.
func Exists(id string) bool {
	_, err := Get(id)
	return err == nil
}

// listedJudged is a test seam between judging the repositories and checking them again. Nil in
// production.
var listedJudged func()

// Listed is a base working copy as an entry of a project.
type Listed struct {
	Copy
	project string
	entry   Repo
}

// Still says whether the folder holds the copy that was judged and the project still has the entry
// it was judged for: a new link of the same folder can mean another repository.
func (l Listed) Still() bool {
	p, err := Get(l.project)
	return err == nil && l.Copy.Still() &&
		slices.ContainsFunc(p.Repos, func(r Repo) bool { return reflect.DeepEqual(r, l.entry) })
}

// ListedCopies are the base working copies the project lists whose folder holds what was linked,
// in the project's order. Of a project that is gone, none. Looking at one repository can take
// long, so all are checked again at the end, and the caller asks Still once more right before it
// relies on one.
func ListedCopies(ctx context.Context, id string) []Listed {
	p, err := Get(id)
	if err != nil {
		if err != ErrNotFound {
			log.Printf("projects: the list of a session's project cannot be read: %v", err)
		}
		return nil
	}
	all := make([]Listed, len(p.Repos))
	for i, r := range p.Repos {
		all[i] = Listed{Copy: copyIn(r.Folder), project: id, entry: r}
	}
	vs := views(ctx, []Project{p})
	if len(vs) == 0 {
		return nil
	}
	if listedJudged != nil {
		listedJudged()
	}
	var out []Listed
	for i, r := range vs[0].Repos {
		switch {
		case r.State == RepoUnconfirmed:
			lookLonger(p)
		case r.State == RepoOK && all[i].Still():
			out = append(out, all[i])
		}
	}
	return out
}

// longLooks are the projects lookLonger is at.
var longLooks sync.Map

// lookLonger judges the project again with all the time a request can have, in the background. A
// history that does not fit in the shorter time of ListedCopies would be cut every time; read
// once, it is remembered (rootsCache).
func lookLonger(p Project) {
	if _, busy := longLooks.LoadOrStore(p.ID, true); busy {
		return
	}
	go func() {
		defer longLooks.Delete(p.ID)
		views(context.Background(), []Project{p})
	}()
}
