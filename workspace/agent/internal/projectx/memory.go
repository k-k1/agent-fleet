package projectx

import (
	"context"
	"log"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"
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
		all[i] = Listed{Copy: CopyIn(r.Folder), project: id, entry: r}
	}
	vs := views(ctx, []Project{p})
	if len(vs) == 0 {
		return nil
	}
	if listedJudged != nil {
		listedJudged()
	}
	var out, cut []Listed
	for i, r := range vs[0].Repos {
		switch {
		case r.cut:
			cut = append(cut, all[i])
		case r.State == RepoOK && all[i].Still():
			out = append(out, all[i])
		}
	}
	lookLonger(cut)
	return out
}

// longLooks holds the working copies lookLonger is at, or is not to look at again yet.
var longLooks = struct {
	sync.Mutex
	paused  []pausedLook
	running sync.WaitGroup // for the test, which must not end before them
}{}

type pausedLook struct {
	Copy
	until time.Time
}

// longLookPause keeps a history that does not fit in a whole request either from being walked at
// every lookup.
const longLookPause = 10 * time.Minute

// lookLonger judges the entries again in the background, each with all the time a request can
// have: together, the slow ones would leave the last too little. A history that does not fit in
// the shorter time of ListedCopies would be cut every time; read once, it is remembered
// (rootsCache). One that is cut again pauses its own copy only: another clone in the folder, or
// another repository, may well fit.
func lookLonger(cut []Listed) {
	longLooks.Lock()
	defer longLooks.Unlock()
	now := time.Now()
	longLooks.paused = slices.DeleteFunc(longLooks.paused, func(p pausedLook) bool { return now.After(p.until) })
	cut = slices.DeleteFunc(cut, func(l Listed) bool {
		return l.Dir == "" || slices.ContainsFunc(longLooks.paused, func(p pausedLook) bool { return p.Same(l.Copy) })
	})
	if len(cut) == 0 {
		return
	}
	for _, l := range cut {
		longLooks.paused = append(longLooks.paused, pausedLook{l.Copy, now.Add(longLookPause)})
	}
	longLooks.running.Add(1)
	go func() {
		defer longLooks.running.Done()
		for _, l := range cut {
			// Its turn can come minutes later, when nobody wants it any more.
			again := l.Still() && views(context.Background(), []Project{{Repos: []Repo{l.entry}}})[0].Repos[0].cut
			longLooks.Lock()
			longLooks.paused = slices.DeleteFunc(longLooks.paused, func(p pausedLook) bool { return p.Same(l.Copy) })
			if again {
				longLooks.paused = append(longLooks.paused, pausedLook{l.Copy, time.Now().Add(longLookPause)})
			}
			longLooks.Unlock()
		}
	}()
}

// Same says whether both are the same working copy under the same path. Without an id an inode number used again
// could make a new copy look like the old one, so the time of its data counts too.
func (l Copy) Same(o Copy) bool {
	return l.Dir == o.Dir && l.Holds(o)
}

// Holds is Same whatever way the path is spelled.
func (l Copy) Holds(o Copy) bool {
	return l.Dir != "" && o.Dir != "" && l.id == o.id && os.SameFile(l.was, o.was) && os.SameFile(l.meta, o.meta) &&
		(l.id != "" || l.meta.ModTime().Equal(o.meta.ModTime()))
}
