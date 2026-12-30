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
)

// issueCommentReads is how many reads one state of the issue gets at most, when GraphQL's answers
// stay older than REST's.
const issueCommentReads = 5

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
	if c.ETag != "" && c.ETag == cur.Issue.ETag && (c.Settled || now.Before(c.ReadAt.Add(issueConfirmAfter))) {
		return nil
	}
	behind, err := a.readCommentPages(ctx, repo, n, cur)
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
		if r.Failed < discussionFailLimit {
			return nil
		}
		return fmt.Errorf("the issue's comments could not be read %d times: %w", r.Failed, err)
	}
	if c.ETag != cur.Issue.ETag {
		c.ETag, c.Reads = cur.Issue.ETag, 0
	}
	c.Reads++
	c.ReadAt = now
	c.Settled = c.Reads > 1 && !behind || c.Reads >= issueCommentReads
	return nil
}

// readCommentPages takes the comments from the newest page back to where the last whole read got.
// behind says the answer is older than REST's.
func (a *GitHubIssues) readCommentPages(ctx context.Context, repo string, n int, cur *issueCursor) (behind bool, err error) {
	c := &cur.Talk
	seen := c.Read[n].At
	top, floor := seen, c.Since
	if seen.After(floor) {
		floor = seen
	}
	issue := ghDiscussion{Number: n}
	before := ""
	for page := 1; ; page++ {
		p, err := a.GH.issueCommentPage(ctx, repo, n, before)
		if err != nil {
			return false, err
		}
		c.take(issue, postIssue, p.people, c.Since, seen)
		c.take(issue, postIssueBot, p.bots, c.Since, seen)
		if page == 1 {
			behind = p.updated.Before(rfcTime(cur.Issue.Val.UpdatedAt))
			if p.newest.After(top) {
				top = p.newest
			}
		}
		if before = p.before; before == "" || p.oldest.Before(floor) {
			break
		}
		if page == discussionPages {
			// Whose comments the pages not read hold is not known, so every watch is warned.
			if c.Cuts == nil {
				c.Cuts = map[string]discCut{}
			}
			c.N++
			for _, typ := range []string{EventIssueCommented, issueBotPosts} {
				c.Cuts[typ] = c.Cuts[typ].miss(discMiss{N: c.N, At: p.oldest}, c.fresh)
			}
			break
		}
	}
	c.Read = map[int]discRead{n: {At: top}}
	return behind, nil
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
	news, upTo, missing := cur.Talk.unheard(func(t string) bool { return issueCommentType(ev.Type, t) }, atoi(told), sub.Created)
	if len(news) == 0 && !missing {
		return ev, false
	}
	ev.Version = strconv.Itoa(upTo)
	ev.Data = nil
	for _, p := range newestPerDiscussion(news) {
		ev.Data = append(ev.Data, DataItem{Text: "comment by " + p.Author, URL: p.URL, Role: RoleComment, Name: p.Author})
	}
	ev.sumPosts(len(news), "new comment", "new comments", "issue "+ev.Ref, missing)
	return ev, true
}

const issueCommentsQuery = `query($owner:String!,$name:String!,$number:Int!,$before:String){repository(owner:$owner,name:$name){` +
	`issue(number:$number){updatedAt comments(last:100,before:$before){pageInfo{hasPreviousPage startCursor} ` +
	`nodes{id url createdAt viewerDidAuthor author{__typename login}}}}}}`

// issuePage is one page of an issue's comments: when the issue was updated in the same answer, when
// the page's oldest and newest comment were written, and before as in discPage.
type issuePage struct {
	updated, oldest, newest time.Time
	people, bots            []ghPost
	before                  string
}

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
					PageInfo struct {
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
	p := issuePage{updated: is.UpdatedAt}
	if nodes := is.Comments.Nodes; len(nodes) > 0 {
		p.oldest, p.newest = nodes[0].CreatedAt, nodes[len(nodes)-1].CreatedAt
	}
	for _, c := range is.Comments.Nodes {
		if c.Author != nil && c.Author.Typename == "Bot" {
			// REST and the web page mark a bot's name this way; GraphQL leaves the mark out.
			c.Author.Login = strings.TrimSuffix(c.Author.Login, "[bot]") + "[bot]"
			p.bots = append(p.bots, c)
			continue
		}
		p.people = append(p.people, c)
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
