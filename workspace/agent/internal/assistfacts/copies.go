package assistfacts

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// copyParallelism bounds the git processes of one collection: the host is shared and short of
// memory.
const copyParallelism = 4

// copyTimeout bounds one working copy, so that one on a mount that hangs is a gap and not the end
// of the whole collection.
const copyTimeout = 15 * time.Second

// stateless reports a kind that has no agent and so never says that it is idle.
func stateless(s session.Session) bool {
	return s.Kind == session.KindShell || s.Kind == session.KindSSM
}

// busy reports a session that has work under way or waits for the member.
func busy(s session.Session) bool {
	return s.Alive && ((s.State != "idle" && !stateless(s)) || s.BackgroundBusy)
}

// copyFacts answers the working copies that hold work no remote was seen to have, one fact per
// copy however many sessions share it. A copy in which any session is busy is a gap: its work is
// under way, not left behind, and not gone either. A shell never says whether it is busy; a copy with
// one open is told as it is now, because a gap would hide its work for as long as the shell stays up.
func (v *view) copyFacts(ctx context.Context, whole bool) ([]Fact, Source) {
	src := Source{Name: SourceWorkingCopies, Read: whole, ObservedAt: v.at}
	type copyOf struct {
		dir  string
		id   string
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
		if c.id == "" {
			c.id = s.WorkingCopyID
		}
		if busy(s) {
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
			var r read
			if r.kind, r.err = v.r.CopyKind(dir); r.err == nil && r.kind == "git" {
				one, cancel := context.WithTimeout(ctx, copyTimeout)
				defer cancel()
				r.facts, r.err = v.r.Copy(one, dir)
			}
			reads[i] = r
		}()
	}
	wg.Wait()

	var out []Fact
	for i, dir := range order {
		c, r := byDir[dir], reads[i]
		key, folder := copyKey(dir), filepath.Base(dir)
		switch {
		case c.busy:
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapBusy, Subject: folder})
			continue
		case r.err != nil:
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnreadable, Subject: folder})
			continue
		case r.kind == "":
			continue
		case r.kind != "git":
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: folder})
			continue
		}
		var why, unknown []string
		if r.facts.Dirty {
			why = append(why, "uncommitted")
		}
		if r.facts.Head != "" && !r.facts.OnRemote && !mergedHead(c.rows, r.facts.Head) {
			switch {
			case !r.facts.HasRemote:
				why = append(why, "no_remote")
			case mergeUnread(c.rows):
				unknown = []string{"unpushed"}
				src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: folder})
			default:
				why = append(why, "unpushed")
			}
		}
		if len(why)+len(unknown) == 0 {
			continue
		}
		f := Fact{Key: key, Kind: KindWorkingCopy, Reasons: why, Folder: folder, Branch: r.facts.Branch,
			ObservedAt: v.at, Seen: SeenNow, source: SourceWorkingCopies, mark: mark{State: join(why), Detail: r.facts.Head, Of: c.id}, unknown: unknown}
		for _, s := range c.rows {
			f.Sessions = append(f.Sessions, ref(s))
		}
		out = append(out, f)
	}
	return out, src
}

// copyKey is the folder, not the copy's own id: the id reads as "" when its marker cannot be read,
// which would make another fact of the same work. A known id tells a new clone in the folder from the
// one before it (mark.Of).
func copyKey(dir string) string { return "copy:" + dir }

// mergeUnread reports that a pull request of these sessions is recorded merged while the one of the
// branch checked out was not read yet (after an Agent start). Its head is not in the record, so
// whether an unpushed commit is the one that was merged cannot be told.
func mergeUnread(rows []session.Session) bool {
	for _, s := range rows {
		if s.PR != nil && s.PR.State == "merged" && s.PR.Head == "" {
			return true // merged by a read that names no commit (branchpr.Cache.Display)
		}
		if !s.PRUnread {
			continue
		}
		for _, l := range s.Links {
			if l.State == "merged" && (l.Facts == nil || l.Facts.Head == "") {
				return true
			}
		}
	}
	return false
}

// mergedHead reports that head is what a merged pull request of these sessions ended on. A squash
// merge followed by the deletion of the branch leaves such a commit on no remote ref, although
// nothing of it is lost.
func mergedHead(rows []session.Session, head string) bool {
	for _, s := range rows {
		if s.PR != nil && s.PR.State == "merged" && s.PR.Head != "" && s.PR.Head == head {
			return true
		}
		for _, l := range s.Links {
			if l.State == "merged" && l.Facts != nil && l.Facts.Head == head {
				return true
			}
		}
	}
	return false
}
