package watch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The GitHub discussions sources of ADR 0133 §9 ("Trackers"): new discussions and new comments of a
// repository, and one discussion's comments and answer. They are two sources, as releases and tags
// are, so the engine checks the event types of a ref's own kind: one discussion cannot be asked for
// discussion.created and then wait for it forever.
//
// Subjects: github:o/r/discussions and github:o/r/discussions/<n>.
//
// Reads are GraphQL only (GitHub documents no REST API for discussions), so none is a free 304 and
// each counts against the GitHub source's share of the hourly limit. One read lists the discussions
// with the time each last moved; the comments of a discussion are read only when it did. updatedAt
// alone does not say so: measured, about 1 in 100 public discussions has a comment newer than its
// updatedAt, weeks later still. The list therefore asks for the newest comment's time too (moved).
// An edit and a label move updatedAt as well, and their read then finds no post.
//
// The cursor holds the posts found, numbered as they are found. Watches made at different times
// share it, and each hears the posts written since it was made that it was not told yet (Narrow).

// Event types of the discussions sources.
const (
	EventDiscussionCreated   = "discussion.created"
	EventDiscussionCommented = "discussion.commented"
	EventDiscussionAnswered  = "discussion.answered"
)

// Source names: a repository's discussions, and one discussion.
const (
	DiscussionsKind = "github_discussions"
	DiscussionKind  = "github_discussion"
)

const (
	discussionAfter = 3 * time.Minute
	// discussionBusyAfter is the next read while some discussions that moved are still unread.
	discussionBusyAfter = time.Minute
	// Each read is a counted request, so the watches of a workspace are bounded.
	discussionsMaxWatches = 5
	discussionMaxWatches  = 10
	// discussionReads is how many discussions' comments one poll reads, and discussionPages how many
	// pages of 100 comments of one: a reply can be under any comment, not only a recent one.
	discussionReads = 8
	discussionPages = 5
	// discussionPosts bounds the posts kept of each event type.
	discussionPosts = 100
	// discussionFailLimit is how many reads in a row of one discussion's comments may fail before
	// list_watches shows it.
	discussionFailLimit = 3
	// discussionReadMax bounds the reads of one discussion, so a slow one leaves the others time.
	discussionReadMax = 10 * time.Second
)

var (
	discURLRE  = regexp.MustCompile(`^https://github\.com/(` + relRepo + `)/discussions(?:/([1-9][0-9]{0,9}))?/?(?:[?#].*)?$`)
	discRefRE  = regexp.MustCompile(`^(?:(` + relRepo + `):)?discussions(?:/([1-9][0-9]{0,9}))?$`)
	discSubjRE = regexp.MustCompile(`^github:(` + relRepo + `)/discussions(?:/([1-9][0-9]{0,9}))?$`)
)

const discussionRefHelp = "give a repository's discussions as o/r:discussions or https://github.com/o/r/discussions, " +
	"or one discussion as its https://github.com/o/r/discussions/N URL, o/r:discussions/N, or o/r#N with a discussion.* type"

// matchDiscussionRef reads the forms only a discussion has. n is 0 for a whole repository.
func matchDiscussionRef(ref, defaultRepo string) (repo string, n int, ok bool) {
	ref = strings.TrimSpace(ref)
	if m := discURLRE.FindStringSubmatch(ref); m != nil {
		return m[1], atoi(m[2]), true
	}
	if m := discRefRE.FindStringSubmatch(ref); m != nil {
		return orDefault(m[1], defaultRepo), atoi(m[2]), true
	}
	return "", 0, false
}

// DiscussionsKindFor is the source a reference left at the github default belongs to when it names
// discussions: their own forms always, the pull request shapes (owner/repo#N, #N) when the watch
// asks for a discussion type. Any other reference with a discussion type goes to the repository
// source, whose Resolve says which forms there are. "" otherwise.
func DiscussionsKindFor(ref string, types []string) string {
	if _, n, ok := matchDiscussionRef(ref, "x/x"); ok {
		if n > 0 {
			return DiscussionKind
		}
		return DiscussionsKind
	}
	for _, t := range types {
		if strings.HasPrefix(strings.TrimSpace(t), "discussion.") {
			if ghRefRE.MatchString(strings.TrimSpace(ref)) {
				return DiscussionKind
			}
			return DiscussionsKind
		}
	}
	return ""
}

func discussionsSubject(repo string, n int) SubjectID {
	s := "github:" + repo + "/discussions"
	if n > 0 {
		s += "/" + strconv.Itoa(n)
	}
	return SubjectID(s)
}

// GitHubDiscussions watches a repository's discussions, or one discussion.
type GitHubDiscussions struct {
	GH  *GitHub
	one bool
	// readMax replaces discussionReadMax in tests; 0 is the default.
	readMax time.Duration
}

// NewGitHubDiscussions returns the source for a repository's discussions over gh.
func NewGitHubDiscussions(gh *GitHub) *GitHubDiscussions { return &GitHubDiscussions{GH: gh} }

// NewGitHubDiscussion returns the source for one discussion over gh.
func NewGitHubDiscussion(gh *GitHub) *GitHubDiscussions {
	return &GitHubDiscussions{GH: gh, one: true}
}

func (a *GitHubDiscussions) Kind() string {
	if a.one {
		return DiscussionKind
	}
	return DiscussionsKind
}

func (a *GitHubDiscussions) Types() []string {
	if a.one {
		return []string{EventDiscussionCommented, EventDiscussionAnswered}
	}
	return []string{EventDiscussionCreated, EventDiscussionCommented}
}

// MaxSubscriptions implements SourceLimiter.
func (a *GitHubDiscussions) MaxSubscriptions() int {
	if a.one {
		return discussionMaxWatches
	}
	return discussionsMaxWatches
}

// MinPollInterval keeps the two reads that settle a discussion apart (see discRead).
func (a *GitHubDiscussions) MinPollInterval() time.Duration { return discussionBusyAfter }

func (a *GitHubDiscussions) parseRef(ref, defaultRepo string) (string, int, error) {
	repo, n, ok := matchDiscussionRef(ref, defaultRepo)
	if !ok && a.one {
		if m := ghRefRE.FindStringSubmatch(strings.TrimSpace(ref)); m != nil {
			repo, n, ok = orDefault(m[1], defaultRepo), atoi(m[2]), true
		}
	}
	owner, _, _ := strings.Cut(repo, "/")
	switch {
	case !ok:
		return "", 0, &ErrRefused{discussionRefHelp}
	case (n > 0) != a.one:
		return "", 0, &ErrRefused{"that reference belongs to source " + map[bool]string{true: DiscussionKind, false: DiscussionsKind}[n > 0]}
	case repo == "":
		return "", 0, &ErrRefused{"this form needs a GitHub repository in this session's working copy; name it, as in o/r:discussions or o/r#N"}
	case strings.EqualFold(owner, "orgs"):
		return "", 0, &ErrRefused{"an organization's discussions are those of one of its repositories; give that repository"}
	case !validRepo(repo):
		return "", 0, &ErrRefused{discussionRefHelp}
	}
	return strings.ToLower(repo), n, nil
}

func (a *GitHubDiscussions) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	repo, n, err := a.parseRef(ref, defaultRepo)
	if err != nil {
		return Resolved{}, err
	}
	list, err := a.GH.discussions(ctx, repo, n)
	switch {
	case errors.Is(err, errDiscussionsOff):
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s has discussions turned off", repo)}
	case notFoundAt(err, "discussion"):
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is not a discussion your GitHub connection can read, or the repository has discussions turned off", repo, n)}
	case notFoundAt(err, "repository"):
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s is not a repository your GitHub connection can read", repo)}
	case err != nil:
		return Resolved{}, err
	}
	url := "https://github.com/" + repo + "/discussions"
	if a.one {
		url = list[0].URL
		want := TypesFrom(ctx)
		if len(want) > 0 && !selects(want, EventDiscussionCommented) && !list[0].Category.IsAnswerable && list[0].AnswerChosenAt == "" {
			return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is in a category without answers, so discussion.answered would never come; watch discussion.commented", repo, n)}
		}
	}
	seed, _ := json.Marshal(newDiscCursor(list, a.GH.clock()))
	return Resolved{Subject: discussionsSubject(repo, n), URL: SafeURL(url), Seed: seed}, nil
}

// SeedCursor starts a subject nobody watched yet. On any other the watches hear what was written
// after they were made (Narrow).
func (a *GitHubDiscussions) SeedCursor(cursor, seed json.RawMessage) json.RawMessage {
	if len(cursor) > 0 {
		return cursor
	}
	return seed
}

// discCursor is what one Poll keeps for the next.
type discCursor struct {
	// Since is the newest activity when the subject was first watched, in GitHub's time: what was
	// written before it is history for every watch.
	Since time.Time `json:"since"`
	// Read says how far each listed discussion's comments were read.
	Read map[int]discRead `json:"read,omitempty"`
	// Quiet is the newest activity up to which no watch asked for comments, and Top the newest one
	// of the last poll. Quiet trails by one poll, because a watch that asks for comments can be made
	// while a read that did not know of it is in flight.
	Quiet time.Time `json:"quiet"`
	Top   time.Time `json:"top"`
	// N is the number of the last post found. It starts at the clock's microseconds, which posts are
	// never found as fast as, so a cursor that was lost and started again never numbers a post below
	// one already told. 0 is a cursor that was not seeded.
	N     int        `json:"n"`
	Posts []discPost `json:"posts,omitempty"`
	// Cuts says, by event type, what there was no room to keep.
	Cuts map[string]discCut `json:"cuts,omitempty"`
	// Lost are the posts that were not kept and that a later read could still take for ones it has
	// not seen: not older than what that read goes by (discRead.At, or Top for a discussion itself).
	// Without them a read that starts again counts the same loss twice.
	Lost []discLost `json:"lost,omitempty"`
	// fresh is the last number given out before this poll: no watch was told a higher one.
	fresh int
}

// discLost is a post that was not kept. Num is its discussion, 0 for a discussion itself.
type discLost struct {
	ID  string    `json:"id"`
	Num int       `json:"num,omitempty"`
	At  time.Time `json:"at"`
}

// discussionLost bounds discCursor.Lost, which is about 60 KB of cursor when full. Past it the
// oldest go, and a read that meets one of those again warns once too often.
const discussionLost = 1000

// discCut is when the newest post that was not kept was written, and what there is to say about
// those posts. One as old as At is not taken any more: telling a post twice is worse than missing one
// that turns up behind a hundred newer ones, which the notice then says.
type discCut struct {
	At time.Time `json:"at"`
	// Seq is that post's discPost.Seq.
	Seq    int64      `json:"seq,omitempty"`
	Missed []discMiss `json:"missed,omitempty"`
}

// discMiss is the number and the time of a post that was not kept: a watch misses it when it was not
// told that number and was made before that time.
type discMiss struct {
	N  int       `json:"n"`
	At time.Time `json:"at"`
}

// discussionMisses bounds discCut.Missed.
const discussionMisses = 20

// miss records a post, leaving out every record another one makes unnecessary: whoever misses a post
// also misses one with a higher number and a later time. No watch was told a number above fresh, so
// the posts numbered above it are one record: whoever misses any of them misses the latest one.
// Kept apart, their times fall as their numbers rise and soon reach the bound.
func (c discCut) miss(m discMiss, fresh int) discCut {
	covers := func(a, b discMiss) bool { return a.N >= b.N && !a.At.Before(b.At) }
	if m.N > fresh {
		for _, k := range c.Missed {
			if k.N > fresh {
				m.N = max(m.N, k.N)
				if k.At.After(m.At) {
					m.At = k.At
				}
			}
		}
	}
	if slices.ContainsFunc(c.Missed, func(k discMiss) bool { return covers(k, m) }) {
		return c
	}
	c.Missed = append(slices.DeleteFunc(slices.Clone(c.Missed), func(k discMiss) bool { return covers(m, k) }), m)
	slices.SortFunc(c.Missed, func(a, b discMiss) int { return a.N - b.N }) // and so newest first
	if n := len(c.Missed); n > discussionMisses {
		// One warning too many is better than none.
		c.Missed = append(c.Missed[:n-2], discMiss{N: c.Missed[n-1].N, At: c.Missed[n-2].At})
	}
	return c
}

// discRead is when a discussion had last moved when its comments were read. GitHub's times have whole seconds
// and its answers can trail, so a post of the same second may be missing from that read: Settled
// says a second one, at least MinPollInterval later, was made for the same time.
type discRead struct {
	At      time.Time `json:"at"`
	Settled bool      `json:"settled,omitempty"`
	// Failed counts the reads since that failed.
	Failed int `json:"failed,omitempty"`
	// Next, Pages and Of are a read that ran out of time: the page to go on with, how many were read,
	// and when the discussion had last moved as it began. At moves only once the last page is read.
	Next  string    `json:"next,omitempty"`
	Pages int       `json:"pages,omitempty"`
	Of    time.Time `json:"of,omitzero"`
}

// discPost is a discussion, a comment or a reply (Role). Title, Author and URL are provider text.
type discPost struct {
	N      int       `json:"n"`
	ID     string    `json:"id"`
	Role   string    `json:"role"`
	Num    int       `json:"num"`
	Title  string    `json:"title,omitempty"`
	Author string    `json:"author,omitempty"`
	URL    string    `json:"url,omitempty"`
	At     time.Time `json:"at"`
	// Seq orders the posts of one second, 0 where that order is not known. N does not: an older post
	// can be found later.
	Seq int64 `json:"seq,omitempty"`
}

func newDiscCursor(list []ghDiscussion, now time.Time) discCursor {
	return discCursor{Since: newestUpdate(list), N: int(now.UnixMicro())}
}

func newestUpdate(list []ghDiscussion) time.Time {
	var top time.Time
	for _, d := range list {
		if d.UpdatedAt.After(top) {
			top = d.UpdatedAt
		}
	}
	return top
}

// take numbers and keeps the posts not known yet that were written at or after since. The member's
// own are not news, and one deleted since it was found is dropped. seen is how far an earlier read
// got: a post older than a cut that is not older than that is missing from every notice, and counts
// as not kept. One of the very second of seen may have been read then; Posts and Lost say which.
func (c *discCursor) take(d ghDiscussion, role string, posts []ghPost, since, seen time.Time) {
	typ := postType(role)
	for _, p := range posts {
		known := slices.IndexFunc(c.Posts, func(k discPost) bool { return k.ID == p.ID })
		if p.DeletedAt != "" && known >= 0 {
			c.Posts = slices.Delete(c.Posts, known, known+1)
		}
		if p.ViewerDidAuthor || p.ID == "" || p.DeletedAt != "" || p.CreatedAt.Before(since) || known >= 0 ||
			slices.ContainsFunc(c.Lost, func(l discLost) bool { return l.ID == p.ID }) {
			continue
		}
		if cut := c.Cuts[typ]; cmp.Or(p.CreatedAt.Compare(cut.At), cmp.Compare(p.seq(), cut.Seq)) <= 0 {
			if !p.CreatedAt.Before(seen) {
				c.N++
				c.Cuts[typ] = cut.miss(discMiss{N: c.N, At: p.CreatedAt}, c.fresh)
				c.lose(p.ID, role, d.Number, p.CreatedAt)
			}
			continue
		}
		c.N++
		c.Posts = append(c.Posts, discPost{N: c.N, ID: p.ID, Role: role, Num: d.Number, Title: CleanText(d.Title, noticeTextMax),
			Author: CleanText(p.author(), noticeTextMax), URL: SafeURL(p.URL), At: p.CreatedAt, Seq: p.seq()})
	}
}

// trim drops the oldest posts of each type there is no room for. It runs once a poll's posts are all
// taken: a cut would otherwise hide an older discussion's posts read after a busier one's.
func (c *discCursor) trim() {
	slices.SortStableFunc(c.Posts, func(a, b discPost) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Seq, b.Seq)) })
	for _, typ := range []string{EventDiscussionCreated, EventDiscussionCommented, EventIssueCommented, issueBotPosts} {
		over := -discussionPosts
		for _, p := range c.Posts {
			if p.typ() == typ {
				over++
			}
		}
		c.Posts = slices.DeleteFunc(c.Posts, func(p discPost) bool {
			if p.typ() != typ || over <= 0 {
				return false
			}
			over--
			if c.Cuts == nil {
				c.Cuts = map[string]discCut{}
			}
			cut := c.Cuts[typ].miss(discMiss{N: p.N, At: p.At}, c.fresh)
			cut.At, cut.Seq = p.At, p.Seq
			c.Cuts[typ] = cut
			c.lose(p.ID, p.Role, p.Num, p.At)
			return true
		})
	}
}

func (c *discCursor) lose(id, role string, num int, at time.Time) {
	if role == RoleDiscussion {
		num = 0
	}
	c.Lost = append(c.Lost, discLost{ID: id, Num: num, At: at})
}

// forget drops what of Lost no later read needs: a post older than what that read goes by is taken
// as seen anyway, and one older than the read's since is not looked at.
func (c *discCursor) forget() {
	c.Lost = slices.DeleteFunc(c.Lost, func(l discLost) bool {
		if l.Num == 0 {
			return l.At.Before(c.Top)
		}
		return l.At.Before(c.Read[l.Num].At) || l.At.Before(c.Quiet)
	})
	if over := len(c.Lost) - discussionLost; over > 0 {
		slices.SortStableFunc(c.Lost, func(a, b discLost) int { return a.At.Compare(b.At) })
		c.Lost = slices.Delete(c.Lost, 0, over)
	}
}

const (
	goneDiscussion  = "the discussion was deleted or moved, or it can no longer be read with your GitHub connection"
	goneDiscussions = "the repository was deleted, or its discussions can no longer be read with your GitHub connection"
	goneDiscOff     = "discussions were turned off in the repository"
)

func (a *GitHubDiscussions) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error) {
	m := discSubjRE.FindStringSubmatch(string(subject))
	if m == nil || (m[2] != "") != a.one {
		return nil, raw, Hint{}, fmt.Errorf("not a %s subject: %s", a.Kind(), subject)
	}
	repo, num := m[1], atoi(m[2])
	list, err := a.GH.discussions(ctx, repo, num)
	switch {
	case errors.Is(err, errDiscussionsOff):
		return nil, raw, Hint{}, &ErrGone{goneDiscOff}
	case notFoundAt(err, "discussion"):
		return nil, raw, Hint{}, &ErrGone{goneDiscussion}
	case notFoundAt(err, "repository"):
		return nil, raw, Hint{}, &ErrGone{goneDiscussions}
	case err != nil:
		return nil, raw, Hint{}, err
	}
	var cur discCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if cur.N == 0 {
		// No seed (a lost state): what is there is history, the newest activity included.
		cur = newDiscCursor(list, a.GH.clock())
		cur.Since = cur.Since.Add(time.Second)
	}
	cur.fresh = cur.N
	if !a.one {
		for _, d := range list {
			cur.take(d, RoleDiscussion, []ghPost{d.ghPost}, cur.Since, cur.Top)
		}
	}
	hint := Hint{After: discussionAfter}
	top := newestUpdate(list)
	if want == nil || selects(want, EventDiscussionCommented) {
		// What could not be read keeps nothing else from being told: it shows in list_watches. A
		// rate limit is the connection's, so the next list read waits it out.
		more, err := a.readComments(ctx, repo, list, &cur)
		if more {
			hint.After = discussionBusyAfter
		}
		if err != nil {
			hint.Partial = err.Error()
		}
	} else {
		cur.Read, cur.Quiet = nil, cur.Top
	}
	cur.Top = top
	cur.trim()
	cur.forget()

	at := a.GH.clock().UTC()
	var evs []Event
	event := func(typ string) Event {
		ref := repo
		if a.one {
			ref = fmt.Sprintf("%s#%d", repo, num)
		}
		return Event{Source: a.Kind(), Subject: subject, Type: typ, Version: strconv.Itoa(cur.N), At: at, Ref: ref}
	}
	for _, typ := range []string{EventDiscussionCreated, EventDiscussionCommented} {
		if cur.has(func(t string) bool { return t == typ }) {
			evs = append(evs, event(typ)) // Narrow words it for each watch
		}
	}
	if a.one && list[0].AnswerChosenAt != "" {
		ev := event(EventDiscussionAnswered)
		// Marked, taken back and marked again is a new answer.
		ev.Version = list[0].AnswerChosenAt
		ev.Summary = fmt.Sprintf("An answer was marked in discussion %s.", ev.Ref)
		if p := list[0].Answer; p != nil {
			ev.Data = []DataItem{{Text: "answer by " + p.author(), URL: SafeURL(p.URL), Role: RoleAnswer, Name: p.author()}}
		}
		evs = append(evs, ev)
	}
	out, _ := json.Marshal(cur)
	return evs, out, hint, nil
}

// readComments reads the comments of the listed discussions that moved since they were last read,
// the least recently moved first and those that failed before last but for one, so one GitHub cannot
// answer for does not keep the others waiting. more says some are left for the next poll; err is a rate limit,
// or the failure of a discussion that could not be read discussionFailLimit times in a row.
func (a *GitHubDiscussions) readComments(ctx context.Context, repo string, list []ghDiscussion, cur *discCursor) (more bool, err error) {
	since := cur.Since
	if cur.Quiet.After(since) {
		since = cur.Quiet
	}
	next, failed := map[int]discRead{}, map[int]error{}
	var due []ghDiscussion
	for _, d := range list {
		r, ok := cur.Read[d.Number]
		if ok {
			next[d.Number] = r
		}
		if !ok && d.UpdatedAt.Before(since) || r.Settled && !d.UpdatedAt.After(r.At) {
			continue
		}
		due = append(due, d)
	}
	cur.Read = next
	slices.SortStableFunc(due, func(x, y ghDiscussion) int {
		if fx, fy := next[x.Number].Failed > 0, next[y.Number].Failed > 0; fx != fy {
			if fx {
				return 1
			}
			return -1
		}
		return cmp.Or(next[x.Number].Failed-next[y.Number].Failed, x.UpdatedAt.Compare(y.UpdatedAt))
	})
	// The second read is for one that failed, however many others are waiting: further back, the time
	// of a poll could end before its turn.
	if i := slices.IndexFunc(due, func(d ghDiscussion) bool { return next[d.Number].Failed > 0 }); i > 1 {
		d := due[i]
		due = slices.Insert(slices.Delete(due, i, i+1), 1, d)
	}
	for i, d := range due {
		if i == discussionReads || ctx.Err() != nil {
			more = true
			break
		}
		limit := cmp.Or(a.readMax, discussionReadMax)
		// When the list left little of the poll, the first read gets at most half of it, so the
		// second one, which is for one that failed, gets the rest.
		if end, ok := ctx.Deadline(); ok && i == 0 && len(due) > 1 && next[due[1].Number].Failed > 0 {
			limit = min(limit, time.Until(end)/2)
		}
		dctx, cancel := context.WithTimeout(ctx, limit)
		r, pages, rerr := a.readPages(dctx, repo, d, next[d.Number], since, cur)
		late := errors.Is(dctx.Err(), context.DeadlineExceeded)
		cancel()
		if pages > 0 {
			next[d.Number] = r
		}
		var rl *ErrRateLimited
		switch {
		case errors.As(rerr, &rl):
			return true, rerr
		case errors.Is(ctx.Err(), context.Canceled):
			return true, nil // the Agent is stopping
		case notFoundAt(rerr, "discussion"):
			// Deleted since the list was read; the next list says so.
		case rerr != nil && late && pages > 0:
			more = true // the next poll goes on from there
			continue
		case rerr != nil:
			if r.Failed == 0 {
				log.Printf("watch: comments of discussion %s#%d: %v", repo, d.Number, rerr)
			}
			if r.Failed++; r.Failed%discussionFailLimit == 0 {
				r.Next, r.Pages = "", 0 // in case it is the page's cursor that does not work
			}
			next[d.Number] = r
		}
		if rerr != nil {
			failed[d.Number] = rerr
		}
	}
	for _, d := range due {
		if n := next[d.Number].Failed; n >= discussionFailLimit {
			err = fmt.Errorf("the comments of discussion #%d could not be read %d times", d.Number, n)
			if last := failed[d.Number]; last != nil {
				err = fmt.Errorf("%w: %w", err, last)
			}
			break
		}
	}
	return more, err
}

// readPages reads the comments of d from where r left off and takes them, and returns r as it stands
// after the pages it read.
func (a *GitHubDiscussions) readPages(ctx context.Context, repo string, d ghDiscussion, r discRead, since time.Time, cur *discCursor) (_ discRead, pages int, err error) {
	for {
		p, err := a.GH.discussionPage(ctx, repo, d.Number, r.Next)
		if err != nil {
			return r, pages, err
		}
		cur.take(d, RoleComment, p.comments, since, r.At)
		cur.take(d, RoleReply, p.replies, since, r.At)
		if r.Pages == 0 {
			r.Of = p.moved
		}
		pages++
		r.Pages++
		if r.Next = p.before; r.Next == "" || r.Pages >= discussionPages {
			// An answer that trails the list leaves At behind it, so the discussion stays due.
			return discRead{At: r.Of, Settled: r.At.Equal(r.Of)}, pages, nil
		}
	}
}

// typ is the event type a post belongs to.
func (p discPost) typ() string { return postType(p.Role) }

func postType(role string) string {
	switch role {
	case RoleDiscussion:
		return EventDiscussionCreated
	case postIssue:
		return EventIssueCommented
	case postIssueBot:
		return issueBotPosts
	}
	return EventDiscussionCommented
}

// has reports whether there is anything to say about the posts of the types is selects.
func (c *discCursor) has(is func(typ string) bool) bool {
	for typ, cut := range c.Cuts {
		if is(typ) && len(cut.Missed) > 0 {
			return true
		}
	}
	return slices.ContainsFunc(c.Posts, func(p discPost) bool { return is(p.typ()) })
}

// unheard is what a watch made at made and last told number last did not hear of the posts of the
// types is selects: the posts, the highest number among them, and whether some were not kept. A post
// of the watch's own second counts as after it, as for an issue's events.
func (c *discCursor) unheard(is func(typ string) bool, last int, made time.Time) (news []discPost, upTo int, missing bool) {
	after := func(t time.Time) bool { return t.Truncate(time.Second).Add(time.Second).After(made) }
	for _, p := range c.Posts {
		if p.N > last && is(p.typ()) && after(p.At) {
			news = append(news, p)
			upTo = max(upTo, p.N)
		}
	}
	for typ, cut := range c.Cuts {
		for _, m := range cut.Missed {
			if is(typ) && m.N > last && after(m.At) {
				missing, upTo = true, max(upTo, m.N)
			}
		}
	}
	return news, upTo, missing
}

// sumPosts words the summary of a notice about n posts in where.
func (ev *Event) sumPosts(n int, one, many, where string, missing bool) {
	if n > 0 {
		ev.Summary = plural(n, one, many) + " in " + where + "."
	} else {
		ev.Summary = "There were " + many + " in " + where + "."
	}
	if missing {
		ev.Summary += " Some may be missing here: there were too many to keep."
		ev.Result = "incomplete"
	}
}

// Narrow implements Narrower: a watch hears the posts written since it was made that it was not
// told yet.
func (a *GitHubDiscussions) Narrow(ev Event, cursor json.RawMessage, sub Subscription, told string) (Event, bool) {
	if ev.Type == EventDiscussionAnswered {
		return ev, true
	}
	var cur discCursor
	if json.Unmarshal(cursor, &cur) != nil {
		return ev, false
	}
	news, upTo, missing := cur.unheard(func(t string) bool { return t == ev.Type }, atoi(told), sub.Created)
	if len(news) == 0 && !missing {
		return ev, false
	}
	ev.Version = strconv.Itoa(upTo)
	ev.Data = nil
	for _, p := range newestPerDiscussion(news) {
		what := fmt.Sprintf("discussion #%d by %s: %s", p.Num, p.Author, p.Title)
		if p.Role != RoleDiscussion {
			what = fmt.Sprintf("%s by %s on #%d: %s", p.Role, p.Author, p.Num, p.Title)
		}
		ev.Data = append(ev.Data, DataItem{Text: what, URL: p.URL, Role: p.Role, Name: fmt.Sprintf("%s · #%d %s", p.Author, p.Num, p.Title)})
	}
	one, many, where := "new comment or reply", "new comments and replies", "the discussions of "+ev.Ref
	switch {
	case ev.Type == EventDiscussionCreated:
		one, many, where = "new discussion", "new discussions", ev.Ref
	case a.one:
		where = "discussion " + ev.Ref
	}
	ev.sumPosts(len(news), one, many, where, missing)
	return ev, true
}

// postsCover reports whether the notice of ev tells everything p's own would: every post of p is in
// ev, the ones p's notice shows are shown, and a warning of missing ones is there too.
func postsCover(ev, p Event) bool {
	in := func(d DataItem, list []DataItem) bool { return slices.ContainsFunc(list, d.same) }
	for i, d := range p.Data {
		if !in(d, ev.Data) || i < dataShown(p.Data) && !in(d, ev.Data[:dataShown(ev.Data)]) {
			return false
		}
	}
	return p.Result == "" || p.Result == ev.Result
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// newestPerDiscussion orders posts newest first, with the newest of each discussion before the
// rest: a notice shows only the first few, and should name every discussion it can.
func newestPerDiscussion(posts []discPost) []discPost {
	slices.SortStableFunc(posts, func(a, b discPost) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.Seq, a.Seq), b.N-a.N) })
	seen := map[int]bool{}
	var first, rest []discPost
	for _, p := range posts {
		if seen[p.Num] {
			rest = append(rest, p)
			continue
		}
		seen[p.Num] = true
		first = append(first, p)
	}
	return append(first, rest...)
}

// ghPost is what a discussion, a comment and a reply have in common.
type ghPost struct {
	ID              string    `json:"id"`
	URL             string    `json:"url"`
	CreatedAt       time.Time `json:"createdAt"`
	DeletedAt       string    `json:"deletedAt"` // comments and replies only
	ViewerDidAuthor bool      `json:"viewerDidAuthor"`
	Author          *struct {
		Typename string `json:"__typename"` // read for an issue's comments only
		Login    string `json:"login"`
	} `json:"author"`
	// Seq is GitHub's number of the post, read for an issue's comments only.
	Seq json.Number `json:"fullDatabaseId"`
}

func (p ghPost) seq() int64 {
	n, _ := p.Seq.Int64()
	return n
}

// author is the login, or GitHub's name for a deleted account, which the API answers as null.
func (p ghPost) author() string {
	if p.Author == nil {
		return "ghost"
	}
	return p.Author.Login
}

// moved is when a discussion last moved: its updatedAt, or its newest comment when that is newer.
// Comments come oldest first.
func moved(updatedAt time.Time, newest *ghPost) time.Time {
	if newest != nil && newest.CreatedAt.After(updatedAt) {
		return newest.CreatedAt
	}
	return updatedAt
}

type ghDiscussion struct {
	ghPost
	Number int    `json:"number"`
	Title  string `json:"title"`
	// UpdatedAt is GitHub's as decoded, and what moved makes of it once discussions returns it.
	UpdatedAt time.Time `json:"updatedAt"`
	Comments  struct {
		Nodes []ghPost `json:"nodes"`
	} `json:"comments"`
	AnswerChosenAt string  `json:"answerChosenAt"`
	Answer         *ghPost `json:"answer"`
	Category       struct {
		IsAnswerable bool `json:"isAnswerable"`
	} `json:"category"`
}

const (
	discPostFields = `id url createdAt viewerDidAuthor author{login}`
	discListQuery  = `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){hasDiscussionsEnabled ` +
		`discussions(first:100,orderBy:{field:UPDATED_AT,direction:DESC}){nodes{` + discPostFields + ` number title updatedAt comments(last:1){nodes{createdAt}}}}}}`
	discOneQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){hasDiscussionsEnabled ` +
		`discussion(number:$number){` + discPostFields + ` number title updatedAt comments(last:1){nodes{createdAt}} answerChosenAt answer{` + discPostFields + `} category{isAnswerable}}}}`
	// The newest 30 replies of each comment: more between two reads of one thread are not all seen.
	discCommentsQuery = `query($owner:String!,$name:String!,$number:Int!,$before:String){repository(owner:$owner,name:$name){` +
		`discussion(number:$number){updatedAt comments(last:100,before:$before){pageInfo{hasPreviousPage startCursor} ` +
		`nodes{` + discPostFields + ` deletedAt replies(last:30){nodes{` + discPostFields + ` deletedAt}}}}}}}`
)

var errDiscussionsOff = errors.New("the repository has discussions turned off")

// discussions reads discussion n, or for 0 the repository's hundred most recently active ones.
func (g *GitHub) discussions(ctx context.Context, repo string, n int) ([]ghDiscussion, error) {
	owner, name, _ := strings.Cut(repo, "/")
	vars, query := map[string]any{"owner": owner, "name": name}, discListQuery
	if n > 0 {
		vars["number"], query = n, discOneQuery
	}
	var ans struct {
		Repository *struct {
			HasDiscussionsEnabled bool `json:"hasDiscussionsEnabled"`
			Discussions           struct {
				Nodes []ghDiscussion `json:"nodes"`
			} `json:"discussions"`
			Discussion *ghDiscussion `json:"discussion"`
		} `json:"repository"`
	}
	if err := g.graphQL(ctx, query, vars, &ans); err != nil {
		return nil, err
	}
	settle := func(list []ghDiscussion) []ghDiscussion {
		for i := range list {
			list[i].UpdatedAt = moved(list[i].UpdatedAt, last(list[i].Comments.Nodes))
		}
		return list
	}
	switch r := ans.Repository; {
	case r == nil:
		return nil, fmt.Errorf("GitHub's GraphQL answer has no repository %s", repo)
	case !r.HasDiscussionsEnabled:
		return nil, errDiscussionsOff
	case n == 0:
		return settle(r.Discussions.Nodes), nil
	case r.Discussion == nil:
		return nil, fmt.Errorf("GitHub's GraphQL answer has no discussion %s#%d", repo, n)
	default:
		return settle([]ghDiscussion{*r.Discussion}), nil
	}
}

func last(posts []ghPost) *ghPost {
	if len(posts) == 0 {
		return nil
	}
	return &posts[len(posts)-1]
}

// discPage is one page of a discussion's comments with their replies. moved is when the discussion
// last moved, of use on the newest page only, and before the cursor of the page before it, "" for none.
type discPage struct {
	moved             time.Time
	comments, replies []ghPost
	before            string
}

// discussionPage reads the page of discussion n's comments that ends before a cursor, the newest one
// for "".
func (g *GitHub) discussionPage(ctx context.Context, repo string, n int, before string) (discPage, error) {
	owner, name, _ := strings.Cut(repo, "/")
	vars := map[string]any{"owner": owner, "name": name, "number": n}
	if before != "" {
		vars["before"] = before
	}
	var ans struct {
		Repository *struct {
			Discussion *struct {
				UpdatedAt time.Time `json:"updatedAt"`
				Comments  struct {
					PageInfo struct {
						HasPreviousPage bool   `json:"hasPreviousPage"`
						StartCursor     string `json:"startCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						ghPost
						Replies struct {
							Nodes []ghPost `json:"nodes"`
						} `json:"replies"`
					} `json:"nodes"`
				} `json:"comments"`
			} `json:"discussion"`
		} `json:"repository"`
	}
	if err := g.graphQL(ctx, discCommentsQuery, vars, &ans); err != nil {
		return discPage{}, err
	}
	if ans.Repository == nil || ans.Repository.Discussion == nil {
		return discPage{}, fmt.Errorf("GitHub's GraphQL answer has no discussion %s#%d", repo, n)
	}
	d := ans.Repository.Discussion
	var p discPage
	for _, c := range d.Comments.Nodes {
		p.comments = append(p.comments, c.ghPost)
		p.replies = append(p.replies, c.Replies.Nodes...)
	}
	p.moved = moved(d.UpdatedAt, last(p.comments))
	if d.Comments.PageInfo.HasPreviousPage {
		p.before = d.Comments.PageInfo.StartCursor
	}
	return p, nil
}

// notFoundAt reports whether err is GraphQL's answer that the field at the end of its path (the
// repository, or the discussion in it) does not exist for the member's connection.
func notFoundAt(err error, field string) bool {
	var ge *gqlError
	return errors.As(err, &ge) && ge.Type == "NOT_FOUND" && ge.Field == field
}
