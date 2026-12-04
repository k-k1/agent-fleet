package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// The GitHub issues source of ADR 0133 §9 ("Trackers"): a session waits for an issue to be closed,
// reopened or labelled instead of re-reading it with gh on a timer. It is its own source, as
// github_actions is, so an issue watch cannot be asked for a pull request type and wait forever;
// a reference in the pull request shape goes here when the watch asks for issue types.
//
// Subject: github:o/r/issues/<n>. It never matches the pull request subject (o/r#<n>), so the two
// sources do not share one, and it is not sent to the Control Plane's webhook registry.
//
// Reads: the issue over REST with its ETag (a 304 is free), and, only when that answer changed and
// a watch needs what REST does not carry, one GraphQL read for the closing pull request and the
// times of the newest close, reopen and label events. Both count against the GitHub source's share
// of the hourly limit.

// Event types of the issues source.
const (
	EventIssueClosed   = "issue.closed"
	EventIssueReopened = "issue.reopened"
	EventIssueLabeled  = "issue.labeled"
)

// IssuesKind is the source name.
const IssuesKind = "github_issues"

var issueTypes = []string{EventIssueClosed, EventIssueReopened, EventIssueLabeled}

const (
	// issueOpenAfter: an issue changes on a human's time scale and a 304 costs nothing, so the
	// PR source's open interval is reused.
	issueOpenAfter = ghOpenAfter
	// issueDetailFailLimit is how many GraphQL reads in a row may fail before issue.closed is told
	// without its closing pull request, and before the read as a whole fails for the other types.
	issueDetailFailLimit = 3
	// issueClosersMax bounds the pull requests named on one close.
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
	HTMLURL     string          `json:"html_url"`
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
	Labels      []struct {
		Name string `json:"name"`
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
		return Resolved{}, fmt.Errorf("GitHub answered %d", status)
	}
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is a pull request: watch it with pr.merged or pr.closed", repo, n)}
	}
	return Resolved{Subject: issueSubject(repo, n), URL: SafeURL(is.HTMLURL)}, nil
}

// issueCursor keeps the REST answer with its ETag and the GraphQL detail read for one REST answer.
type issueCursor struct {
	Issue ghCached[ghIssue] `json:"issue"`
	// DetailETag is the REST ETag the detail below was read for: the detail is read again only
	// when the REST answer changes, or when the previous attempt failed.
	DetailETag  string      `json:"detail_etag,omitempty"`
	Detail      issueDetail `json:"detail"`
	DetailFails int         `json:"detail_fails,omitempty"`
}

// issueDetail is what GraphQL adds: when the newest close, reopen and label happened, and what
// closed the issue.
type issueDetail struct {
	ClosedAt   string        `json:"closed_at,omitempty"`
	Closers    []issueCloser `json:"closers,omitempty"`
	ReopenedAt string        `json:"reopened_at,omitempty"`
	LabeledAt  string        `json:"labeled_at,omitempty"`
	Label      string        `json:"label,omitempty"`
}

// issueCloser is a pull request or a commit that closed the issue. Repo and Number are checked
// before they are kept, so they may be written into a summary.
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
	if err := actionsGet(a.GH, ctx, issuePath(repo, n), &cur.Issue, goneIssue); err != nil {
		return nil, raw, Hint{}, err
	}
	is := cur.Issue.Val
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return nil, raw, Hint{}, &ErrGone{"the issue number now names a pull request"}
	}
	closed := is.State == "closed"
	reopened := !closed && is.StateReason == "reopened"
	wants := func(typ string) bool { return want == nil || selects(want, typ) }

	// The detail is read only when a watch needs it for the state the issue is in.
	need := closed && wants(EventIssueClosed) ||
		reopened && wants(EventIssueReopened) ||
		len(is.Labels) > 0 && wants(EventIssueLabeled)
	detailOK := cur.DetailETag != "" && cur.DetailETag == cur.Issue.ETag
	unserved := false
	if need && !detailOK {
		d, err := a.GH.issueDetail(ctx, repo, n)
		if err != nil {
			cur.DetailFails++
			unserved = !PokedSince(ctx).IsZero()
			if cur.DetailFails == 1 {
				log.Printf("watch: detail of issue %s#%d: %v", repo, n, err)
			}
			// issue.closed can still be told from REST alone once the failures persist; the
			// other types have nothing to tell without the event times, so the read fails and
			// shows in list_watches.
			if cur.DetailFails >= issueDetailFailLimit && !closed {
				return nil, raw, Hint{}, fmt.Errorf("the issue's events could not be read %d times: %w", cur.DetailFails, err)
			}
		} else {
			cur.Detail, cur.DetailETag, cur.DetailFails, detailOK = d, cur.Issue.ETag, 0, true
		}
	}

	at := a.GH.clock().UTC()
	ref := fmt.Sprintf("Issue %s#%d", repo, n)
	var events []Event
	if closed && (detailOK || cur.DetailFails >= issueDetailFailLimit) {
		reason := "unspecified"
		if issueReasons[is.StateReason] {
			reason = is.StateReason
		}
		var closers []issueCloser
		if detailOK {
			closers = cur.Detail.Closers
		}
		sum := fmt.Sprintf("%s was closed (%s)", ref, reason)
		var data []DataItem
		if len(closers) > 0 {
			names := make([]string, 0, len(closers))
			for _, c := range closers {
				names = append(names, c.name())
				data = append(data, DataItem{Text: c.name(), URL: c.URL})
			}
			sum += " by " + strings.Join(names, ", ")
		} else if !detailOK {
			sum += "; what closed it could not be read"
		}
		// The close time names the episode: closed, reopened and closed again is a new close.
		version := is.ClosedAt
		if version == "" {
			version = "closed"
		}
		events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueClosed, Version: version,
			Summary: sum + ".", Data: data, At: at})
	}
	if reopened && detailOK && cur.Detail.ReopenedAt != "" {
		if t, err := time.Parse(time.RFC3339, cur.Detail.ReopenedAt); err == nil {
			// A reopen that happened before the watch was made is history (Occurred).
			events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueReopened, Version: cur.Detail.ReopenedAt,
				Summary: ref + " was reopened.", At: at, Occurred: t.UTC()})
		}
	}
	labels := make([]string, 0, len(is.Labels))
	for _, l := range is.Labels {
		labels = append(labels, l.Name)
	}
	sort.Strings(labels)
	// The newest label added counts while it is still on the issue: one added and taken off again
	// between two reads is not told.
	if detailOK && cur.Detail.LabeledAt != "" && slices.Contains(labels, cur.Detail.Label) {
		if t, err := time.Parse(time.RFC3339, cur.Detail.LabeledAt); err == nil {
			data := []DataItem{{Text: "added: " + cur.Detail.Label}, {Text: "labels now: " + strings.Join(labels, ", ")}}
			events = append(events, Event{Source: IssuesKind, Subject: subject, Type: EventIssueLabeled, Version: cur.Detail.LabeledAt,
				Summary: ref + " was labelled.", Data: data, At: at, Occurred: t.UTC()})
		}
	}
	out, _ := json.Marshal(cur)
	hint := Hint{After: issueOpenAfter, PokeUnserved: unserved}
	if closed && (detailOK || !need) && !wants(EventIssueReopened) && !wants(EventIssueLabeled) {
		// Only a reopen changes a closed issue for an issue.closed watch; it is still read, rarely.
		hint.After, hint.Settled = ghSettledAfter, true
	}
	return events, out, hint, nil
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

// issueDetailQuery reads the newest close, reopen and label events and the pull requests linked
// as closing the issue. last:1 is the newest of each kind.
const issueDetailQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){` +
	`closed:timelineItems(last:1,itemTypes:[CLOSED_EVENT]){nodes{...on ClosedEvent{createdAt closer{__typename ...on PullRequest{number url merged repository{nameWithOwner}} ...on Commit{abbreviatedOid url}}}}}` +
	`reopened:timelineItems(last:1,itemTypes:[REOPENED_EVENT]){nodes{...on ReopenedEvent{createdAt}}}` +
	`labeled:timelineItems(last:1,itemTypes:[LABELED_EVENT]){nodes{...on LabeledEvent{createdAt label{name}}}}` +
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
			Closed struct {
				Nodes []struct {
					CreatedAt string `json:"createdAt"`
					Closer    *struct {
						Typename       string `json:"__typename"`
						AbbreviatedOid string `json:"abbreviatedOid"`
						gqlPR                 // a commit's url lands in gqlPR.URL as well
					} `json:"closer"`
				} `json:"nodes"`
			} `json:"closed"`
			Reopened struct {
				Nodes []struct {
					CreatedAt string `json:"createdAt"`
				} `json:"nodes"`
			} `json:"reopened"`
			Labeled struct {
				Nodes []struct {
					CreatedAt string `json:"createdAt"`
					Label     *struct {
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

// issueDetail makes the GraphQL read. The closers are the pull request (or commit) the newest close
// event names, then the merged pull requests linked as closing the issue, without repeats.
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
	var d issueDetail
	seen := map[string]bool{}
	addPR := func(p gqlPR, closedIt bool) {
		r := strings.ToLower(p.Repository.NameWithOwner)
		key := fmt.Sprintf("%s#%d", r, p.Number)
		if !validRepo(r) || p.Number <= 0 || seen[key] || len(d.Closers) >= issueClosersMax || !closedIt && !p.Merged {
			return
		}
		seen[key] = true
		d.Closers = append(d.Closers, issueCloser{Repo: r, Number: p.Number, Merged: p.Merged, URL: SafeURL(p.URL)})
	}
	if len(is.Closed.Nodes) > 0 {
		e := is.Closed.Nodes[len(is.Closed.Nodes)-1]
		d.ClosedAt = e.CreatedAt
		if c := e.Closer; c != nil {
			switch c.Typename {
			case "PullRequest":
				addPR(c.gqlPR, true)
			case "Commit":
				if shortOidRE.MatchString(c.AbbreviatedOid) {
					d.Closers = append(d.Closers, issueCloser{Commit: c.AbbreviatedOid, URL: SafeURL(c.gqlPR.URL)})
				}
			}
		}
	}
	for _, p := range is.ClosedBy.Nodes {
		addPR(p, false)
	}
	if len(is.Reopened.Nodes) > 0 {
		d.ReopenedAt = is.Reopened.Nodes[len(is.Reopened.Nodes)-1].CreatedAt
	}
	if len(is.Labeled.Nodes) > 0 {
		e := is.Labeled.Nodes[len(is.Labeled.Nodes)-1]
		d.LabeledAt = e.CreatedAt
		if e.Label != nil {
			d.Label = e.Label.Name
		}
	}
	return d, nil
}

// graphQL makes one POST /graphql with the member's token, renewing it once on a 401, within the
// source's share of the hourly limit. GraphQL answers errors with a 200, so those are read too.
func (g *GitHub) graphQL(ctx context.Context, query string, vars map[string]any, v any) error {
	if until, ok := g.overBudget(); ok {
		return &ErrRateLimited{Until: until}
	}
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
	g.account(resp)
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		if until, ok := rateLimitUntil(resp, g.clock()); ok {
			return &ErrRateLimited{Until: until}
		}
		return fmt.Errorf("GitHub answered %d for GraphQL", resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized:
		return errRejected
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("GitHub answered %d for GraphQL", resp.StatusCode)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil {
		return fmt.Errorf("GitHub's GraphQL answer could not be read: %w", err)
	}
	if len(env.Errors) > 0 {
		// The message is GitHub's text; only the type, a fixed vocabulary, is passed on.
		return fmt.Errorf("GitHub's GraphQL answer has errors (%s)", CleanText(env.Errors[0].Type, 40))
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
