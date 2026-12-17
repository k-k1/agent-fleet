// Package workitems is the Agent's half of the work item inbox (docs/log/80, ADR 0061): the
// provider adapters (GitHub, Jira, Bitbucket, GitLab, Gitea / Forgejo) behind the /work-items/* routes, which routes.go
// in package main mounts.
package workitems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Work item inbox — the fetching half (docs/log/80 / ADR 0061).
//
// The Control Plane owns the saved queries and the cache; this Agent owns the provider
// tokens. CP posts the queries here, we resolve them against the provider and hand back
// NON-SECRET rows (key / title / state / url / assignee / labels). The token never
// leaves the container and no description or comment is returned — those are read inside
// the session, where the agent can use `gh` or the `jira` CLI.
//
// Deliberately NOT via the `gh` CLI (ADR 0061 decision 3). This process is the very
// credential helper that hands `gh` its GH_TOKEN, so shelling out would be a round trip
// through our own wrapper; and an unattended job running every 5 minutes must not depend on
// `gh --json` field names, which move with the binary's version.
//
// This feature stores nothing in the container: no cache, no state, no config.

const (
	// workItemFetchPerQuery caps one query's rows. Full synchronisation is a non-goal
	// (docs/log/80 §80.12) — the saved query is what keeps the rail short. A query that
	// matches more says so on the rail (workItemTruncOut) instead of dropping rows silently.
	// 50 is Bitbucket's largest page, and Jira shares it.
	workItemFetchPerQuery = 50
	// workItemFetchGitHub is GitHub's own cap: /search/issues takes per_page up to 100. At 50
	// a plain `is:open involves:@me` already overflowed for an active member (#1095).
	workItemFetchGitHub = 100
	// workItemFetchQueries caps how many queries one request may carry, so a bad CP
	// request cannot fan out into an unbounded number of provider calls.
	workItemFetchQueries = 10
)

var workItemHTTPClient = redirectpolicy.Client(20 * time.Second)

type workItemQueryIn struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Query    string `json:"query"`
}

// workItemOut is one row. Kind is "issue" or "pr"; State is normalised across providers
// to open / in_progress / in_review / done / other; Repo is "owner/name" when the provider has one
// (the Console seeds the launch target from it).
type workItemOut struct {
	QueryID  string   `json:"queryId"`
	Provider string   `json:"provider"`
	Kind     string   `json:"kind"`
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	State    string   `json:"state"`
	URL      string   `json:"url"`
	Assignee string   `json:"assignee"`
	Labels   []string `json:"labels"`
	// Type is the tracker's own issue type (GitHub's issue type, Jira's issuetype), "" when the
	// tracker has none. The branch-name resolver maps it to a kind before the labels (ADR 0103
	// decision 4).
	Type string `json:"type"`
	// LabelColors maps a label name to the tracker's own colour as lowercase "rrggbb". Only
	// GitHub's and Gitea's lists carry label colours; a label missing here is drawn in a colour derived from its
	// name. Never nil, so it marshals to {} rather than null.
	LabelColors map[string]string `json:"labelColors"`
	Repo        string            `json:"repo"`
	UpdatedAt   string            `json:"updatedAt"`
	// Comments is the comment count the provider's LIST response already carries (GitHub search's
	// `comments`, Bitbucket's `comment_count`). null means the provider's list does not say (Jira's
	// search returns none), which is not the same as a known 0: the Console only reads growth when
	// both the remembered and the current count are known. It never asks per row.
	CommentCount *int `json:"commentCount"`
	// Checks and Mergeable are filled for open GitHub pull requests only (see
	// githubEnrichPullRequests). Zero values mean "not read", which the rail draws as nothing —
	// the same as "no checks", and never as green.
	Checks    workItemChecksOut `json:"checks"`
	Mergeable string            `json:"mergeable"`
	// CIHead is the head commit Checks and Mergeable were read for (a full id from GitHub, the
	// list payload's abbreviated source hash from Bitbucket), set only on a row whose CI the
	// refresh actually read. The Control Plane keeps a CI value only for the same head and orders
	// it by its own stamp (#5514). "" = not read, or a row of a provider that has none.
	CIHead string `json:"ciHead,omitempty"`
	// CanComment is set on Bitbucket rows only, and only when the stored connection is known to
	// hold the pull request write scope (gitx.BitbucketCanComment). Absent or false = the Console
	// draws no report-back control. GitHub and Jira rows leave it false: their comment path has
	// never been gated on a recorded scope.
	CanComment bool `json:"canComment"`

	// nodeID is GitHub's global ID, the key the enrichment call looks rows up by. Not on the wire.
	nodeID string
	// srcHash and dstHash are a Bitbucket pull request's source and destination commit ids as the
	// list read them: the cache key of its status enrichment. Not on the wire.
	srcHash, dstHash string
	// bbAuth is the Authorization header the Bitbucket list was read with; the status reads reuse it
	// so enrichment never starts a token refresh of its own.
	bbAuth string
}

// gitHubLabel is one entry of a GitHub issue's or pull request's `labels` array.
type gitHubLabel struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

var hexColorRe = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)

// gitHubLabelColors keeps the colours that are well-formed "rrggbb". The value ends up in a
// CSS custom property on the Console, so anything else is dropped here rather than trusted.
func gitHubLabelColors(labels []gitHubLabel) map[string]string {
	out := map[string]string{}
	for _, l := range labels {
		if l.Name != "" && hexColorRe.MatchString(l.Color) {
			out[l.Name] = strings.ToLower(l.Color)
		}
	}
	return out
}

// workItemTruncOut marks a query that matched more rows than one page carries. Total is the
// provider's count of matches, or 0 when the provider does not say (the page was simply
// full). Only truncated queries are listed.
type workItemTruncOut struct {
	QueryID string `json:"queryId"`
	Total   int    `json:"total"`
}

type workItemErrOut struct {
	QueryID string `json:"queryId"`
	Message string `json:"message"`
}

// HandleWorkItemsFetch — POST /work-items/fetch {queries:[{id,provider,query}]}.
//
// Per-query failures come back in `errors`, not as an HTTP error: one broken query
// (a typo, a revoked token) must not blank the whole rail, and the Console shows the
// message on that query's row.
func HandleWorkItemsFetch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Queries []workItemQueryIn `json:"queries"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	items := []workItemOut{}
	errs := []workItemErrOut{}
	truncs := []workItemTruncOut{}
	if len(in.Queries) == 0 {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "errors": errs, "truncated": truncs})
		return
	}
	if len(in.Queries) > workItemFetchQueries {
		in.Queries = in.Queries[:workItemFetchQueries]
	}
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	items, errs, truncs = fetchWorkItems(r.Context(), s, in.Queries)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "errors": errs, "truncated": truncs})
}

// fetchWorkItems resolves every query, then enriches the Bitbucket rows once over all of them:
// the status budget, the rate-limit stop and the deadline are per refresh, not per query.
//
// The GitLab and Gitea / Forgejo queries run at once, and beside the other providers': a member's
// own server is often behind a VPN, and one that does not answer would otherwise add its wait to
// theirs past the Control Plane's deadline, which blanks every other provider's rows too.
func fetchWorkItems(ctx context.Context, s *secrets.Data, queries []workItemQueryIn) ([]workItemOut, []workItemErrOut, []workItemTruncOut) {
	started := time.Now()
	seq := bitbucketNextRefresh()
	listLimited := false
	results := make([]workItemQueryResult, len(queries))
	// A copy: a GitHub token renewed below is written into s.Git (AdoptGitHub).
	forgeStore := &secrets.Data{Git: maps.Clone(s.Git)}
	var forges sync.WaitGroup
	for i, q := range queries {
		if session.IsForgeLinkProvider(strings.TrimSpace(q.Provider)) {
			forges.Go(func() { results[i] = runWorkItemQuery(ctx, forgeStore, q, nil) })
		}
	}
	// The other providers' rows sit in one slice while they are enriched, so nothing here waits for
	// a forge. results[i] of these queries is written by this goroutine only.
	var others []workItemOut
	for i, q := range queries {
		if !session.IsForgeLinkProvider(strings.TrimSpace(q.Provider)) {
			results[i] = runWorkItemQuery(ctx, s, q, &listLimited)
			others = append(others, results[i].rows...)
		}
	}
	bitbucketEnrichItems(s, others, started, seq, listLimited)
	forges.Wait()

	items := []workItemOut{}
	errs := []workItemErrOut{}
	truncs := []workItemTruncOut{}
	for i, q := range queries {
		r := results[i]
		if !session.IsForgeLinkProvider(strings.TrimSpace(q.Provider)) {
			r.rows, others = others[:len(r.rows)], others[len(r.rows):]
		}
		if r.err != nil {
			errs = append(errs, workItemErrOut{QueryID: q.ID, Message: r.err.Error()})
			continue
		}
		items = append(items, r.rows...)
		if workItemTruncated(len(r.rows), r.total, workItemFetchCap(q.Provider)) {
			truncs = append(truncs, workItemTruncOut{QueryID: q.ID, Total: r.total})
		}
	}
	return items, errs, truncs
}

type workItemQueryResult struct {
	rows  []workItemOut
	total int
	err   error
}

func runWorkItemQuery(ctx context.Context, s *secrets.Data, q workItemQueryIn, bitbucketListLimited *bool) workItemQueryResult {
	rows, total, err := fetchWorkItemQuery(ctx, s, q, bitbucketListLimited)
	return workItemQueryResult{rows, total, err}
}

// workItemFetchCap is the page size asked of the provider a query names.
func workItemFetchCap(provider string) int {
	switch strings.TrimSpace(provider) {
	case "", "github":
		return workItemFetchGitHub
	}
	return workItemFetchPerQuery
}

// workItemTruncated decides whether a query matched more than the rail received. A known total
// is trusted; without one, a full page is taken to mean there is more (Jira's newer search and
// Bitbucket's projected page do not count). The cost of that guess is one needless note on the
// rare query that matches exactly the cap.
func workItemTruncated(fetched, total, capN int) bool {
	if total > 0 {
		return total > fetched
	}
	return fetched >= capN
}

// fetchWorkItemQuery resolves one saved query. total is the provider's count of matches, or 0
// when it does not report one.
func fetchWorkItemQuery(ctx context.Context, s *secrets.Data, q workItemQueryIn, bitbucketListLimited *bool) ([]workItemOut, int, error) {
	query := strings.TrimSpace(q.Query)
	if query == "" {
		return nil, 0, fmt.Errorf("query is empty")
	}
	switch strings.TrimSpace(q.Provider) {
	case "", "github":
		var rows []workItemOut
		var total int
		err := gitx.WithGitHubToken(s, errors.New("GitHub is not connected"), func(tok string) (e error) {
			rows, total, e = githubSearchWorkItems(tok, q.ID, query)
			return e
		})
		return rows, total, err
	case "jira":
		if !jirax.Connected(s.Jira) {
			return nil, 0, fmt.Errorf("Jira is not connected")
		}
		rows, err := jiraSearchWorkItems(s.Jira, q.ID, query)
		return rows, 0, err
	case "bitbucket":
		// bitbucketAuthHeader is what decides whether we are connected: there are two paths
		// (OAuth and an API token), and "connected" is defined nowhere else.
		rows, err := bitbucketSearchWorkItems(s, q.ID, query, bitbucketListLimited)
		return rows, 0, err
	case session.LinkGitLab, session.LinkGitea:
		return forgeListWorkItems(ctx, s, strings.TrimSpace(q.Provider), q.ID, query)
	default:
		return nil, 0, fmt.Errorf("unsupported provider: %s", q.Provider)
	}
}

// githubSearchWorkItems resolves one saved search through GET /search/issues, which
// covers issues and pull requests in one call and is what the GitHub UI's own "assigned
// to me" view is built on. One page only — see workItemFetchGitHub. The second result is
// GitHub's total_count, which is what tells the rail how many rows the page left out.
//
// advanced_search=true is what lets a saved query use `OR` and parentheses. Members need them
// to ask one query for "assigned to me OR mine OR waiting on my review" — `assignee:` alone
// never matches a pull request they opened, because GitHub does not make a PR's author its
// assignee. Without the parameter GitHub answers 422, which reads as their typo. Measured before turning it on: queries that use no
// operator return the identical rows either way (`author:@me is:open`, `assignee:@me is:pr`),
// so it does not reinterpret the queries members already saved.
//
// The Console's default query deliberately does NOT use `OR` (WorkItemQueryModal.tsx): a
// workspace keeps the Agent it started with, so after an upgrade the previous image is still
// answering here, and a default that only this one can parse would greet those members with
// that same 422.
//
// The token is the Connections one, whose scope is `repo` (no `read:org`), and the
// host is fixed to github.com: GitHub Enterprise Server is out of scope for v1, exactly
// as for the `gh` wrapper (docs/build/08 §8.3).
func githubSearchWorkItems(token, queryID, query string) ([]workItemOut, int, error) {
	rows, total, err := githubSearchOnce(token, queryID, query)
	var rej *githubQueryRejected
	if errors.As(err, &rej) && rej.needsTypeQualifier() && !githubQueryHasTypeQualifier(query) {
		// GitHub rolls the "must include is:issue or is:pull-request" requirement out per
		// account, so a saved query that worked yesterday can start failing with no edit.
		// The combined qualifier loses nothing (measured: 342 = 97 issues + 245 PRs). One retry,
		// never a loop; a second failure reports GitHub's own words.
		return githubSearchOnce(token, queryID, "(is:issue OR is:pull-request) ("+query+")")
	}
	return rows, total, err
}

// githubQueryRejected is a 422 from /search/issues carrying GitHub's explanation.
type githubQueryRejected struct{ msg string }

func (e *githubQueryRejected) Error() string { return "github rejected the query: " + e.msg }

// needsTypeQualifier reports the one 422 that is fixable without the member: GitHub's
// "Query must include 'is:issue' or 'is:pull-request'".
func (e *githubQueryRejected) needsTypeQualifier() bool {
	m := strings.ToLower(e.msg)
	return strings.Contains(m, "must include") && strings.Contains(m, "is:issue") && (strings.Contains(m, "is:pull-request") || strings.Contains(m, "is:pr"))
}

// githubTypeQualifierRe matches the positive qualifiers that already say what kind of item is
// wanted. A leading `-` is deliberately not a separator: `-is:pr` does not satisfy GitHub's
// requirement. (A negation right after a parenthesis, `(-is:pr`, is not told apart; it is rare.)
var githubTypeQualifierRe = regexp.MustCompile(`(?i)(?:^|[\s(])(?:is:(?:issue|pr|pull-request)|type:(?:issue|pr))(?:$|[\s)])`)

// githubQuotedRe is a double-quoted phrase, which GitHub treats as literal text.
var githubQuotedRe = regexp.MustCompile(`"[^"]*"`)

func githubQueryHasTypeQualifier(query string) bool {
	return githubTypeQualifierRe.MatchString(githubQuotedRe.ReplaceAllString(query, `""`))
}

// githubErrorText extracts GitHub's explanation from an error body (`message` plus any
// `errors[].message`), stripped of control bytes and bounded: it ends up in a row the Console
// renders, and the body is remote input.
func githubErrorText(body []byte) string {
	var e struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	text := ""
	if json.Unmarshal(body, &e) == nil {
		text = e.Message
		for _, x := range e.Errors {
			if x.Message != "" && !strings.Contains(text, x.Message) {
				text += "; " + x.Message
			}
		}
	}
	text = workItemProviderText(text)
	if text == "" {
		return "no reason given"
	}
	return text
}

// workItemProviderText bounds remote text and removes controls that can disguise it in the UI.
func workItemProviderText(text string) string {
	text = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)), " ")
	if r := []rune(text); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return text
}

// githubSearchOnce is one GET /search/issues call.
func githubSearchOnce(token, queryID, query string) ([]workItemOut, int, error) {
	u := "https://api.github.com/search/issues?per_page=" + fmt.Sprint(workItemFetchGitHub) +
		"&sort=updated&order=desc&advanced_search=true&q=" + url.QueryEscape(query)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, 0, err
	}
	gitx.GithubHeaders(req, token)
	resp, err := workItemHTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			// 403 covers rate limiting as well as permissions. Without telling the two apart, a
			// user told to re-connect re-authenticates for nothing.
			if strings.Contains(strings.ToLower(string(body)), "rate limit") {
				return nil, 0, fmt.Errorf("github rate limit reached")
			}
			if resp.StatusCode == http.StatusUnauthorized {
				return nil, 0, gitx.NewGitHubUnauthorized("github rejected the token (re-connect GitHub)")
			}
			return nil, 0, fmt.Errorf("github rejected the token (re-connect GitHub)")
		case http.StatusUnprocessableEntity:
			return nil, 0, &githubQueryRejected{githubErrorText(body)}
		}
		return nil, 0, fmt.Errorf("github search %d", resp.StatusCode)
	}
	rows, err := parseGitHubSearchItems(body, queryID)
	if err != nil {
		return nil, 0, err
	}
	githubEnrichPullRequests(token, rows)
	var tc struct {
		TotalCount int `json:"total_count"`
	}
	_ = json.Unmarshal(body, &tc)
	return rows, tc.TotalCount, nil
}

// knownCount keeps a count the provider actually sent. Absent or negative stays nil, never 0.
func knownCount(p *int) *int {
	if p == nil || *p < 0 {
		return nil
	}
	return p
}

// parseGitHubSearchItems maps a /search/issues body onto the shared row shape. Split out
// from the HTTP call so the mapping — the part that actually decides what the rail shows
// — is testable without a network.
func parseGitHubSearchItems(body []byte, queryID string) ([]workItemOut, error) {
	var gr struct {
		Items []struct {
			NodeID      string          `json:"node_id"`
			Number      int             `json:"number"`
			Title       string          `json:"title"`
			State       string          `json:"state"`
			StateReason string          `json:"state_reason"`
			Status      json.RawMessage `json:"status"`
			HTMLURL     string          `json:"html_url"`
			RepoURL     string          `json:"repository_url"`
			UpdatedAt   string          `json:"updated_at"`
			Comments    *int            `json:"comments"`
			Draft       bool            `json:"draft"`
			PullRequest *struct {
				URL string `json:"url"`
			} `json:"pull_request"`
			Assignees []struct {
				Login string `json:"login"`
			} `json:"assignees"`
			Labels []gitHubLabel `json:"labels"`
			// Type is null unless the organisation has issue types set up.
			Type *struct {
				Name string `json:"name"`
			} `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &gr); err != nil {
		return nil, err
	}
	out := make([]workItemOut, 0, len(gr.Items))
	for _, it := range gr.Items {
		repo := repoFromGitHubAPIURL(it.RepoURL)
		kind := "issue"
		var state string
		if it.PullRequest != nil {
			kind = "pr"
			state = normalizeGitHubState(it.State, it.Draft)
		} else {
			state = normalizeGitHubIssueState(it.State, it.Status)
		}
		assignee := ""
		if len(it.Assignees) > 0 {
			assignee = it.Assignees[0].Login
		}
		labels := make([]string, 0, len(it.Labels))
		for _, l := range it.Labels {
			labels = append(labels, l.Name)
		}
		typ := ""
		if it.Type != nil {
			typ = it.Type.Name
		}
		key := fmt.Sprintf("%s#%d", repo, it.Number)
		if repo == "" {
			key = fmt.Sprintf("#%d", it.Number)
		}
		out = append(out, workItemOut{
			QueryID: queryID, Provider: "github", Kind: kind, Key: key,
			Title: it.Title, State: state,
			URL: it.HTMLURL, Assignee: assignee, Labels: labels, Type: typ,
			LabelColors: gitHubLabelColors(it.Labels), Repo: repo, UpdatedAt: it.UpdatedAt, CommentCount: knownCount(it.Comments),
			nodeID: it.NodeID,
		})
	}
	return out, nil
}

func normalizeGitHubIssueState(state string, status json.RawMessage) string {
	base := normalizeGitHubState(state, false)
	if base != "open" || len(status) == 0 {
		return base
	}
	// Both active statuses belong to the started category. An unfamiliar status shape
	// must leave the issue's state readable while the GitHub API field is in preview.
	var issueStatus struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(status, &issueStatus); err != nil {
		return base
	}
	switch issueStatus.Name {
	case "In progress":
		return "in_progress"
	case "In review":
		return "in_review"
	default:
		return base
	}
}

// normalizeGitHubState maps GitHub's two states onto the shared vocabulary. A draft PR
// is in_progress rather than open: it is the one case where "open" would tell the reader
// something untrue (nobody is waiting on them).
func normalizeGitHubState(state string, draft bool) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "open":
		if draft {
			return "in_progress"
		}
		return "open"
	case "closed":
		return "done"
	default:
		return "other"
	}
}

// repoFromGitHubAPIURL turns "https://api.github.com/repos/owner/name" into "owner/name"
// ("" when the shape is not what we expect — the row still renders, just without a repo).
func repoFromGitHubAPIURL(apiURL string) string {
	const marker = "/repos/"
	i := strings.LastIndex(apiURL, marker)
	if i < 0 {
		return ""
	}
	rest := strings.Trim(apiURL[i+len(marker):], "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return rest
}
