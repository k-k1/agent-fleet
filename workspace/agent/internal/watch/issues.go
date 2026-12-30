package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// The GitHub issues source of ADR 0133 §9 ("Trackers"): a session waits for an issue to be closed,
// reopened, labelled or commented on (issue_comments.go) instead of re-reading it with gh on a timer.
// It is its own source, as github_actions is, so an issue watch cannot be asked for a pull request
// type and wait forever; a reference in the pull request shape goes here when the watch asks for
// issue types.
//
// Subject: github:o/r/issues/<n>. It never matches the pull request subject (o/r#<n>), so the two
// sources do not share one, and it is not sent to the Control Plane's webhook registry.
//
// Reads: the issue over REST with its ETag (a 304 is free), and, only when that answer changed and
// a watch needs what REST does not carry, one GraphQL read for the closing pull request and the
// times of the newest close, reopen and label events. Both count against the GitHub source's share
// of the hourly limit.

// Event types of the issues source, besides the comment types.
const (
	EventIssueClosed   = "issue.closed"
	EventIssueReopened = "issue.reopened"
	EventIssueLabeled  = "issue.labeled"
)

// IssuesKind is the source name.
const IssuesKind = "github_issues"

var issueTypes = []string{EventIssueClosed, EventIssueReopened, EventIssueLabeled, EventIssueCommented, EventIssueCommentedAny}

const (
	// issueOpenAfter: an issue changes on a human's time scale and a 304 costs nothing, so the
	// PR source's open interval is reused.
	issueOpenAfter = ghOpenAfter
	// issueConfirmAfter is how long after a detail read its confirmation read waits, so a timeline
	// lagging by a moment has caught up.
	issueConfirmAfter = time.Minute
	// issueLabeledWindow is how many of the newest label additions one read sees.
	issueLabeledWindow  = 10
	issueLabeledWindowS = "10"
	// issueDetailFailLimit is how many GraphQL reads in a row may fail before issue.closed is told
	// without its closing pull request, and before the read as a whole fails for the other types.
	issueDetailFailLimit = 3
	// issueClosersMax bounds the linked pull requests named on one close.
	issueClosersMax = 5
)

var (
	issueURLRE  = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]{0,9})(?:[/?#].*)?$`)
	issueSubjRE = regexp.MustCompile(`^github:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]{0,9})$`)
)

// IssuesKindFor is the source a reference left at the github default belongs to when it names an
// issue: an issue URL always, and the pull request shapes (owner/repo#N, #N) when the watch asks
// for an issue type. "" for any other reference, which then stays with the pull request source.
func IssuesKindFor(ref string, types []string) string {
	ref = strings.TrimSpace(ref)
	if issueURLRE.MatchString(ref) {
		return IssuesKind
	}
	if !ghRefRE.MatchString(ref) {
		return ""
	}
	for _, t := range types {
		if strings.HasPrefix(strings.TrimSpace(t), "issue.") {
			return IssuesKind
		}
	}
	return ""
}

// parseIssueRef turns an issue URL, owner/repo#N or #N (with defaultRepo) into the repository and
// number.
func parseIssueRef(ref, defaultRepo string) (string, int, bool) {
	ref = strings.TrimSpace(ref)
	repo, n := "", 0
	if m := issueURLRE.FindStringSubmatch(ref); m != nil {
		repo, n = m[1], atoi(m[2])
	} else if m := ghRefRE.FindStringSubmatch(ref); m != nil {
		repo, n = orDefault(m[1], defaultRepo), atoi(m[2])
	} else {
		return "", 0, false
	}
	if !validRepo(repo) || n <= 0 {
		return "", 0, false
	}
	return strings.ToLower(repo), n, true
}

func issueSubject(repo string, n int) SubjectID {
	return SubjectID(fmt.Sprintf("github:%s/issues/%d", repo, n))
}

func issuePath(repo string, n int) string { return fmt.Sprintf("/repos/%s/issues/%d", repo, n) }

// ghIssue is the part of GET /repos/{o}/{r}/issues/{n} this source uses.
type ghIssue struct {
	State       string          `json:"state"`
	StateReason string          `json:"state_reason"`
	ClosedAt    string          `json:"closed_at"`
	UpdatedAt   string          `json:"updated_at"`
	HTMLURL     string          `json:"html_url"`
	Comments    int             `json:"comments"`
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
	Labels      []struct {
		NodeID string `json:"node_id"`
		Name   string `json:"name"`
	} `json:"labels"`
}

// GitHubIssues watches GitHub issues.
type GitHubIssues struct {
	GH *GitHub
}

// NewGitHubIssues returns the issues source over gh.
func NewGitHubIssues(gh *GitHub) *GitHubIssues { return &GitHubIssues{GH: gh} }

func (a *GitHubIssues) Kind() string    { return IssuesKind }
func (a *GitHubIssues) Types() []string { return append([]string(nil), issueTypes...) }

const issueRefHelp = "give an issue as owner/repo#N, #N in this session's repository, or its https://github.com/o/r/issues/N URL"

func (a *GitHubIssues) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	repo, n, ok := parseIssueRef(ref, defaultRepo)
	if !ok {
		if defaultRepo == "" && ghRefRE.MatchString(strings.TrimSpace(ref)) {
			return Resolved{}, &ErrRefused{"a bare #N needs a GitHub repository in this session's working copy; give owner/repo#N"}
		}
		return Resolved{}, &ErrRefused{issueRefHelp}
	}
	var is ghIssue
	status, err := a.GH.getJSON(ctx, issuePath(repo, n), "", &is)
	switch {
	case err != nil:
		return Resolved{}, err
	case status == http.StatusNotFound || status == http.StatusGone || status == http.StatusForbidden:
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is not an issue your GitHub connection can read", repo, n)}
	case status != http.StatusOK:
		return Resolved{}, errors.New(ghAnswered(status))
	}
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is a pull request: watch it with pr.merged or pr.closed", repo, n)}
	}
	seed, _ := json.Marshal(newIssueTalk(rfcTime(is.UpdatedAt), a.GH.clock()))
	return Resolved{Subject: issueSubject(repo, n), URL: SafeURL(is.HTMLURL), Seed: seed}, nil
}

// issueCursor keeps the REST answer with its ETag and the GraphQL detail read for one REST answer.
type issueCursor struct {
	Issue ghCached[ghIssue] `json:"issue"`
	// DetailETag is the REST ETag the detail below was read for: the detail is read again only
	// when the REST answer changes, or when the previous attempt failed.
	DetailETag string      `json:"detail_etag,omitempty"`
	Detail     issueDetail `json:"detail"`
	// CloseOK says the detail's newest close is the one REST shows, so its closer may be told.
	// A detail can be current for reopens and labels and still lag on the close.
	CloseOK bool `json:"close_ok,omitempty"`
	// Confirmed says a second detail read was made for this REST answer. A timeline that lags
	// within the same second as REST's updated_at cannot be told from a current one, so a watch on
	// reopens or labels reads once more, issueConfirmAfter after DetailAt, before the answer counts
	// as final. An early poll (a watch joining) uses the answer in hand and does not confirm.
	Confirmed   bool      `json:"confirmed,omitempty"`
	DetailAt    time.Time `json:"detail_at,omitempty"`
	DetailFails int       `json:"detail_fails,omitempty"`
	// LabelMark is the newest label addition reported. An older one is never reported after it,
	// so taking a newer label off does not bring back one that was already told.
	LabelMark *issueLabeled `json:"label_mark,omitempty"`
	// Talk is what the comment reads keep.
	Talk issueTalk `json:"talk,omitzero"`
}

// issueDetail is what GraphQL adds: the newest close and what it names as the closer, the merged
// pull requests linked as closing the issue, the newest reopen and the newest label additions.
type issueDetail struct {
	// CloseReason is the newest close event's stateReason, to tell two closes in one second apart.
	CloseReason string `json:"close_reason,omitempty"`
	// UpdatedAt is the issue's updatedAt in the same GraphQL answer: an answer older than the
	// REST one may not show the change that REST already does.
	UpdatedAt string       `json:"updated_at,omitempty"`
	ClosedAt  string       `json:"closed_at,omitempty"`
	Closer    *issueCloser `json:"closer,omitempty"`
	// Linked are merged pull requests linked as closing the issue. They are not claimed to have
	// closed it: a repository can turn auto-closing off, and a link outlives the close it served.
	Linked     []issueCloser `json:"linked,omitempty"`
	ReopenID   string        `json:"reopen_id,omitempty"`
	ReopenedAt string        `json:"reopened_at,omitempty"`
	// ReopenPrev is the reopen before ReopenID, to tell a newer reopen in the same second from an
	// answer that lacks the one already read.
	ReopenPrev   string `json:"reopen_prev,omitempty"`
	ReopenPrevAt string `json:"reopen_prev_at,omitempty"`
	// Labeled are the newest label additions, oldest first.
	Labeled []issueLabeled `json:"labeled,omitempty"`
}

type issueLabeled struct {
	ID      string `json:"id"`
	At      string `json:"at"`
	LabelID string `json:"label_id,omitempty"`
	Name    string `json:"name"`
}

// issueCloser is a pull request or a commit. Repo, Number and Commit are checked before they are
// kept, so they may be written into a summary.
type issueCloser struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	Merged bool   `json:"merged,omitempty"`
	Commit string `json:"commit,omitempty"`
	URL    string `json:"url,omitempty"`
}

const goneIssue = "the issue was deleted, its repository is gone, or it can no longer be read with your GitHub connection"

// issueReasons are GitHub's close reasons; anything else is told as unspecified.
var issueReasons = map[string]bool{"completed": true, "not_planned": true, "duplicate": true}

// errTimelineBehind: the GraphQL answer is older than the REST one, so it may lack the change REST
// shows. It is read again.
var errTimelineBehind = errors.New("the issue's timeline is older than its REST answer")

func (a *GitHubIssues) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error) {
	m := issueSubjRE.FindStringSubmatch(string(subject))
	if m == nil {
		return nil, raw, Hint{}, fmt.Errorf("not a github_issues subject: %s", subject)
	}
	repo, n := m[1], atoi(m[2])
	var cur issueCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	prev := rfcTime(cur.Issue.Val.UpdatedAt)
	if err := actionsGet(a.GH, ctx, issuePath(repo, n), &cur.Issue, goneIssue); err != nil {
		return nil, raw, Hint{}, err
	}
	is := cur.Issue.Val
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return nil, raw, Hint{}, &ErrGone{"the issue number now names a pull request"}
	}
	closed := is.State == "closed"
	wants := func(typ string) bool { return want == nil || selects(want, typ) }

	// The detail is read only when a watch needs it. A reopen is looked for in any state: one
	// followed by a new close between two reads is still a reopen.
	needClosed := closed && wants(EventIssueClosed)
	needOther := wants(EventIssueReopened) || len(is.Labels) > 0 && wants(EventIssueLabeled)
	detailOK := cur.DetailETag != "" && cur.DetailETag == cur.Issue.ETag
	closeOK := detailOK && (cur.CloseOK || !closed)
	confirmDue := !cur.Confirmed && !a.GH.clock().Before(cur.DetailAt.Add(issueConfirmAfter))
	unserved := false
	if needClosed && !closeOK || needOther && (!detailOK || confirmDue) {
		d, err := a.GH.issueDetail(ctx, repo, n)
		// The timeline only grows: an answer older than REST's, or one without an event an
		// earlier answer had, lags and must not replace what was read.
		if err == nil && (olderThan(d.UpdatedAt, is.UpdatedAt) || cur.DetailETag != "" && lacks(d, cur.Detail)) {
			err = errTimelineBehind
		}
		var rl *ErrRateLimited
		switch {
		case errors.As(err, &rl):
			// Waiting out a limit is no failed read: the engine holds the subject until then.
			return nil, raw, Hint{}, err
		case err != nil:
			cur.DetailFails++
			unserved = !PokedSince(ctx).IsZero()
			if cur.DetailFails == 1 {
				log.Printf("watch: detail of issue %s#%d: %v", repo, n, err)
			}
			// issue.closed can be told from REST alone once the failures persist. A reopen or a
			// label has nothing to tell without the event, so a watch on the subject that needs
			// one fails the read and shows it in list_watches.
			if cur.DetailFails >= issueDetailFailLimit && needOther && !detailOK {
				return nil, raw, Hint{}, fmt.Errorf("the issue's events could not be read %d times: %w", cur.DetailFails, err)
			}
			if cur.DetailFails >= issueDetailFailLimit && detailOK && confirmDue {
				cur.Confirmed = true // the answer in hand stands; no endless confirmation reads
			}
		default:
			// A newest close other than REST's belongs to another close: the reopens and labels
			// of this answer stand, its closer does not, and the close is read again.
			// A second read for the same REST answer confirms it only once it is due: a read made
			// early for the closer may still lag on reopens and labels. A confirmation holds until
			// REST's answer changes, so a closer re-read after it does not ask for another.
			cur.Confirmed = detailOK && (cur.Confirmed || confirmDue)
			if !detailOK {
				cur.DetailAt = a.GH.clock()
			}
			cur.Detail, cur.DetailETag, detailOK = d, cur.Issue.ETag, true
			cur.CloseOK = !closed || sameInstant(d.ClosedAt, is.ClosedAt) && sameReason(d.CloseReason, is.StateReason)
			closeOK = cur.CloseOK
			if closeOK {
				cur.DetailFails = 0
			} else {
				cur.DetailFails++
			}
		}
	}

	at := a.GH.clock().UTC()
	num := fmt.Sprintf("%s#%d", repo, n)
	ref := "Issue " + num
	var events []Event
	if closed && (closeOK || cur.DetailFails >= issueDetailFailLimit) {
		reason := "unspecified"
		if issueReasons[is.StateReason] {
			reason = is.StateReason
		}
		sum := fmt.Sprintf("%s was closed (%s)", ref, reason)
		var data []DataItem
		switch {
		case !closeOK:
			sum += "; what closed it could not be read"
		case cur.Detail.Closer != nil:
			sum += " by " + cur.Detail.Closer.name()
			data = append(data, DataItem{Text: "closed by " + cur.Detail.Closer.name(), URL: cur.Detail.Closer.URL, Role: RoleCloser, Name: cur.Detail.Closer.short()})
		}
		if closeOK {
			for _, l := range cur.Detail.Linked {
				data = append(data, DataItem{Text: "linked merged " + l.name(), URL: l.URL, Role: RoleLinked, Name: l.short()})
			}
		}
		// The close time names the episode: closed, reopened and closed again is a new close.
		version := is.ClosedAt
		if version == "" {
			version = "closed"
		}
		events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueClosed, Version: version,
			Summary: sum + ".", Data: data, At: at, Ref: num, Result: reason})
	}
	if detailOK && cur.Detail.ReopenedAt != "" {
		if t, ok := eventSecond(cur.Detail.ReopenedAt); ok {
			// A reopen from before the watch was made is history (Occurred).
			events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueReopened,
				Version: orDefault(cur.Detail.ReopenID, cur.Detail.ReopenedAt), Summary: ref + " was reopened.", At: at, Occurred: t, Ref: num})
		}
	}
	if detailOK {
		if l, ok := newestPresentLabel(cur.Detail.Labeled, is); ok && (cur.LabelMark == nil || !labelBefore(l, *cur.LabelMark, cur.Detail.Labeled)) {
			if t, ok := eventSecond(l.At); ok {
				cur.LabelMark = &l
				names := make([]string, 0, len(is.Labels))
				for _, x := range is.Labels {
					names = append(names, x.Name)
				}
				sort.Strings(names)
				all := strings.Join(names, ", ")
				data := []DataItem{{Text: "added: " + l.Name, Role: RoleLabel, Name: l.Name}, {Text: "labels now: " + all, Role: RoleLabels, Name: all}}
				events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueLabeled,
					Version: orDefault(l.ID, l.At+":"+l.Name), Summary: ref + " was labelled.", Data: data, At: at, Occurred: t, Ref: num})
			}
		}
	}
	hint := Hint{After: issueOpenAfter, PokeUnserved: unserved}
	if err := a.pollComments(ctx, repo, n, &cur, prev, want); err != nil {
		hint.Partial = err.Error()
	}
	events = append(events, cur.Talk.events(Event{Source: IssuesKind, Subject: subject, At: at, Ref: num})...)
	out, _ := json.Marshal(cur)
	// No settled interval for a closed issue: an unchanged issue is a free 304, and a long hint
	// written back by a read that was running when a new watch joined would hold that watch back.
	return events, out, hint, nil
}

// lacks reports whether answer d misses an event that the earlier answer held had (a reopen only
// when d has none later) and that d's window (the last two reopens, the last issueLabeledWindow label additions) should still show: the
// window is not full, or the event is newer than the window's oldest. An event as old as the
// window's oldest may have been pushed out by events of the same second, and is taken as such,
// unless d ends on an event held had before its newest (rewound).
func lacks(d, held issueDetail) bool {
	if rewound(d, held) {
		return true
	}
	if held.ReopenID != "" && d.ReopenID != held.ReopenID && d.ReopenPrev != held.ReopenID &&
		!olderThan(held.ReopenedAt, d.ReopenedAt) && (d.ReopenPrev == "" || olderThan(d.ReopenPrevAt, held.ReopenedAt)) {
		return true
	}
	for _, h := range held.Labeled {
		found := false
		for _, x := range d.Labeled {
			found = found || x.ID == h.ID
		}
		if !found && (len(d.Labeled) < issueLabeledWindow || olderThan(d.Labeled[0].At, h.At)) {
			return true
		}
	}
	return false
}

// rewound reports whether d's newest reopen or label addition is one that held had before its
// newest. A current answer ends on held's newest or on a later event, so d is an older read even
// when every time in both is the same second, which the times alone cannot tell from a burst.
// An event the label filter drops (a deleted label) can leave d ending early too; lacks already
// refuses that answer, because its window is then not full.
func rewound(d, held issueDetail) bool {
	if held.ReopenPrev != "" && d.ReopenID == held.ReopenPrev {
		return true
	}
	if len(d.Labeled) == 0 || len(held.Labeled) < 2 {
		return false
	}
	newest := d.Labeled[len(d.Labeled)-1].ID
	for _, h := range held.Labeled[:len(held.Labeled)-1] {
		if h.ID == newest {
			return true
		}
	}
	return false
}

// newestPresentLabel is the newest label addition whose label is still on the issue: a label
// added and taken off again does not hide an earlier addition that stayed.
func newestPresentLabel(adds []issueLabeled, is ghIssue) (issueLabeled, bool) {
	for i := len(adds) - 1; i >= 0; i-- {
		for _, l := range is.Labels {
			if adds[i].LabelID != "" && l.NodeID != "" && adds[i].LabelID == l.NodeID ||
				(adds[i].LabelID == "" || l.NodeID == "") && adds[i].Name == l.Name {
				return adds[i], true
			}
		}
	}
	return issueLabeled{}, false
}

// eventSecond turns GitHub's event time, which has whole seconds, into an Occurred that ends the
// second: a watch made within the same second as the event is told rather than missing it.
func eventSecond(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC().Truncate(time.Second).Add(time.Second - time.Nanosecond), true
}

// labelBefore reports whether addition a came before b. Their places in the timeline read (adds,
// oldest first) decide; node ids carry no order. A b that is not in the read was pushed out of the
// window, since an answer that lacks it otherwise, or ends before it, is refused (lacks), so every
// addition read is after it.
func labelBefore(a, b issueLabeled, adds []issueLabeled) bool {
	ia, ib := -1, -1
	for i, x := range adds {
		if x.ID == a.ID {
			ia = i
		}
		if x.ID == b.ID {
			ib = i
		}
	}
	return ia >= 0 && ib >= 0 && ia < ib
}

// sameReason compares REST's state_reason with the close event's stateReason (GraphQL's enum, upper
// case). An empty side says nothing and does not count as a difference.
func sameReason(gql, rest string) bool {
	return gql == "" || rest == "" || strings.EqualFold(gql, rest)
}

// olderThan reports whether RFC 3339 time a is before b; false when either does not parse, so a
// missing time never holds an answer back.
func olderThan(a, b string) bool {
	ta, err1 := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	return err1 == nil && err2 == nil && ta.Before(tb)
}

// sameInstant compares two RFC 3339 times, false when either does not parse.
func sameInstant(a, b string) bool {
	ta, err1 := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	return err1 == nil && err2 == nil && ta.Equal(tb)
}

func (c issueCloser) name() string {
	if c.Commit != "" {
		return "commit " + c.Commit
	}
	s := fmt.Sprintf("PR %s#%d", c.Repo, c.Number)
	if c.Merged {
		s += " (merged)"
	}
	return s
}

// short is what name names, without its words.
func (c issueCloser) short() string {
	if c.Commit != "" {
		return c.Commit
	}
	return fmt.Sprintf("%s#%d", c.Repo, c.Number)
}

// issueDetailQuery reads the newest close and reopen, the newest label additions and the pull
// requests linked as closing the issue. last:N is the newest N, oldest first; ten label additions
// cover a burst of labels between two reads.
const issueDetailQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){updatedAt ` +
	`closed:timelineItems(last:1,itemTypes:[CLOSED_EVENT]){nodes{...on ClosedEvent{createdAt stateReason closer{__typename ...on PullRequest{number url merged repository{nameWithOwner}} ...on Commit{abbreviatedOid url}}}}}` +
	`reopened:timelineItems(last:2,itemTypes:[REOPENED_EVENT]){nodes{...on ReopenedEvent{id createdAt}}}` +
	`labeled:timelineItems(last:` + issueLabeledWindowS + `,itemTypes:[LABELED_EVENT]){nodes{...on LabeledEvent{id createdAt label{id name}}}}` +
	`closedByPullRequestsReferences(first:5,includeClosedPrs:true){nodes{number url merged repository{nameWithOwner}}}` +
	`}}}`

type gqlPR struct {
	Number     int    `json:"number"`
	URL        string `json:"url"`
	Merged     bool   `json:"merged"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type issueDetailAnswer struct {
	Repository *struct {
		Issue *struct {
			UpdatedAt string `json:"updatedAt"`
			Closed    struct {
				Nodes []struct {
					CreatedAt   string `json:"createdAt"`
					StateReason string `json:"stateReason"`
					Closer      *struct {
						Typename       string `json:"__typename"`
						AbbreviatedOid string `json:"abbreviatedOid"`
						gqlPR                 // a commit's url lands in gqlPR.URL as well
					} `json:"closer"`
				} `json:"nodes"`
			} `json:"closed"`
			Reopened struct {
				Nodes []struct {
					ID        string `json:"id"`
					CreatedAt string `json:"createdAt"`
				} `json:"nodes"`
			} `json:"reopened"`
			Labeled struct {
				Nodes []struct {
					ID        string `json:"id"`
					CreatedAt string `json:"createdAt"`
					Label     *struct {
						ID   string `json:"id"`
						Name string `json:"name"`
					} `json:"label"`
				} `json:"nodes"`
			} `json:"labeled"`
			ClosedBy struct {
				Nodes []gqlPR `json:"nodes"`
			} `json:"closedByPullRequestsReferences"`
		} `json:"issue"`
	} `json:"repository"`
}

var shortOidRE = regexp.MustCompile(`^[0-9a-f]{4,40}$`)

// issueDetail makes the GraphQL read.
func (g *GitHub) issueDetail(ctx context.Context, repo string, n int) (issueDetail, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var ans issueDetailAnswer
	if err := g.graphQL(ctx, issueDetailQuery, map[string]any{"owner": owner, "name": name, "number": n}, &ans); err != nil {
		return issueDetail{}, err
	}
	if ans.Repository == nil || ans.Repository.Issue == nil {
		return issueDetail{}, fmt.Errorf("GitHub's GraphQL answer has no issue %s#%d", repo, n)
	}
	is := ans.Repository.Issue
	d := issueDetail{UpdatedAt: is.UpdatedAt}
	pr := func(p gqlPR) (issueCloser, bool) {
		r := strings.ToLower(p.Repository.NameWithOwner)
		if !validRepo(r) || p.Number <= 0 {
			return issueCloser{}, false
		}
		return issueCloser{Repo: r, Number: p.Number, Merged: p.Merged, URL: SafeURL(p.URL)}, true
	}
	if len(is.Closed.Nodes) > 0 {
		e := is.Closed.Nodes[len(is.Closed.Nodes)-1]
		d.ClosedAt, d.CloseReason = e.CreatedAt, e.StateReason
		if c := e.Closer; c != nil {
			switch c.Typename {
			case "PullRequest":
				if p, ok := pr(c.gqlPR); ok {
					d.Closer = &p
				}
			case "Commit":
				if shortOidRE.MatchString(c.AbbreviatedOid) {
					d.Closer = &issueCloser{Commit: c.AbbreviatedOid, URL: SafeURL(c.gqlPR.URL)}
				}
			}
		}
	}
	for _, x := range is.ClosedBy.Nodes {
		p, ok := pr(x)
		if !ok || !p.Merged || len(d.Linked) >= issueClosersMax ||
			d.Closer != nil && d.Closer.Repo == p.Repo && d.Closer.Number == p.Number {
			continue
		}
		d.Linked = append(d.Linked, p)
	}
	if len(is.Reopened.Nodes) > 0 {
		e := is.Reopened.Nodes[len(is.Reopened.Nodes)-1]
		d.ReopenID, d.ReopenedAt = e.ID, e.CreatedAt
		if k := len(is.Reopened.Nodes); k > 1 {
			d.ReopenPrev, d.ReopenPrevAt = is.Reopened.Nodes[k-2].ID, is.Reopened.Nodes[k-2].CreatedAt
		}
	}
	for _, e := range is.Labeled.Nodes {
		if e.Label == nil || e.CreatedAt == "" {
			continue
		}
		d.Labeled = append(d.Labeled, issueLabeled{ID: e.ID, At: e.CreatedAt, LabelID: e.Label.ID, Name: e.Label.Name})
	}
	return d, nil
}

// graphQL makes one POST /graphql with the member's token, renewing it once on a 401, within the
// source's share of the hourly limit. GraphQL answers errors with a 200, so those are read too.
func (g *GitHub) graphQL(ctx context.Context, query string, vars map[string]any, v any) error {
	if until, ok := g.overBudget(); ok {
		return &ErrRateLimited{Until: until}
	}
	// A GraphQL limit is the token's, not one issue's: every subject waits it out.
	g.mu.Lock()
	until := g.gqlUntil
	g.mu.Unlock()
	if g.clock().Before(until) {
		return &ErrRateLimited{Until: until}
	}
	err := g.graphQLOnce(ctx, query, vars, v)
	var rl *ErrRateLimited
	if errors.As(err, &rl) {
		g.mu.Lock()
		if rl.Until.After(g.gqlUntil) {
			g.gqlUntil = rl.Until
		}
		g.mu.Unlock()
	}
	return err
}

// gqlLimited is a rate-limit answer: GitHub's wait when it names one, else gqlLimitWait.
func (g *GitHub) gqlLimited(resp *http.Response) error {
	until, ok := rateLimitUntil(resp, g.clock())
	if !ok {
		until = g.clock().Add(ghLimitWait)
	}
	return &ErrRateLimited{Until: until}
}

// gqlError is an answer with errors: the first one's type, and the field its path ends in.
type gqlError struct{ Type, Field string }

func (e *gqlError) Error() string { return "GitHub's GraphQL answer has errors (" + e.Type + ")" }

func (g *GitHub) graphQLOnce(ctx context.Context, query string, vars map[string]any, v any) error {
	tok, err := g.Token()
	if err != nil {
		return err
	}
	if tok == "" {
		return &ErrRefused{"GitHub is not connected (Settings > Connections)"}
	}
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	resp, err := g.post(ctx, "/graphql", body, tok)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && g.Renew != nil {
		resp.Body.Close()
		fresh, rerr := g.Renew(tok)
		switch {
		case rerr != nil:
			return fmt.Errorf("GitHub rejected the connection's token and renewing it failed: %w", rerr)
		case fresh == "" || fresh == tok:
			return errRejected
		}
		resp, err = g.post(ctx, "/graphql", body, fresh)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Counted as one request of the source's share. account is REST's: it would take GraphQL's
	// own hourly limit for the REST one.
	g.charge()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return g.gqlLimited(resp)
	case resp.StatusCode == http.StatusForbidden:
		// A secondary limit can come as a 403 without a wait header; only its body tells it from
		// a refused permission.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if _, ok := rateLimitUntil(resp, g.clock()); ok || strings.Contains(strings.ToLower(string(b)), "rate limit") {
			return g.gqlLimited(resp)
		}
		return fmt.Errorf("%s for GraphQL", ghAnswered(resp.StatusCode))
	case resp.StatusCode == http.StatusUnauthorized:
		return errRejected
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("%s for GraphQL", ghAnswered(resp.StatusCode))
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Path    []any  `json:"path"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&env); err != nil {
		return fmt.Errorf("GitHub's GraphQL answer could not be read: %w", err)
	}
	if len(env.Errors) > 0 {
		// GraphQL answers a primary or secondary rate limit with a 200 and an error of this type.
		// GitHub's text is read only to classify the answer, never passed on.
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return g.gqlLimited(resp)
		}
		for _, e := range env.Errors {
			if e.Type == "RATE_LIMITED" || strings.Contains(strings.ToLower(e.Message), "rate limit") {
				return g.gqlLimited(resp)
			}
		}
		// The message is GitHub's text; only the type, a fixed vocabulary, is passed on. Data
		// beside errors is partial and is not used.
		ge := &gqlError{Type: CleanText(env.Errors[0].Type, 40)}
		if p := env.Errors[0].Path; len(p) > 0 {
			ge.Field, _ = p[len(p)-1].(string)
		}
		return ge
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return fmt.Errorf("GitHub's GraphQL answer has no data")
	}
	return json.Unmarshal(env.Data, v)
}

func (g *GitHub) post(ctx context.Context, path string, body []byte, tok string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.API, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	client := g.Client
	if client == nil {
		client = redirectpolicy.Client(0)
	}
	return client.Do(req)
}
