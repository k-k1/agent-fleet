package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The comments of the GitHub issues source: a session waits for a reply on an issue. The rules are
// those of discussion.commented, and so is the bookkeeping (discCursor): the subject's cursor holds
// the comments found, numbered as they are found, and Narrow gives each watch the ones written since
// it was made that it was not told, as one notice without their text.
//
// Reads: GraphQL, because only there GitHub says whether the member wrote a comment and whether a
// bot did. They are made only when the issue's REST answer changed (a new comment moves its count
// and its updated_at), so an issue nobody writes on still costs nothing.

const (
	// EventIssueCommented is a new comment by a person, and EventIssueCommentedAny by anyone, bots
	// included. A bot often comments on every new issue, and that would use up a watch that waits for
	// one reply, so hearing bots is what the caller has to ask for.
	EventIssueCommented    = "issue.commented"
	EventIssueCommentedAny = "issue.commented.any"
)

// The roles a comment on an issue is kept under. People's and bots' comments are bounded apart, so
// a bot that writes a lot never pushes out a person's.
const (
	postIssue    = "issue"
	postIssueBot = "issue_bot"
	// issueBotPosts is the type the bots' comments are kept under; no event has it.
	issueBotPosts = "issue.commented.bot"
	// issueUnread is where the comments that were never read are counted. Whose they were is not
	// known, so they add a warning to a notice and never make one.
	issueUnread = "issue.commented.unread"
)

// issueCommentReads is how many reads one state of the issue gets at most, while GraphQL's answers
// stay behind REST's. The wait doubles from issueConfirmAfter, so the last is about two hours after
// the first.
const issueCommentReads = 8

// asksComments reports whether one of patterns asks for typ, a comment type. issue.* does not: a
// session that waits for the close must not be woken by a comment.
func asksComments(patterns []string, typ string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return p != "issue.*" && MatchType(p, typ) })
}

// issueTalk is what the comment reads keep. In the embedded cursor, Read[n].At is the newest
// comment of the last whole read, and Quiet and Top are not used.
type issueTalk struct {
	discCursor
	// ETag is the REST answer the comments were last read for, ReadAt when and Reads how often.
	// Settled says no further read is due for it. GraphQL can trail REST, so one read is not enough:
	// a comment it lacks would stay unseen until the issue changes again.
	ETag    string    `json:"etag,omitempty"`
	ReadAt  time.Time `json:"read_at,omitzero"`
	Reads   int       `json:"reads,omitempty"`
	Settled bool      `json:"settled,omitempty"`
	// Last is the id of the newest comment of the last whole read. Times have whole seconds, and
	// alone do not say where that read got.
	Last string `json:"last,omitempty"`
	// Short is how many comments REST counted more than GraphQL when they last settled.
	Short int `json:"short,omitempty"`
	// Cut counts the reads since the last whole one that failed after their newest page. From
	// discussionFailLimit on, Partial is set and what they had is taken, but Last and Read stay, so
	// that the older comments are still found once their page answers.
	Cut     int  `json:"cut,omitempty"`
	Partial bool `json:"partial,omitempty"`
}

func newIssueTalk(since, now time.Time) issueTalk {
	return issueTalk{discCursor: discCursor{Since: since, N: int(now.UnixMicro())}}
}

// SeedCursor implements CursorSeeder: comments older than the issue's updated_at at the first watch
// are history for every watch. A cursor that has its comments part keeps it, since each watch hears
// only what was written after it was made (Narrow).
func (a *GitHubIssues) SeedCursor(cursor, seed json.RawMessage) json.RawMessage {
	var cur issueCursor
	if len(cursor) > 0 && json.Unmarshal(cursor, &cur) != nil || cur.Talk.N != 0 || json.Unmarshal(seed, &cur.Talk) != nil {
		return cursor
	}
	out, _ := json.Marshal(cur)
	return out
}

// pollComments brings cur's comments up to date with its REST answer. prev is the updated_at of the
// REST answer before that one, zero for none. The error is for list_watches only: what could not be
// read is due again at the next poll, and holds nothing else back.
func (a *GitHubIssues) pollComments(ctx context.Context, repo string, n int, cur *issueCursor, prev time.Time, want []string) error {
	c := &cur.Talk
	if c.N == 0 {
		// No seed: a cursor an older Agent saved, or a lost one, for which what is there is history.
		since := prev
		if since.IsZero() {
			since = rfcTime(cur.Issue.Val.UpdatedAt).Add(time.Second)
		}
		*c = newIssueTalk(since, a.GH.clock())
	}
	if want != nil && !asksComments(want, EventIssueCommented) && !asksComments(want, EventIssueCommentedAny) {
		return nil
	}
	c.fresh = c.N
	err := a.readComments(ctx, repo, n, cur)
	c.trim()
	c.forget()
	return err
}

// readComments reads the comments when a read is due and takes the new ones. It answers a rate
// limit at once and any other failure after discussionFailLimit in a row.
func (a *GitHubIssues) readComments(ctx context.Context, repo string, n int, cur *issueCursor) error {
	c, now := &cur.Talk, a.GH.clock()
	again := c.ETag != "" && c.ETag == cur.Issue.ETag
	if again && (c.Settled || now.Before(c.ReadAt.Add(issueConfirmAfter<<max(c.Reads-1, 0)))) {
		return nil
	}
	got, err := a.commentsSince(ctx, repo, n, c)
	var rl *ErrRateLimited
	switch {
	case errors.As(err, &rl):
		return err
	case errors.Is(ctx.Err(), context.Canceled):
		return nil // the Agent is stopping
	case err != nil:
		r := c.Read[n]
		if r.Failed++; r.Failed == 1 {
			log.Printf("watch: comments of issue %s#%d: %v", repo, n, err)
		}
		c.Read = map[int]discRead{n: r}
		if len(got.posts) > 0 {
			if c.Cut++; c.Cut >= discussionFailLimit {
				// An older page that never answers must not hold the newer comments back for good.
				c.Partial = true
				c.takeComments(n, got.posts)
			}
		}
		if r.Failed < discussionFailLimit {
			return nil
		}
		return fmt.Errorf("the issue's comments could not be read %d times: %w", r.Failed, err)
	}
	c.Cut, c.Partial = 0, false
	c.takeComments(n, got.posts)
	if got.gap {
		if c.Cuts == nil {
			c.Cuts = map[string]discCut{}
		}
		c.N++
		c.Cuts[issueUnread] = c.Cuts[issueUnread].miss(discMiss{N: c.N, At: got.posts[0].CreatedAt}, c.fresh)
	}
	seen := c.Read[n].At
	if k := len(got.posts); k > 0 {
		c.Last = got.posts[k-1].ID
		if at := got.posts[k-1].CreatedAt; at.After(seen) {
			seen = at
		}
	}
	c.Read = map[int]discRead{n: {At: seen}}

	if !again {
		c.ETag, c.Reads, c.Settled = cur.Issue.ETag, 0, false
	}
	c.Reads++
	c.ReadAt = now
	// REST's count and GraphQL's differ for good on some issues, so only a difference that grew says
	// that GraphQL lacks a comment. The first one cannot be told from such a difference, and costs
	// the issue the full number of reads once.
	short := cur.Issue.Val.Comments - got.total
	behind := got.updated.Before(rfcTime(cur.Issue.Val.UpdatedAt)) || short > c.Short
	if c.Settled = c.Reads > 1 && !behind || c.Reads >= issueCommentReads; c.Settled {
		c.Short = short
	}
	return nil
}

// takeComments takes the comments of one read, oldest first.
func (c *issueTalk) takeComments(n int, posts []ghPost) {
	for _, p := range posts {
		role := postIssue
		if p.isBot() {
			role = postIssueBot
		}
		c.take(ghDiscussion{Number: n}, role, []ghPost{p}, c.Since, c.Read[n].At)
	}
}

// issueComments are the comments of one read, oldest first, with the issue's updated_at and number
// of comments in the newest page's answer. gap says that comments older than these were not read
// although the last read had not met them.
type issueComments struct {
	posts   []ghPost
	updated time.Time
	total   int
	gap     bool
}

// commentsSince reads from the newest page back to where the last whole read got. Nothing is taken
// before every page is read: a watch told the newest page's comments could end without the rest. On
// an error it returns the pages it has.
func (a *GitHubIssues) commentsSince(ctx context.Context, repo string, n int, c *issueTalk) (got issueComments, err error) {
	floor := c.Since
	if at := c.Read[n].At; at.After(floor) {
		floor = at
	}
	before := ""
	for page := 1; ; page++ {
		p, err := a.GH.issueCommentPage(ctx, repo, n, before)
		if err != nil {
			return got, err
		}
		if page == 1 {
			got.updated, got.total = p.updated, p.total
		}
		got.posts = append(p.posts, got.posts...)
		if p.before == "" || len(p.posts) == 0 || p.posts[0].CreatedAt.Before(floor) ||
			c.Last != "" && slices.ContainsFunc(p.posts, func(x ghPost) bool { return x.ID == c.Last }) {
			return got, nil
		}
		if page == discussionPages {
			got.gap = true
			return got, nil
		}
		before = p.before
	}
}

// events are the comment events, on the pattern of ev. Narrow words them for each watch.
func (c *issueTalk) events(ev Event) []Event {
	var out []Event
	for _, typ := range []string{EventIssueCommented, EventIssueCommentedAny} {
		if c.has(func(t string) bool { return issueCommentType(typ, t) }) {
			ev.Type, ev.Version = typ, strconv.Itoa(c.N)
			out = append(out, ev)
		}
	}
	return out
}

// issueCommentType reports whether an event of type typ is about the comments kept under kept.
func issueCommentType(typ, kept string) bool {
	return kept == EventIssueCommented || typ == EventIssueCommentedAny && kept == issueBotPosts
}

func isIssueComment(typ string) bool {
	return typ == EventIssueCommented || typ == EventIssueCommentedAny
}

// Narrow implements Narrower for the comment types: a watch hears the comments written since it was
// made that it was not told yet, those of its own second included. A watch that asks for both types
// hears only the wider one, or each comment of a person would come twice.
func (a *GitHubIssues) Narrow(ev Event, cursor json.RawMessage, sub Subscription, told string) (Event, bool) {
	if !isIssueComment(ev.Type) {
		return ev, true
	}
	if !asksComments(sub.Types, ev.Type) || ev.Type == EventIssueCommented && asksComments(sub.Types, EventIssueCommentedAny) {
		return ev, false
	}
	var cur issueCursor
	if json.Unmarshal(cursor, &cur) != nil {
		return ev, false
	}
	last := atoi(told)
	news, upTo, missing := cur.Talk.unheard(func(t string) bool { return issueCommentType(ev.Type, t) }, last, sub.Created)
	news = slices.DeleteFunc(news, func(p discPost) bool { return slices.Contains(sub.Heard, p.URL) })
	if len(news) == 0 && !missing {
		return ev, false
	}
	if _, n, unread := cur.Talk.unheard(func(t string) bool { return t == issueUnread }, last, sub.Created); unread {
		missing, upTo = true, max(upTo, n)
	}
	missing = missing || cur.Talk.Partial
	ev.Version = strconv.Itoa(upTo)
	ev.Data = nil
	for _, p := range newestPerDiscussion(news) {
		ev.Data = append(ev.Data, DataItem{Text: "comment by " + p.Author, URL: p.URL, Role: RoleComment, Name: p.Author})
	}
	ev.sumIssueComments(missing)
	return ev, true
}

func (ev *Event) sumIssueComments(missing bool) {
	ev.sumPosts(len(ev.Data), "new comment", "new comments", "issue "+ev.Ref, missing)
}

// keptComments returns those of links that cursor still keeps: the others are in no later notice.
// It bounds what a watch has to remember while it waits for its place.
func keptComments(cursor json.RawMessage, links []string) []string {
	var cur issueCursor
	if json.Unmarshal(cursor, &cur) != nil {
		return links
	}
	return slices.DeleteFunc(links, func(u string) bool {
		return !slices.ContainsFunc(cur.Talk.Posts, func(p discPost) bool { return p.URL == u })
	})
}

// Warn implements Warner: comments that were not read are in no notice of their own, since they can
// all be a bot's, so the watches that waited for them show it until their next notice does.
func (a *GitHubIssues) Warn(cursor json.RawMessage, sub Subscription) string {
	var cur issueCursor
	if !asksComments(sub.Types, EventIssueCommented) && !asksComments(sub.Types, EventIssueCommentedAny) || json.Unmarshal(cursor, &cur) != nil {
		return ""
	}
	told := max(atoi(sub.Told[EventIssueCommented]), atoi(sub.Told[EventIssueCommentedAny]))
	if _, _, unread := cur.Talk.unheard(func(t string) bool { return t == issueUnread }, told, sub.Created); !unread {
		return ""
	}
	return "more comments were written between two checks than are read: some are in no notice"
}

const issueCommentsQuery = `query($owner:String!,$name:String!,$number:Int!,$before:String){repository(owner:$owner,name:$name){` +
	`issue(number:$number){updatedAt comments(last:100,before:$before){totalCount pageInfo{hasPreviousPage startCursor} ` +
	`nodes{id fullDatabaseId url createdAt viewerDidAuthor author{__typename login}}}}}}`

// issuePage is one page of an issue's comments, oldest first, with the issue's updatedAt and number
// of comments in the same answer, and before as in discPage.
type issuePage struct {
	updated time.Time
	total   int
	posts   []ghPost
	before  string
}

// isBot reports whether GitHub marks the author as a bot. Only an issue's comments are read with it.
func (p ghPost) isBot() bool { return p.Author != nil && p.Author.Typename == "Bot" }

// issueCommentPage reads the page of issue n's comments that ends before a cursor, the newest one
// for "".
func (g *GitHub) issueCommentPage(ctx context.Context, repo string, n int, before string) (issuePage, error) {
	owner, name, _ := strings.Cut(repo, "/")
	vars := map[string]any{"owner": owner, "name": name, "number": n}
	if before != "" {
		vars["before"] = before
	}
	var ans struct {
		Repository *struct {
			Issue *struct {
				UpdatedAt time.Time `json:"updatedAt"`
				Comments  struct {
					TotalCount int `json:"totalCount"`
					PageInfo   struct {
						HasPreviousPage bool   `json:"hasPreviousPage"`
						StartCursor     string `json:"startCursor"`
					} `json:"pageInfo"`
					Nodes []ghPost `json:"nodes"`
				} `json:"comments"`
			} `json:"issue"`
		} `json:"repository"`
	}
	if err := g.graphQL(ctx, issueCommentsQuery, vars, &ans); err != nil {
		return issuePage{}, err
	}
	if ans.Repository == nil || ans.Repository.Issue == nil {
		return issuePage{}, fmt.Errorf("GitHub's GraphQL answer has no issue %s#%d", repo, n)
	}
	is := ans.Repository.Issue
	p := issuePage{updated: is.UpdatedAt, total: is.Comments.TotalCount, posts: is.Comments.Nodes}
	for _, c := range p.posts {
		if c.isBot() {
			// REST and the web page mark a bot's name this way; GraphQL leaves the mark out.
			c.Author.Login = strings.TrimSuffix(c.Author.Login, "[bot]") + "[bot]"
		}
	}
	if is.Comments.PageInfo.HasPreviousPage {
		p.before = is.Comments.PageInfo.StartCursor
	}
	return p, nil
}

// rfcTime is an RFC 3339 time, zero when it does not parse.
func rfcTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
