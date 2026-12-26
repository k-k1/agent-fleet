package assistfacts

import (
	"context"
	"path/filepath"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// copyParallelism bounds the git processes of one collection: the host is shared and short of
// memory.
const copyParallelism = 4

// copyFacts answers the working copies that hold work no remote was seen to have, one fact per
// copy however many sessions share it. A copy in which any session is busy is left out: its work
// is under way, not left behind.
func (v *view) copyFacts(ctx context.Context, whole bool) ([]Fact, Source) {
	src := Source{Name: SourceWorkingCopies, Read: whole, ObservedAt: v.at}
	type copyOf struct {
		dir  string
		rows []session.Session
		busy bool
	}
	var order []string
	byDir := map[string]*copyOf{}
	for _, s := range v.rows {
		if gone(s) || s.Dir == "" {
			continue
		}
		c := byDir[s.Dir]
		if c == nil {
			c = &copyOf{dir: s.Dir}
			byDir[s.Dir] = c
			order = append(order, s.Dir)
		}
		c.rows = append(c.rows, s)
		if s.Alive && ((s.State != "" && s.State != "idle") || s.BackgroundBusy) {
			c.busy = true
		}
	}

	type read struct {
		kind  string
		facts gitx.CopyFacts
		err   error
	}
	reads := make([]read, len(order))
	sem := make(chan struct{}, copyParallelism)
	var wg sync.WaitGroup
	for i, dir := range order {
		if byDir[dir].busy {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				reads[i] = read{kind: "git", err: ctx.Err()}
				return
			}
			r := read{kind: v.r.CopyKind(dir)}
			if r.kind == "git" {
				r.facts, r.err = v.r.Copy(dir)
			}
			reads[i] = r
		}()
	}
	wg.Wait()

	var out []Fact
	for i, dir := range order {
		c, r := byDir[dir], reads[i]
		key, folder := copyKey(c.rows[0]), filepath.Base(dir)
		switch {
		case c.busy || r.kind == "":
			continue
		case r.kind != "git":
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: folder})
			continue
		case r.err != nil:
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnreadable, Subject: folder})
			continue
		}
		var why []string
		if r.facts.Dirty {
			why = append(why, "uncommitted")
		}
		if r.facts.Head != "" && !r.facts.OnRemote && !mergedHead(c.rows, r.facts.Head) {
			if r.facts.HasRemote {
				why = append(why, "unpushed")
			} else {
				why = append(why, "no_remote")
			}
		}
		if len(why) == 0 {
			continue
		}
		f := Fact{Key: key, Kind: KindWorkingCopy, Reasons: why, Folder: folder, Branch: r.facts.Branch,
			ObservedAt: v.at, Seen: SeenNow, source: SourceWorkingCopies, mark: mark{State: join(why), Detail: r.facts.Head}}
		for _, s := range c.rows {
			f.Sessions = append(f.Sessions, ref(s))
		}
		out = append(out, f)
	}
	return out, src
}

// copyKey uses the copy's own id when it has one: a folder can be deleted and another cloned under
// its name.
func copyKey(s session.Session) string {
	if s.WorkingCopyID != "" {
		return "copy:" + s.WorkingCopyID
	}
	return "copy:" + s.Dir
}

// mergedHead reports that head is what a merged pull request of these sessions ended on. A squash
// merge followed by the deletion of the branch leaves such a commit on no remote ref, although
// nothing of it is lost.
func mergedHead(rows []session.Session, head string) bool {
	for _, s := range rows {
		if s.PR != nil && s.PR.State == "merged" && s.PR.Head != "" && s.PR.Head == head {
			return true
		}
	}
	return false
}
