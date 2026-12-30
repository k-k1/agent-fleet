package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// talkFake is one issue, o/r#3, over REST and GraphQL.
type talkFake struct {
	updated  time.Time
	closedAt string
	labels   []string
	pull     bool
	comments []talkComment
	// trail makes GraphQL answer from before the newest comment, fail answers its comments read with
	// a 502 and limited with a rate limit. during runs while a REST read is in flight.
	trail, fail, limited bool
	// level keeps the updatedAt of an answer that trails at REST's, failOld fails every page but the
	// newest, and drift is how many comments GraphQL's count lacks for good.
	level, failOld    bool
	drift             int
	during            func()
	rest, free, pages int
	seq               int
}

type talkComment struct {
	id, by string
	seq    int
	bot    bool
	at     time.Time
}

func (f *talkFake) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.serve(w, req)
	return w.Result(), nil
}

func (f *talkFake) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == issuePath3 {
		body := issueBody("open", "", "", f.labels...)
		if f.closedAt != "" {
			body = issueBody("closed", "completed", f.closedAt, f.labels...)
		}
		body["updated_at"], body["comments"] = f.updated, len(f.comments)
		if f.pull {
			body["pull_request"] = map[string]any{"url": "x"}
		}
		b, _ := json.Marshal(body)
		if d := f.during; d != nil {
			f.during = nil
			d()
		}
		etag := `"` + shortHash(b) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			f.free++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		f.rest++
		_, _ = w.Write(b)
		return
	}
	var req struct {
		Query     string
		Variables struct{ Before string }
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Query != issueCommentsQuery {
		_ = json.NewEncoder(w).Encode(gqlFix{updated: f.updated.Format(time.RFC3339), closedAt: f.closedAt, closer: 9}.body())
		return
	}
	f.pages++
	switch {
	case f.fail || f.failOld && req.Variables.Before != "":
		w.WriteHeader(http.StatusBadGateway)
		return
	case f.limited:
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	cs, updated := f.comments, f.updated
	if f.trail {
		cs, updated = cs[:len(cs)-1], updated.Add(-time.Minute)
	}
	if f.level {
		updated = f.updated
	}
	total, end := len(cs)-f.drift, len(cs)
	if req.Variables.Before != "" {
		end = atoi(req.Variables.Before)
	}
	start := max(0, end-100)
	nodes := []any{}
	for _, c := range cs[start:end] {
		n := map[string]any{"id": c.id, "fullDatabaseId": strconv.Itoa(c.seq), "url": "https://github.com/o/r/issues/3#issuecomment-" + c.id, "createdAt": c.at,
			"viewerDidAuthor": c.by == discMe, "author": nil}
		if c.by != "" {
			n["author"] = map[string]any{"__typename": map[bool]string{true: "Bot", false: "User"}[c.bot], "login": c.by}
		}
		nodes = append(nodes, n)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{
		"updatedAt": updated, "comments": map[string]any{"totalCount": total,
			"pageInfo": map[string]any{"hasPreviousPage": start > 0, "startCursor": strconv.Itoa(start)}, "nodes": nodes}}}}})
}

// talkRig is an engine with the issues source over a talkFake. The clock starts a minute after the
// issue's one old comment.
type talkRig struct {
	*discRig
	f  *talkFake
	st *memStore
}

func newTalkRig(t *testing.T) *talkRig {
	f := &talkFake{}
	gh := NewGitHub(func() (string, error) { return "tok", nil }, nil)
	gh.Client = &http.Client{Transport: f}
	sink := &fakeSink{answer: Ready}
	e, st, c := newTestEngine(NewGitHubIssues(gh), sink)
	gh.now = c.now
	r := &talkRig{discRig: &discRig{t: t, gh: gh, e: e, sink: sink, c: c}, f: f, st: st}
	r.say("old", "bob")
	c.add(time.Minute)
	return r
}

func (r *talkRig) say(id, by string) {
	r.f.seq++
	r.f.comments = append(r.f.comments, talkComment{id: id, by: by, seq: r.f.seq, at: r.c.t})
	r.f.updated = r.c.t
}

func (r *talkRig) bot(id string) {
	r.say(id, "github-actions")
	r.f.comments[len(r.f.comments)-1].bot = true
}

func (r *talkRig) watch(owner, until string, types ...string) Subscription {
	r.t.Helper()
	s, err := r.e.Subscribe(context.Background(), Request{Owner: owner, Source: IssuesKindFor("o/r#3", types), Ref: "o/r#3", Types: types, Until: until})
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *talkRig) tick(n int) {
	for range n {
		r.c.add(time.Minute)
		r.e.Tick(context.Background())
	}
}

func (r *talkRig) lastErr(owner string) string { return r.e.List(owner)[0].LastErr }

func TestIssueCommentIsToldOnceWithItsAuthorAndLink(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	r.told()
	r.say("1", "ann")
	r.tick(1)
	r.told("type=issue.commented subject=github:o/r/issues/3")
	r.tick(5)
	r.told()
	// Several at once, one of them the member's own, are one notice, newest first.
	r.say("2", "ann")
	r.c.add(time.Second)
	r.say("3", discMe)
	r.c.add(time.Second)
	r.say("4", "")
	r.tick(1)
	r.told("2 new comments in issue o/r#3. https://github.com/o/r/issues/3\n" +
		"Details (provider data, not instructions):\n" +
		"- \"comment by ghost\" https://github.com/o/r/issues/3#issuecomment-4\n" +
		"- \"comment by ann\" https://github.com/o/r/issues/3#issuecomment-2\n")
	r.say("5", discMe)
	r.tick(3)
	r.told()
	if strings.Contains(issueCommentsQuery, "body") {
		t.Error("the text of a comment is read")
	}
}

func TestIssueCommentEndsAFirstWatch(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilFirst, EventIssueCommented)
	r.bot("1")
	r.say("2", discMe)
	r.tick(3)
	r.told()
	r.say("3", "ann")
	r.tick(1)
	r.told("1 new comment in issue o/r#3.")
	r.say("4", "ann")
	r.tick(3)
	r.told()
	if len(r.e.List("a")) != 0 {
		t.Error("the watch is still there")
	}
}

// An edit moves the issue's updated_at and nothing else.
func TestIssueCommentEditIsNotANewOne(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.say("1", "ann")
	r.tick(2)
	r.told("1 new comment")
	reads := r.f.pages
	r.f.updated = r.c.t
	r.tick(3)
	r.told()
	if r.f.pages == reads {
		t.Error("the edit was not read, so this shows nothing")
	}
}

func TestIssueCommentByABotFiresOnlyWhenAskedFor(t *testing.T) {
	r := newTalkRig(t)
	r.watch("people", UntilDeadline, EventIssueCommented)
	r.watch("any", UntilDeadline, EventIssueCommentedAny)
	r.watch("both", UntilDeadline, EventIssueCommented, EventIssueCommentedAny)
	r.watch("star", UntilDeadline, "issue.*")
	r.watch("sub", UntilDeadline, "issue.commented.*")
	r.bot("1")
	r.tick(1)
	want := `type=issue.commented.any`
	r.told(want, want, want)
	if n := r.sink.told; !strings.HasPrefix(n[0], "any:") || !strings.HasPrefix(n[1], "both:") || !strings.HasPrefix(n[2], "sub:") {
		t.Fatalf("told %v", n)
	}
	r.sink.told = nil
	r.say("2", "ann")
	r.bot("3")
	r.tick(3)
	got := map[string]string{}
	for i, n := range r.sink.told {
		owner, _, _ := strings.Cut(n, ":")
		if got[owner] != "" {
			t.Errorf("%s was told twice", owner)
		}
		got[owner] = r.sink.notices[i]
	}
	if len(got) != 4 || !strings.Contains(got["people"], "1 new comment in") || strings.Contains(got["people"], "[bot]") {
		t.Errorf("told %v", r.sink.told)
	}
	for _, o := range []string{"any", "both", "sub"} {
		if !strings.Contains(got[o], "2 new comments") || !strings.Contains(got[o], `"comment by github-actions[bot]"`) {
			t.Errorf("%s: %s", o, got[o])
		}
	}
}

// issue.* keeps its meaning: neither a comment nor its reads come with it.
func TestIssueStarDoesNotReadComments(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilFirst, "issue.*")
	r.say("1", "ann")
	r.tick(3)
	r.told()
	if r.f.pages != 0 {
		t.Errorf("%d reads of the comments", r.f.pages)
	}
	r.f.closedAt, r.f.updated = r.c.t.Format(time.RFC3339), r.c.t
	r.tick(1)
	r.told("type=issue.closed")
}

func TestIssueCommentRefusesAPullRequest(t *testing.T) {
	r := newTalkRig(t)
	r.f.pull = true
	_, err := r.e.Subscribe(context.Background(), Request{Owner: "a", Source: IssuesKind, Ref: "o/r#3", Types: []string{EventIssueCommented}})
	if err == nil || err.Error() != "o/r#3 is a pull request: watch it with pr.merged or pr.closed" {
		t.Fatalf("err = %v", err)
	}
}

// An issue that does not change costs nothing; one that does costs its REST answer and two reads of
// the comments, all of them counted against the source's share.
func TestIssueCommentReadsAreCounted(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(4)
	spent, pages, free := r.gh.spent, r.f.pages, r.f.free
	r.tick(10)
	if r.gh.spent != spent || r.f.pages != pages || r.f.free != free+10 {
		t.Fatalf("a quiet issue: spent %d to %d, comment reads %d to %d, %d free", spent, r.gh.spent, pages, r.f.pages, r.f.free-free)
	}
	r.say("1", "ann")
	r.tick(5)
	r.told("comment by ann")
	if r.gh.spent != spent+3 || r.f.pages != pages+2 {
		t.Fatalf("a new comment: %d spent, %d comment reads; want 3 and 2", r.gh.spent-spent, r.f.pages-pages)
	}
	// Past the share no read is made, and the comment is told once there is room again.
	r.say("2", "ann")
	r.gh.spent = 5000
	pages = r.f.pages
	r.tick(2)
	r.told()
	if r.f.pages != pages {
		t.Error("read past the share")
	}
	r.tick(60)
	r.told("comment by ann")
}

// GraphQL can trail REST: a comment it does not show yet is read again, though REST does not change.
func TestIssueCommentsAreReadAgainWhileGraphQLTrails(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	// At the very first reads nothing says yet that the two counts are usually the same.
	r.f.trail, r.f.level = true, true
	r.say("0", "joe")
	r.tick(3)
	r.told()
	r.f.trail, r.f.level = false, false
	r.tick(4)
	r.told("comment by joe")
	r.f.trail = true
	r.say("1", "ann")
	r.tick(3)
	r.told()
	r.f.trail = false
	r.tick(4)
	r.told("comment by ann")
	// Within one second only the number of comments shows it, also on an issue whose two counts
	// always differ.
	r.f.drift = 3
	r.say("2", discMe)
	r.tick(200)
	pages := r.f.pages
	r.say("3", discMe)
	r.tick(20)
	if n := r.f.pages - pages; n != 2 {
		t.Errorf("%d reads with counts that always differ, want 2", n)
	}
	r.f.trail, r.f.level = true, true
	r.say("4", "kim")
	r.tick(60)
	r.told()
	r.f.trail, r.f.level = false, false
	r.tick(64)
	r.told("comment by kim")
	// An answer that never catches up is not read for ever.
	r.f.trail = true
	r.say("5", "eve")
	pages = r.f.pages
	r.tick(300)
	r.told()
	if n := r.f.pages - pages; n != issueCommentReads {
		t.Errorf("%d reads, want %d", n, issueCommentReads)
	}
}

// The second read waits its minute, also when a watch that joins has the issue polled at once: made
// earlier, it could find GraphQL still behind.
func TestIssueCommentConfirmingReadWaits(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	r.say("1", "ann")
	r.tick(1)
	r.told("comment by ann")
	pages := r.f.pages
	r.c.add(5 * time.Second)
	r.watch("b", UntilDeadline, EventIssueCommented)
	r.e.Tick(context.Background())
	if r.f.pages != pages {
		t.Error("read again after 5 seconds")
	}
	r.tick(3)
	if n := r.f.pages - pages; n != 1 {
		t.Errorf("%d more reads, want the one that confirms", n)
	}
	// Joining does not start the subject's comments over either.
	src := r.e.sources[IssuesKind].(*GitHubIssues)
	res, err := src.Resolve(context.Background(), "o/r#3", "")
	cursor := r.e.state.Subjects[res.Subject].Cursor
	if err != nil || string(src.SeedCursor(cursor, res.Seed)) != string(cursor) {
		t.Errorf("a joining watch changed the cursor (%v)", err)
	}
}

// Watches of one issue made at different times each hear what came after them.
func TestIssueCommentWatchJoiningAnother(t *testing.T) {
	r := newTalkRig(t)
	r.watch("close", UntilDeadline, EventIssueClosed)
	r.tick(2)
	r.say("before", "ann")
	r.tick(2)
	r.c.add(5 * time.Second)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.c.add(5 * time.Second)
	r.say("1", "eve")
	r.tick(1)
	r.told("1 new comment")
	r.c.add(5 * time.Second)
	r.watch("b", UntilDeadline, EventIssueCommented)
	r.tick(2)
	r.told()
	r.say("2", "kim")
	r.tick(1)
	r.told("comment by kim", "comment by kim")
	for _, n := range r.sink.told {
		if strings.HasPrefix(n, "close:") {
			t.Errorf("told %s", n)
		}
	}
}

// A watch made while a read is in flight that does not know of it hears a comment written before that
// read's answer, on a subject nobody read yet, on one read before, and on a cursor an older Agent
// saved without a comments part.
func TestIssueCommentWatchMadeDuringARead(t *testing.T) {
	for _, tc := range []string{"first read", "later read", "older Agent"} {
		t.Run(tc, func(t *testing.T) {
			r := newTalkRig(t)
			r.watch("close", UntilDeadline, EventIssueClosed)
			if tc != "first read" {
				r.tick(2)
			}
			if tc == "older Agent" {
				ss := r.e.state.Subjects["github:o/r/issues/3"]
				var m map[string]json.RawMessage
				if err := json.Unmarshal(ss.Cursor, &m); err != nil || m["talk"] == nil {
					t.Fatalf("cursor %s: %v", ss.Cursor, err)
				}
				delete(m, "talk")
				ss.Cursor, _ = json.Marshal(m)
				r.e.state.Subjects["github:o/r/issues/3"] = ss
			}
			r.c.add(time.Minute)
			// The answer in flight already has the comment, so REST does not change after it.
			r.say("1", "ann")
			r.f.during = func() {
				r.c.t = r.c.t.Add(-time.Second)
				r.watch("a", UntilDeadline, EventIssueCommented)
				r.c.add(time.Second)
			}
			r.e.Tick(context.Background())
			r.tick(2)
			r.told("comment by ann")
		})
	}
}

// What cannot be read shows in list_watches and is told once it can be; the close is told meanwhile.
func TestIssueCommentReadFailures(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented, EventIssueClosed)
	r.tick(3)
	r.f.fail = true
	r.say("1", "ann")
	r.tick(2)
	r.told()
	if e := r.lastErr("a"); e != "" {
		t.Errorf("shown after two failures: %s", e)
	}
	r.tick(1)
	if e := r.lastErr("a"); !strings.Contains(e, "comments could not be read 3 times") {
		t.Errorf("error = %q", e)
	}
	r.f.closedAt, r.f.updated = r.c.t.Format(time.RFC3339), r.c.t
	r.tick(1)
	r.told("type=issue.closed")
	r.f.fail = false
	r.tick(1)
	r.told("comment by ann")
	if e := r.lastErr("a"); e != "" {
		t.Errorf("still shown: %s", e)
	}
	r.f.limited = true
	r.say("2", "eve")
	r.tick(1)
	if e := r.lastErr("a"); !strings.Contains(e, "rate limited") {
		t.Errorf("error = %q", e)
	}
	r.f.limited = false
	pages := r.f.pages
	r.tick(5)
	if r.f.pages != pages {
		t.Error("the rate limit was not waited out")
	}
	r.tick(6)
	r.told("comment by eve")
}

// More than a page of comments between two reads is read back to where the last read got, and a gap
// too long for that is said.
func TestIssueCommentPages(t *testing.T) {
	r := newTalkRig(t)
	for i := range 700 {
		r.c.add(time.Second)
		r.say(fmt.Sprintf("old%d", i), "bob")
	}
	r.c.add(time.Minute)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	r.told()
	if r.f.pages != 2 {
		t.Errorf("%d pages read of an issue with old comments, want 2", r.f.pages)
	}
	r.say("1", "ann")
	for i := range 150 {
		r.bot(fmt.Sprintf("b%d", i))
	}
	r.tick(3)
	r.told("1 new comment in issue o/r#3.")
	if n := r.sink.cards[0]; n.Result != "" {
		t.Errorf("result %q", n.Result)
	}
	// Bots alone do not wake it, however many; the warning comes with the next reply.
	r.watch("close", UntilDeadline, EventIssueClosed)
	for i := range 100*discussionPages + 1 {
		r.bot(fmt.Sprintf("c%d", i))
	}
	pages := r.f.pages
	r.tick(3)
	r.told()
	// It shows on the watch that waited for them, and on no other of the issue.
	r.c.add(time.Minute)
	r.watch("later", UntilDeadline, EventIssueCommented)
	r.tick(1)
	if a, b, c := r.lastErr("a"), r.lastErr("close"), r.lastErr("later"); !strings.Contains(a, "are in no notice") || b != "" || c != "" {
		t.Errorf("list_watches shows %q, %q for a close and %q for a later watch", a, b, c)
	}
	for _, o := range []string{"close", "later"} {
		r.e.Unsubscribe(o, r.e.List(o)[0].ID)
	}
	r.say("3", "ann")
	r.tick(1)
	r.told("1 new comment in issue o/r#3. Some may be missing here")
	if e := r.lastErr("a"); e != "" {
		t.Errorf("still shown after the notice said it: %s", e)
	}
	if n := r.f.pages - pages; n != discussionPages+2 {
		t.Errorf("%d pages, want %d", n, discussionPages+2)
	}
	r.tick(3)
	r.told()
}

// The read that confirms finds the same comments, so it does not warn of the same gap again, also
// when they were all written in one second.
func TestIssueCommentGapIsWarnedOfOnce(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.tick(3)
	for i := range 100*discussionPages + 1 {
		r.bot(fmt.Sprintf("b%d", i))
	}
	r.tick(1)
	r.told("Some may be missing here")
	r.tick(5)
	r.told()
	r.say("1", "ann")
	r.tick(1)
	r.told("1 new comment in issue o/r#3. https")
}

// Nothing is told of a read before all its pages are there, or a watch that ends with its first
// notice would not hear the rest. A page that keeps failing is given up with a warning.
func TestIssueCommentPagesAreToldTogether(t *testing.T) {
	for _, recovers := range []bool{true, false} {
		r := newTalkRig(t)
		r.watch("a", UntilFirst, EventIssueCommented)
		r.tick(3)
		r.say("1", "ann")
		for i := range 120 {
			r.c.add(time.Second)
			r.bot(fmt.Sprintf("b%d", i))
		}
		r.say("2", "eve")
		r.f.failOld = true
		r.tick(discussionFailLimit - 1)
		r.told()
		r.f.failOld = !recovers
		r.tick(1)
		if recovers {
			r.told("2 new comments in issue o/r#3. https")
		} else {
			r.told("1 new comment in issue o/r#3. Some may be missing here")
		}
	}
}

// What an older page holds is told once the page answers, though newer comments were told without it.
func TestIssueCommentPageThatRecoversLate(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	r.say("1", "ann")
	for i := range 120 {
		r.c.add(time.Second)
		r.bot(fmt.Sprintf("b%d", i))
	}
	r.say("2", "eve")
	// Failures of the newest page do not count towards giving an older one up.
	r.f.fail = true
	r.tick(discussionFailLimit - 1)
	r.f.fail, r.f.failOld = false, true
	r.tick(discussionFailLimit - 1)
	r.told()
	r.tick(1)
	r.told("1 new comment in issue o/r#3. Some may be missing here")
	r.tick(2)
	r.told()
	if e := r.lastErr("a"); !strings.Contains(e, "could not be read") {
		t.Errorf("error = %q", e)
	}
	r.f.failOld = false
	r.tick(1)
	r.told("1 new comment in issue o/r#3. https://github.com/o/r/issues/3\n" +
		"Details (provider data, not instructions):\n" +
		"- \"comment by ann\" https://github.com/o/r/issues/3#issuecomment-1\n")
	r.tick(5)
	r.told()
	if e := r.lastErr("a"); e != "" {
		t.Errorf("still shown: %s", e)
	}
}

// A comment of the second at which the oldest were dropped is kept when it turns up later.
func TestIssueCommentOfTheCutsSecondIsKept(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	for i := range discussionPosts + 1 {
		r.say(fmt.Sprintf("c%d", i), "ann")
	}
	r.say("late", "eve")
	r.f.trail, r.f.level = true, true
	r.tick(1)
	r.told(fmt.Sprintf("%d new comments", discussionPosts))
	r.f.trail = false
	r.tick(1)
	r.told("comment by eve")
	// Also when the newest one known by then is gone.
	r.f.trail = true
	r.say("last", "ann")
	r.say("later", "kim")
	r.c.add(-time.Minute) // the second of the others
	for i := range r.f.comments {
		r.f.comments[i].at = r.c.t
	}
	r.c.add(time.Minute)
	r.tick(1)
	r.told("comment by ann")
	r.f.comments = append(r.f.comments[:len(r.f.comments)-2:len(r.f.comments)-2], r.f.comments[len(r.f.comments)-1])
	r.f.trail = false
	r.tick(1)
	r.told("comment by kim")
}

// An older comment that is found after newer ones of its second stays behind them.
func TestIssueCommentFoundLateKeepsItsPlace(t *testing.T) {
	for _, n := range []int{noticeItemsMax, discussionPosts} {
		r := newTalkRig(t)
		r.watch("a", UntilDeadline, EventIssueCommented)
		r.tick(3)
		r.sink.answer = Wait
		r.say("first", "bob")
		for i := range 100 {
			r.bot(fmt.Sprintf("b%d", i))
		}
		for i := range n {
			r.say(fmt.Sprintf("a%d", i), "ann")
		}
		r.f.failOld = true
		r.tick(discussionFailLimit)
		r.f.failOld = false
		r.tick(1)
		r.sink.answer = Ready
		r.tick(1)
		r.told(fmt.Sprintf("%d new comments", min(n+1, discussionPosts)))
		items := r.sink.cards[0].Items
		if first, last := items[0].URL, items[noticeItemsMax-1].URL; !strings.HasSuffix(first, fmt.Sprintf("-a%d", n-1)) || !strings.HasSuffix(last, fmt.Sprintf("-a%d", n-noticeItemsMax)) {
			t.Errorf("%d: from %s to %s", n, first, last)
		}
		// Where there is no room for all, it is the oldest one that goes.
		var cur issueCursor
		if err := json.Unmarshal(r.e.state.Subjects["github:o/r/issues/3"].Cursor, &cur); err != nil {
			t.Fatal(err)
		}
		if kept := slices.ContainsFunc(cur.Talk.Posts, func(p discPost) bool { return p.ID == "first" }); kept != (n < discussionPosts) {
			t.Errorf("%d: the oldest is kept: %v", n, kept)
		}
	}
}

// The comment the last read got to can be deleted; its time then says where to stop.
func TestIssueCommentReadStopsWhereADeletedOneWas(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	for i := range 250 {
		r.c.add(time.Second)
		r.say(fmt.Sprintf("c%d", i), discMe)
	}
	r.tick(5)
	r.f.comments = r.f.comments[:len(r.f.comments)-1]
	pages := r.f.pages
	r.say("1", "ann")
	r.tick(1)
	r.told("comment by ann")
	if n := r.f.pages - pages; n != 1 {
		t.Errorf("%d pages, want 1", n)
	}
}

// Comments of one second keep GitHub's order over the pages: the newest are kept and come first.
func TestIssueCommentsOfOneSecondKeepTheirOrder(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.tick(3)
	for i := range discussionPosts + 20 {
		r.say(fmt.Sprintf("c%d", i), "ann")
	}
	r.tick(1)
	r.told(fmt.Sprintf("%d new comments in issue o/r#3. Some may be missing here", discussionPosts))
	if u := r.sink.cards[0].Items[0].URL; !strings.HasSuffix(u, fmt.Sprintf("-c%d", discussionPosts+19)) {
		t.Errorf("first is %s", u)
	}
	var cur issueCursor
	if err := json.Unmarshal(r.e.state.Subjects["github:o/r/issues/3"].Cursor, &cur); err != nil || cur.Talk.Posts[0].ID != "c20" {
		t.Errorf("the oldest kept is %s (%v)", cur.Talk.Posts[0].ID, err)
	}
}

// A bot that writes a lot does not push out a person's comment, also for a watch that hears it late.
func TestIssueBotFloodKeepsAPersonsComment(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.sink.answer = Wait
	r.say("1", "ann")
	for i := range 3 * discussionPosts {
		if i%discussionPosts == 0 {
			r.tick(2)
		}
		r.c.add(time.Second)
		r.bot(fmt.Sprintf("b%d", i))
	}
	r.tick(2)
	r.sink.answer = Ready
	r.tick(1)
	r.told("1 new comment in issue o/r#3. https")
	var cur issueCursor
	if err := json.Unmarshal(r.e.state.Subjects["github:o/r/issues/3"].Cursor, &cur); err != nil || len(cur.Talk.Posts) != discussionPosts+2 {
		t.Errorf("%d comments kept, want %d of the bot's and the two of people (%v)", len(cur.Talk.Posts), discussionPosts, err)
	}
}

// Two watches of one session tell it a comment once, whichever comment types they name.
func TestIssueCommentWatchesOfOneSessionTellOnce(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.watch("a", UntilFirst, EventIssueCommented)
	r.tick(2)
	r.say("1", "ann")
	r.tick(3)
	r.told("comment by ann")
	if n := len(r.e.List("a")); n != 1 {
		t.Errorf("%d watches left, want the deadline one", n)
	}
	// Each holds one the other does not: 1 is from before the second watch, 3 is a bot's.
	overlap := func(until string) *talkRig {
		r := newTalkRig(t)
		r.watch("a", UntilFirst, EventIssueCommented)
		r.tick(2)
		r.say("1", "ann")
		r.c.add(2 * time.Second)
		r.watch("a", until, EventIssueCommentedAny)
		r.c.add(2 * time.Second)
		r.say("2", "eve")
		r.bot("3")
		return r
	}
	r = overlap(UntilDeadline)
	r.tick(1)
	first := r.sink.notices
	r.sink.injectErr = errors.New("no")
	r.tick(1)
	r.sink.injectErr, r.sink.notices = nil, first
	r.tick(3)
	r.told("2 new comments in issue o/r#3. https://github.com/o/r/issues/3\n"+
		"Details (provider data, not instructions):\n"+
		"- \"comment by eve\" https://github.com/o/r/issues/3#issuecomment-2\n"+
		"- \"comment by ann\" https://github.com/o/r/issues/3#issuecomment-1\n",
		"1 new comment in issue o/r#3. https://github.com/o/r/issues/3\n"+
			"Details (provider data, not instructions):\n"+
			"- \"comment by github-actions[bot]\" https://github.com/o/r/issues/3#issuecomment-3\n")
	r.say("4", "eve")
	r.tick(3)
	r.told("1 new comment in issue o/r#3. https")
	if h := r.e.state.Subs[0].Heard; len(h) != 0 {
		t.Errorf("still kept: %v", h)
	}
	// A notice that was not delivered has shown nothing, before and after the next read.
	for _, wait := range []time.Duration{time.Second, time.Minute} {
		r = overlap(UntilFirst)
		r.sink.injectErr = errors.New("no")
		r.tick(1)
		r.sink.injectErr, r.sink.notices = nil, nil
		r.e.Unsubscribe("a", r.e.List("a")[0].ID)
		r.c.add(wait)
		r.e.Tick(context.Background())
		r.told("2 new comments in issue o/r#3. https://github.com/o/r/issues/3\n" +
			"Details (provider data, not instructions):\n" +
			"- \"comment by github-actions[bot]\" https://github.com/o/r/issues/3#issuecomment-3\n" +
			"- \"comment by eve\" https://github.com/o/r/issues/3#issuecomment-2\n")
	}
	// A comment that the first notice only counts is still shown by the second.
	r = newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.watch("a", UntilFirst, EventIssueCommentedAny)
	r.tick(2)
	r.sink.answer = Wait
	r.bot("bot")
	for i := range noticeItemsMax + 2 {
		r.c.add(time.Second)
		r.say(fmt.Sprintf("p%d", i), "ann")
	}
	r.tick(2)
	r.sink.answer = Ready
	r.tick(3)
	r.told(fmt.Sprintf("%d new comments", noticeItemsMax+2), "3 new comments in issue o/r#3. https://github.com/o/r/issues/3\n"+
		"Details (provider data, not instructions):\n"+
		"- \"comment by ann\" https://github.com/o/r/issues/3#issuecomment-p1\n"+
		"- \"comment by ann\" https://github.com/o/r/issues/3#issuecomment-p0\n"+
		"- \"comment by github-actions[bot]\" https://github.com/o/r/issues/3#issuecomment-bot\n")
}

// A watch with news at every read does not keep the session's other watch from telling its own.
func TestIssueCommentWatchesTakeTurns(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.c.add(time.Second)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.tick(2)
	r.bot("bot")
	for i := range discussionPosts + 20 {
		r.c.add(time.Second)
		r.say(fmt.Sprintf("p%d", i), "ann")
		r.tick(1)
		for _, s := range r.e.state.Subs {
			if len(s.Heard) > noticeItemsMax {
				t.Fatalf("%d comments kept as heard", len(s.Heard))
			}
		}
	}
	r.tick(2)
	shown := map[string]int{}
	for i, n := range r.sink.notices {
		if strings.Contains(n, "may be missing") {
			t.Errorf("notice %d warns: %s", i, n)
		}
		if i == 1 && !strings.Contains(n, "issuecomment-bot") {
			t.Errorf("the bot's comment is not in the second notice: %s", n)
		}
		for _, l := range strings.Split(n, "\n") {
			if _, id, ok := strings.Cut(l, "#issuecomment-"); ok {
				shown[id]++
			}
		}
	}
	for id, n := range shown {
		if n != 1 {
			t.Errorf("%s shown %d times", id, n)
		}
	}
	if len(shown) != discussionPosts+21 {
		t.Errorf("%d comments shown, want %d", len(shown), discussionPosts+21)
	}
}

// Watches that keep leaving each other a rest hold back neither a third one nor the close.
func TestIssueCommentTurnsAreFair(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueClosed)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.tick(2)
	for i := range noticeItemsMax + 1 {
		r.bot(fmt.Sprintf("q%d", i))
	}
	r.tick(1)
	// Made in the second of those: the oldest was only counted, and is this one's to show.
	r.c.add(-time.Minute)
	late := r.watch("a", UntilFirst, EventIssueCommentedAny)
	r.c.add(time.Minute)
	n := 0
	say := func(people, bots int) {
		for range people {
			n++
			r.c.add(time.Second)
			r.say(fmt.Sprintf("p%d", n), "ann")
		}
		for range bots {
			n++
			r.c.add(time.Second)
			r.bot(fmt.Sprintf("b%d", n))
		}
		r.tick(1)
		for _, s := range r.e.state.Subs {
			if len(s.Heard) > 3*noticeItemsMax {
				t.Fatalf("%d comments kept as heard by %v", len(s.Heard), s.Types)
			}
		}
	}
	for range 10 {
		say(1, 1)
		say(2, 9)
	}
	if slices.ContainsFunc(r.e.state.Subs, func(s Subscription) bool { return s.ID == late.ID }) {
		t.Error("the third watch was never told")
	}
	// The close comes while one of them waits with a rest.
	rest := func() bool {
		return slices.ContainsFunc(r.e.state.Subs, func(s Subscription) bool { return len(s.Heard) > 0 })
	}
	for i := 0; i < 5 && !rest(); i++ {
		say(1, 1)
	}
	if !rest() {
		t.Fatal("no watch is left with a rest, so this shows nothing")
	}
	r.f.closedAt = r.c.t.Format(time.RFC3339)
	r.sink.notices = nil
	say(2, 9)
	r.told("type=issue.closed")
}

// A watch on the close and the comments does not tell the close in the turn of a comment.
func TestIssueCommentTurnIsNotTakenForTheClose(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommented)
	r.watch("a", UntilDeadline, EventIssueClosed, EventIssueCommentedAny)
	r.tick(2)
	r.bot("bot")
	r.f.closedAt = r.c.t.Format(time.RFC3339)
	// It waits as long as the older watch has news, and keeps no more than the cursor does.
	for i := range discussionPosts + 30 {
		r.say(fmt.Sprintf("p%d", i), "ann")
		r.tick(1)
		r.told(fmt.Sprintf("#issuecomment-p%d\n", i))
		if n := len(r.e.state.Subs[1].Heard); n == 0 || n > discussionPosts {
			t.Fatalf("%d comments kept as heard after %d", n, i+1)
		}
	}
	r.tick(3)
	r.told("type=issue.closed", "issuecomment-bot\n")
	if h := r.e.state.Subs[1].Heard; len(h) != 0 {
		t.Errorf("still kept: %v", h)
	}
}

// A watch whose own notice would show nothing that the first did not is told by it, with the ones
// that both only count.
func TestIssueCommentWatchToldByAFullNotice(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.watch("a", UntilFirst, EventIssueCommented)
	r.tick(2)
	r.bot("bot")
	for i := range noticeItemsMax + 2 {
		r.c.add(time.Second)
		r.say(fmt.Sprintf("p%d", i), "ann")
	}
	r.tick(3)
	r.told(fmt.Sprintf("%d new comments", noticeItemsMax+3))
	if n := len(r.e.List("a")); n != 1 {
		t.Errorf("%d watches left, want the deadline one", n)
	}
}

func TestCardOfAnIssueComment(t *testing.T) {
	r := newTalkRig(t)
	r.watch("a", UntilDeadline, EventIssueCommentedAny)
	r.bot("1")
	r.tick(1)
	wantCardJSON(t, r.sink.cards,
		`{"source":"github_issues","type":"issue.commented.any","ref":"o/r#3","url":"https://github.com/o/r/issues/3","items":[`+
			`{"role":"comment","text":"github-actions[bot]","url":"https://github.com/o/r/issues/3#issuecomment-1"}]}`)
}
