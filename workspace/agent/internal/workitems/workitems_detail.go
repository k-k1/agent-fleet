package workitems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Pull request detail — "what does this PR look like right now", read when a member opens
// the rail row (docs/log/80 §80.24).
//
// The rail draws the CP cache: key/title/state/url/assignee/labels/repo/updated, refreshed at
// most every five minutes. For an issue that is enough to choose one. For a pull request it is
// not — whether it is a draft, whether it conflicts, who has approved it and whether CI is red
// are exactly what decides if it is worth opening, and all four change between two refreshes.
//
// Three things this deliberately does not do:
//   - It returns no description and no comments. The promise that the CP never holds a ticket
//     body (ADR 0061 decision 2) is kept by not fetching one: the field lists below are the
//     promise written into the request, as in the list adapter.
//   - Nothing is stored here (this feature keeps no state in the container). The CP writes the
//     fields its cached rows already hold (title, state, labels, CI, mergeability) into those rows
//     and forgets the rest (ADR 0061 decision 24 as amended for #5501).
//   - It never runs on its own. The list refresh is a background job on a timer; this runs only
//     when a human opened the panel, which is why it may spend three calls on one item.
const (
	// workItemDetailReviews caps the review page. A PR with more than this many reviews is one
	// whose approval count is not what anybody is still reading the panel for.
	workItemDetailReviews = 100
	// workItemDetailChecks caps the check runs folded into one state.
	workItemDetailChecks = 100
	// workItemDetailFiles caps the diffstat page Bitbucket is asked for (GitHub returns the
	// counts on the pull request object itself and needs no second call).
	workItemDetailFiles = 100
)

// workItemChecksOut folds a commit's checks into one line. The counts are kept because
// "failing" alone cannot say whether one job of forty is red or the whole run is.
type workItemChecksOut struct {
	// State is "success" / "failure" / "pending", or "" when the provider reported no checks
	// at all — which must not render as green.
	State   string `json:"state"`
	Total   int    `json:"total"`
	Failed  int    `json:"failed"`
	Pending int    `json:"pending"`
	// AwaitingApproval is how many of Pending are workflow runs held until a maintainer approves
	// them. Nothing runs those meanwhile, so the panel must not word them as running.
	AwaitingApproval int `json:"awaitingApproval,omitempty"`
}

// settle derives State from the counts. Any failure outranks anything still running: a red job
// stays red however the rest finish.
func (c *workItemChecksOut) settle() {
	c.State = cifold.Counts{Total: c.Total, Pending: c.Pending, Failed: c.Failed}.State()
}

// workItemReviewOut is one reviewer's standing on the PR. State is "approved",
// "changes_requested" or "pending" (asked, has not answered).
type workItemReviewOut struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// workItemDetailOut is the panel's payload. Everything here is non-secret metadata of the same
// kind the rail already shows — no body, no comment text, no token.
type workItemDetailOut struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	Kind     string `json:"kind"`
	// Type is the tracker's own issue type (Jira issuetype, GitHub issue type), "" when unknown
	// or for a pull request. The panel shows it in place of the generic "Issue".
	Type     string   `json:"type"`
	Title    string   `json:"title"`
	State    string   `json:"state"`
	URL      string   `json:"url"`
	Author   string   `json:"author"`
	Assignee string   `json:"assignee"`
	Labels   []string `json:"labels"`
	// LabelColors is the same name → "rrggbb" map the list rows carry (see workItemOut).
	LabelColors map[string]string `json:"labelColors"`
	Repo        string            `json:"repo"`
	// UpdatedAt is UTC RFC3339, normalised per provider exactly as the list rows are: the panel
	// prints it next to the cached stamp, and two formats side by side read as two clocks.
	UpdatedAt string `json:"updatedAt"`
	Draft     bool   `json:"draft"`
	Merged    bool   `json:"merged"`
	// StateReason is an issue's close reason: "completed" / "not_planned" ("" while open, for a
	// pull request, or when the provider says nothing). It is what tells a finished issue from a
	// declined one, which "done" alone cannot.
	StateReason string `json:"stateReason"`
	// Assignees is every assignee of an issue (Assignee keeps the first for the shared rows).
	// Never nil: the Console iterates it.
	Assignees []string `json:"assignees"`
	// Mergeable is "clean" / "conflict" / "unknown". GitHub computes it asynchronously and
	// answers null while it is still thinking, and Bitbucket answers it only through the
	// mergeability-checks endpoint — a missing or unevaluated answer is "unknown", because
	// claiming "clean" from a missing field is how a member is sent to a conflicted branch.
	Mergeable  string `json:"mergeable"`
	BaseBranch string `json:"baseBranch"`
	HeadBranch string `json:"headBranch"`
	// HeadRef is set for a GitLab or Gitea / Forgejo request whose source branch is no branch of the
	// repository it was opened on (a fork's, a deleted one), and for a merged or closed one, whose
	// branch is usually deleted or used again: the ref that repository keeps the head commit under,
	// which is what a review checks out then.
	HeadRef      string              `json:"headRef,omitempty"`
	Additions    int                 `json:"additions"`
	Deletions    int                 `json:"deletions"`
	ChangedFiles int                 `json:"changedFiles"`
	Comments     int                 `json:"comments"`
	Reviews      []workItemReviewOut `json:"reviews"`
	Checks       workItemChecksOut   `json:"checks"`
	// HeadSHA is the commit the panel was drawn from; the merge request sends it back so that a
	// pull request that moved in the meantime is refused rather than merged unseen.
	HeadSHA string `json:"headSha"`
	// MergeableState is GitHub's mergeable_state or Bitbucket's verdict in the same vocabulary.
	// It folds in branch protection and required checks as well as Git conflicts.
	MergeableState string `json:"mergeableState"`
	// ChecksRead and MergeableRead say the head's CI and the mergeability were actually read: an
	// empty Checks or an "unknown" Mergeable is otherwise both a real answer (no CI, GitHub still
	// computing) and a read that failed. The CP writes those columns into its cache only when read
	// (#5501); the panel does not use them.
	ChecksRead    bool `json:"checksRead"`
	MergeableRead bool `json:"mergeableRead"`
	// ChecksPartial says a source of Checks was not read in full. ChecksRead cannot say it: a
	// partial read with a certain red counts as read. The panel needs it to not take a missing
	// source for workflows no longer awaiting approval (GitHub only).
	ChecksPartial bool `json:"checksPartial,omitempty"`
	// MergeBlockers holds actionable Bitbucket check details for the live panel.
	MergeBlockers []bitbucketMergeBlocker `json:"mergeBlockers,omitempty"`
	// MergeMethods is the subset of "merge" / "squash" / "rebase" the repository allows, in that
	// order. Never nil. Empty also means "could not be read", which the Console treats as no Merge.
	MergeMethods []string `json:"mergeMethods"`
	// DefaultMergeMethod is the first of MergeMethods ("" when there are none). GitHub exposes
	// no stored per-repository preference to read.
	DefaultMergeMethod string `json:"defaultMergeMethod"`
	// CanMerge is true only when the repository reports push access for the connection's user
	// AND the token is a classic one whose scopes include what a merge needs. A token that does
	// not report scopes is false unless it is a GitHub App user token that githubAppUserCanMerge
	// positively shows to hold Contents: write; a fine-grained token cannot be read back. GitLab and
	// Gitea / Forgejo answer both for the account and the token (workitems_forge_merge.go).
	CanMerge bool `json:"canMerge"`
	// CanComment is set for a GitLab or Gitea / Forgejo item only, when the connection's token was
	// read to hold the scope a comment needs (forgeReader.askScopes). The other providers' rows
	// answer that themselves (workItemOut.CanComment).
	CanComment bool `json:"canComment,omitempty"`
	// CloseSourceBranch is a Bitbucket pull request's own "close source branch" setting, the
	// default for the merge dialog's checkbox. False elsewhere.
	CloseSourceBranch bool `json:"closeSourceBranch"`
	// private is the repository's visibility, kept only to pick the scope a classic token needs.
	private bool
	// headCommitURL is the API link of a Bitbucket pull request's source commit, kept only to
	// resolve the abbreviated head the payload carries into a full commit id.
	headCommitURL string
	// gitlab is an open GitLab merge request as answered, kept only for forgeReader.gitlabMergeGate.
	gitlab *gitlabItem
}

// githubRepoMerge is what the Agent reads of a repository to decide whether Merge is offered. It
// is the same shape inside a pull request's base.repo and in a repository read.
type githubRepoMerge struct {
	Private          bool  `json:"private"`
	AllowMergeCommit *bool `json:"allow_merge_commit"`
	AllowSquashMerge *bool `json:"allow_squash_merge"`
	AllowRebaseMerge *bool `json:"allow_rebase_merge"`
	// A pointer: absent (an unauthenticated read, or a token that is not told) is "unknown",
	// which must not read as "no push access" or as "push access".
	Permissions *struct {
		Admin    bool `json:"admin"`
		Maintain bool `json:"maintain"`
		Push     bool `json:"push"`
	} `json:"permissions"`
}

// apply copies the merge gate onto a detail. A flag GitHub left out counts as not allowed:
// offering a method the repository never confirmed is how a press ends in a refusal.
func (r githubRepoMerge) apply(out *workItemDetailOut) {
	out.private = r.Private
	out.MergeMethods = []string{}
	for _, m := range []struct {
		name string
		ok   *bool
	}{{"merge", r.AllowMergeCommit}, {"squash", r.AllowSquashMerge}, {"rebase", r.AllowRebaseMerge}} {
		if m.ok != nil && *m.ok {
			out.MergeMethods = append(out.MergeMethods, m.name)
		}
	}
	out.DefaultMergeMethod = ""
	if len(out.MergeMethods) > 0 {
		out.DefaultMergeMethod = out.MergeMethods[0]
	}
	out.CanMerge = r.Permissions != nil && (r.Permissions.Push || r.Permissions.Maintain || r.Permissions.Admin)
}

// applyGitHubRepoMerge is githubRepoMerge.apply for a repository object read on its own.
func applyGitHubRepoMerge(out *workItemDetailOut, repoBody []byte) {
	var r githubRepoMerge
	if err := json.Unmarshal(repoBody, &r); err == nil {
		r.apply(out)
	}
}

// githubScopesCanMerge says whether the token is known to be able to write to the repository.
// Only a classic token answers that: it reports its scopes in X-OAuth-Scopes, and `repo` (or
// `public_repo` on a public repository) is what a merge needs. A fine-grained token or a GitHub
// App user token sends no such header and its granted permissions cannot be read back, while the
// merge endpoint needs Contents: write of it — and the repository's `permissions` describe the
// user, not the token. So no header is "unknown", and unknown is false: the button is withheld
// rather than drawn for a press that would end in a 403.
func githubScopesCanMerge(h http.Header, private bool) bool {
	vals, reported := h["X-Oauth-Scopes"]
	if !reported {
		return false
	}
	for _, v := range vals {
		for _, sc := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
			if sc == "repo" || (!private && sc == "public_repo") {
				return true
			}
		}
	}
	return false
}

// HandleWorkItemsDetail — POST /work-items/detail {provider, key}.
func HandleWorkItemsDetail(w http.ResponseWriter, r *http.Request) { serveWorkItemsDetail(w, r, nil) }

// PRRead is what a successful pull request detail read said, handed to the hook of
// WorkItemsDetailHandler. Provider is "github" or "bitbucket"; Repo and Number name the PR as the
// key did. State is the panel's vocabulary ("open", "in_progress" for a draft, "done", "other")
// and Merged tells a merged "done" from a closed one. Checks, ChecksRead, Mergeable and
// MergeableRead are the detail's own (see workItemDetailOut), so the hook can honour what was
// actually read.
type PRRead struct {
	Provider, Repo string
	Number         int
	// SentAt is when the first provider call of the read was sent: an answer says what the
	// provider knew when it was asked.
	SentAt        time.Time
	Title, State  string
	Draft, Merged bool
	HeadSHA       string
	Checks        string
	ChecksPending bool
	// ChecksHeld says every pending check is a workflow held for a maintainer's approval, so
	// nothing runs and a row must not word the wait as running.
	ChecksHeld                bool
	ChecksRead, MergeableRead bool
	Mergeable                 string
}

// WorkItemsDetailHandler is HandleWorkItemsDetail that also calls onPR after it read a GitHub or
// Bitbucket pull request, so the Agent's own PR caches and the watches on it learn what the
// member's panel just read (#5501, #5502). It runs on its own goroutine, off the response path.
// The call carries the read itself, not a refreshed answer: a hook folds it into what it holds.
func WorkItemsDetailHandler(onPR func(PRRead)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { serveWorkItemsDetail(w, r, onPR) }
}

func serveWorkItemsDetail(w http.ResponseWriter, r *http.Request, onPR func(PRRead)) {
	var in struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
		// Kind is what the caller believes the item is: "pr", or "" / "issue" for a reference
		// that is not in the inbox (`#N` names either). Only GitHub tells the two apart for us.
		Kind string `json:"kind"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "key is required")
		return
	}
	kind := strings.TrimSpace(in.Kind)
	switch kind {
	case "", "pr", "issue":
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "kind must be empty, pr or issue")
		return
	}
	// A forge reads its connection on its own (gitx.ForgeConnFor), and a store that cannot be read
	// is then a 502 like any other failed read, never "not connected".
	if p := strings.TrimSpace(in.Provider); session.IsForgeLinkProvider(p) {
		out, err := forgeReferenceDetail(r.Context(), p, key, kind)
		switch {
		case errors.Is(err, errForgeNotConnected):
			httpx.WriteErr(w, http.StatusBadRequest, "not_connected", err.Error())
		case err != nil:
			httpx.WriteErr(w, http.StatusBadGateway, "provider_error", err.Error())
		default:
			httpx.WriteJSON(w, http.StatusOK, out)
		}
		return
	}
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	var out *workItemDetailOut
	sent := time.Now()
	switch strings.TrimSpace(in.Provider) {
	case "", "github":
		errNotConnected := errors.New("GitHub is not connected")
		err = gitx.WithGitHubToken(s, errNotConnected, func(tok string) (e error) {
			if kind == "pr" {
				out, e = githubPullRequestDetail(tok, key)
			} else {
				out, e = githubReferenceDetail(tok, key)
			}
			return e
		})
		if errors.Is(err, errNotConnected) {
			httpx.WriteErr(w, http.StatusBadRequest, "not_connected", "GitHub is not connected")
			return
		}
	case "bitbucket":
		out, err = bitbucketPullRequestDetail(s, key)
	case "jira":
		// A Jira key has no pull request behind it; this is the single-issue read for a key
		// that is not in the inbox (a finished ticket a status table cites).
		if kind == "pr" {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "a Jira key is never a pull request")
			return
		}
		if !jirax.Connected(s.Jira) {
			httpx.WriteErr(w, http.StatusBadRequest, "not_connected", "Jira is not connected")
			return
		}
		out, err = jiraReferenceDetail(s.Jira, key)
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_provider",
			"details are available for GitHub, Bitbucket, Jira, GitLab and Gitea / Forgejo only")
		return
	}
	if err != nil {
		// 502: the provider refused or could not be reached. The panel keeps showing the cached
		// row and says the refresh failed, so this must stay distinguishable from af's own faults.
		httpx.WriteErr(w, http.StatusBadGateway, "provider_error", err.Error())
		return
	}
	if onPR != nil && out != nil && out.Kind == "pr" && (out.Provider == "github" || out.Provider == "bitbucket") {
		if repo, number, ok := parseGitHubIssueKey(key); ok {
			read := PRRead{Provider: out.Provider, Repo: repo, Number: number, SentAt: sent,
				Title: out.Title, State: out.State, Draft: out.Draft, Merged: out.Merged, HeadSHA: out.HeadSHA,
				Checks: out.Checks.State, ChecksPending: out.Checks.Pending > 0, ChecksHeld: out.Checks.AwaitingApproval > 0 && out.Checks.AwaitingApproval == out.Checks.Pending,
				ChecksRead: out.ChecksRead, MergeableRead: out.MergeableRead, Mergeable: out.Mergeable}
			// Off the response path: the hook takes cache and engine locks and a poke saves state,
			// and the CP reads this answer to its end before the panel gets it.
			go onPR(read)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// --- Jira ---------------------------------------------------------------------

// jiraKeyRe is the whole shape a key must have before it is put into a request path. Anything
// else — a slash, a dot, a query — would let the caller steer the request elsewhere on the site.
var jiraKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-[1-9][0-9]{0,9}$`)

// jiraReferenceError words a jirax.Get failure for the panel from its status code alone. The
// error's own text is never forwarded: a 400 carries Jira's errorMessages (worded for a JQL
// failure), and the OAuth renewal path (jirax.EnsureFresh) returns the refresh bridge's response
// body or an internal URL as a plain error.
func jiraReferenceError(err error, key string) error {
	je, ok := err.(*jirax.HTTPError)
	if !ok {
		return fmt.Errorf("could not reach Jira or renew its authorization (re-connect Jira if this persists)")
	}
	switch je.Code {
	case http.StatusNotFound, http.StatusGone:
		return fmt.Errorf("jira has no %s visible to this connection", key)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("jira rejected the credentials (re-connect Jira)")
	case http.StatusTooManyRequests:
		return fmt.Errorf("jira rate limit reached")
	}
	return fmt.Errorf("jira answered %d for %s", je.Code, key)
}

// jiraReferenceDetail reads one Jira issue. The `fields=` list is the no-body promise written
// into the request: no description, no comments.
func jiraReferenceDetail(c *secrets.JiraCreds, key string) (*workItemDetailOut, error) {
	if !jiraKeyRe.MatchString(key) {
		return nil, fmt.Errorf("cannot read %q (expected a Jira key such as PROJ-123)", key)
	}
	body, err := jirax.Get(c, jirax.APIBase(c)+"/rest/api/3/issue/"+key+"?fields=summary,status,assignee,labels,issuetype,updated")
	if err != nil {
		return nil, jiraReferenceError(err, key)
	}
	// The search parser's issue shape is the same; wrap the one issue as a page of one.
	rows, err := parseJiraSearchIssues([]byte(`{"issues":[`+string(body)+`]}`), c.Site, "")
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("jira answered without an issue for %s", key)
	}
	r := rows[0]
	out := &workItemDetailOut{
		Provider: "jira", Key: r.Key, Kind: "issue", Type: r.Type, Title: r.Title, State: r.State, URL: r.URL,
		Assignee: r.Assignee, Labels: r.Labels, LabelColors: map[string]string{},
		UpdatedAt: r.UpdatedAt, Mergeable: "unknown", Assignees: []string{}, Reviews: []workItemReviewOut{},
		MergeMethods: []string{},
	}
	if r.Assignee != "" {
		out.Assignees = append(out.Assignees, r.Assignee)
	}
	return out, nil
}

// --- GitHub -------------------------------------------------------------------

// githubAPIBase is a variable only so a test can point the detail reads at a local server.
var githubAPIBase = "https://api.github.com"

// githubReferenceDetail reads a GitHub reference whose kind is unknown (a `#N` clicked in the
// mirror that is not in the inbox). /issues/{n} answers for both kinds; when it carries
// `pull_request` the existing pull request read takes over, otherwise the issue row is the
// answer. Like the PR read it fetches no body — the issue object's `body` is never decoded.
func githubReferenceDetail(token, key string) (*workItemDetailOut, error) {
	repo, number, ok := parseGitHubIssueKey(key)
	if !ok {
		return nil, fmt.Errorf("cannot read %q (expected owner/name#number)", key)
	}
	body, err := githubGetJSON(token, fmt.Sprintf("%s/repos/%s/issues/%d", githubAPIBase, gitx.EscapeRepoPath(repo), number), key)
	if err != nil {
		return nil, err
	}
	out, isPR, err := parseGitHubIssue(body, key)
	if err != nil {
		return nil, err
	}
	if isPR {
		return githubPullRequestDetail(token, key)
	}
	return out, nil
}

// parseGitHubIssue maps an issue object. isPR is true when GitHub says the number is a pull
// request, in which case the caller discards the row and reads the pull request instead.
func parseGitHubIssue(body []byte, key string) (out *workItemDetailOut, isPR bool, err error) {
	var is struct {
		Title       string          `json:"title"`
		State       string          `json:"state"`
		StateReason string          `json:"state_reason"`
		Status      json.RawMessage `json:"status"`
		HTMLURL     string          `json:"html_url"`
		UpdatedAt   string          `json:"updated_at"`
		Comments    int             `json:"comments"`
		PullRequest json.RawMessage `json:"pull_request"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
		Labels []gitHubLabel `json:"labels"`
		// Null unless the organisation has issue types set up.
		Type *struct {
			Name string `json:"name"`
		} `json:"type"`
	}
	if err := json.Unmarshal(body, &is); err != nil {
		return nil, false, err
	}
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return nil, true, nil
	}
	repo, _, _ := parseGitHubIssueKey(key)
	out = &workItemDetailOut{
		Provider: "github", Key: key, Kind: "issue", Title: is.Title,
		State: normalizeGitHubIssueState(is.State, is.Status), StateReason: is.StateReason, URL: is.HTMLURL,
		Author: is.User.Login, Repo: repo, UpdatedAt: is.UpdatedAt, Comments: is.Comments,
		Mergeable: "unknown", Labels: []string{}, LabelColors: gitHubLabelColors(is.Labels),
		Assignees: []string{}, Reviews: []workItemReviewOut{}, MergeMethods: []string{},
	}
	if is.Type != nil {
		out.Type = is.Type.Name
	}
	for _, a := range is.Assignees {
		out.Assignees = append(out.Assignees, a.Login)
	}
	if len(out.Assignees) > 0 {
		out.Assignee = out.Assignees[0]
	}
	for _, l := range is.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	return out, false, nil
}

// githubPullRequestDetail reads one PR: the pull request itself, its reviews, and the check
// runs of its head commit.
//
// Three calls, and the last two are best effort (the CI line adds up to four more on an open
// pull request, see githubFoldExtraChecks). A token without the checks permission, or a
// head commit no check ever ran against, must still leave the panel with the PR — the review
// and CI lines then simply do not appear, which is what "" on those fields means.
func githubPullRequestDetail(token, key string) (*workItemDetailOut, error) {
	repo, number, ok := parseGitHubIssueKey(key)
	if !ok {
		return nil, fmt.Errorf("cannot read %q (expected owner/name#number)", key)
	}
	base := githubAPIBase + "/repos/" + gitx.EscapeRepoPath(repo)
	body, hdr, err := githubGetJSONHeader(token, fmt.Sprintf("%s/pulls/%d", base, number), key)
	if err != nil {
		return nil, err
	}
	out, head, err := parseGitHubPullRequest(body, key)
	if err != nil {
		return nil, err
	}
	// The pull request's embedded repository normally carries the merge settings and the user's
	// permissions. When it lacks either (or the user has no push access, which is also what a
	// missing block looks like), one more best-effort read of the repository settles it; a
	// failure leaves the panel without a Merge button, never without the pull request.
	// A draft ("in_progress") is read like an open one: without the merge settings the Console
	// cannot show the button disabled with the reason.
	readMergeGate := func() {
		unfinished := out.State == "open" || out.State == "in_progress"
		if unfinished && (len(out.MergeMethods) == 0 || !out.CanMerge) {
			if rb, err := githubGetJSON(token, base, key); err == nil {
				applyGitHubRepoMerge(out, rb)
			}
		}
		if strings.HasPrefix(token, "ghu_") {
			// A GitHub App user token is chosen by its prefix, not by whether a scopes header is
			// present or empty: it has a positive pre-check (workitems_appperm.go). Unfinished
			// pull requests only, so a closed one costs no extra requests.
			out.CanMerge = out.CanMerge && unfinished && githubAppUserCanMerge(token, repo)
		} else {
			out.CanMerge = out.CanMerge && githubScopesCanMerge(hdr, out.private)
		}
	}
	// Near the rate limit the calls made last are the ones refused. An open pull request spends
	// them on the button first; a draft's button is disabled anyway, so there the reviews and CI
	// come first.
	draft := out.State == "in_progress"
	if !draft {
		readMergeGate()
	}
	if rv, err := githubGetJSON(token, fmt.Sprintf("%s/pulls/%d/reviews?per_page=%d", base, number, workItemDetailReviews), key); err == nil {
		out.Reviews = mergeGitHubReviews(parseGitHubReviews(rv), out.Reviews)
	}
	if head != "" {
		if cr, err := githubGetJSON(token, fmt.Sprintf("%s/commits/%s/check-runs?per_page=%d", base, url.PathEscape(head), workItemDetailChecks), key); err == nil {
			out.Checks = parseGitHubCheckRuns(cr)
			// Only on top of a readable check-run list: when that read failed the line stays empty
			// as before, rather than a status alone speaking for the whole commit.
			githubFoldExtraChecks(token, base, key, head, out, cr)
		}
	}
	if draft {
		readMergeGate()
	}
	return out, nil
}

func githubGetJSON(token, u, key string) ([]byte, error) {
	body, _, err := githubGetJSONHeader(token, u, key)
	return body, err
}

// githubGetJSONHeader is githubGetJSON that also returns the response headers (the pull request
// read needs X-OAuth-Scopes).
func githubGetJSONHeader(token, u, key string) ([]byte, http.Header, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, nil, err
	}
	gitx.GithubHeaders(req, token)
	resp, err := workItemHTTPClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			if strings.Contains(strings.ToLower(string(body)), "rate limit") {
				return nil, nil, fmt.Errorf("github rate limit reached")
			}
			if resp.StatusCode == http.StatusUnauthorized {
				return nil, nil, gitx.NewGitHubUnauthorized(fmt.Sprintf("github refused this read (%d)", resp.StatusCode))
			}
			return nil, nil, fmt.Errorf("github refused this read (%d)", resp.StatusCode)
		case http.StatusNotFound:
			// Also what a private repository the token cannot see answers, so do not say "deleted".
			return nil, nil, fmt.Errorf("github has no %s visible to this connection", key)
		}
		return nil, nil, fmt.Errorf("github answered %d", resp.StatusCode)
	}
	return body, resp.Header, nil
}

// parseGitHubPullRequest maps the pull request object. Returns the head SHA as well, which is
// the coordinate the check runs hang off.
func parseGitHubPullRequest(body []byte, key string) (*workItemDetailOut, string, error) {
	var pr struct {
		Number    int    `json:"number"`
		Title     string `json:"title"`
		State     string `json:"state"`
		HTMLURL   string `json:"html_url"`
		UpdatedAt string `json:"updated_at"`
		Draft     bool   `json:"draft"`
		Merged    bool   `json:"merged"`
		// null while GitHub is still computing it — see workItemDetailOut.Mergeable. Kept raw: an
		// absent key (a truncated or foreign body) is not that answer.
		Mergeable      json.RawMessage `json:"mergeable"`
		Additions      int             `json:"additions"`
		Deletions      int             `json:"deletions"`
		ChangedFiles   int             `json:"changed_files"`
		Comments       int             `json:"comments"`
		ReviewComments int             `json:"review_comments"`
		User           struct {
			Login string `json:"login"`
		} `json:"user"`
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
		RequestedReviewers []struct {
			Login string `json:"login"`
		} `json:"requested_reviewers"`
		Labels []gitHubLabel `json:"labels"`
		// "clean" / "blocked" / "behind" / "dirty" / "unstable" / "has_hooks" / "draft" /
		// "unknown"; absent while GitHub is still computing.
		MergeableState string `json:"mergeable_state"`
		Base           struct {
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
				githubRepoMerge
			} `json:"repo"`
		} `json:"base"`
		Head struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, "", err
	}
	// null is GitHub's own "still computing" and a real answer ("unknown"); a missing key or a value
	// that is neither null nor a boolean is no answer, and MergeableRead stays false.
	var mergeable *bool
	mergeableRead := false
	if len(pr.Mergeable) > 0 {
		if string(pr.Mergeable) == "null" {
			mergeableRead = true
		} else {
			var b bool
			if json.Unmarshal(pr.Mergeable, &b) == nil {
				mergeable, mergeableRead = &b, true
			}
		}
	}
	out := &workItemDetailOut{
		Provider: "github", Key: key, Kind: "pr", Title: pr.Title,
		State: normalizeGitHubState(pr.State, pr.Draft), URL: pr.HTMLURL,
		Author: pr.User.Login, Repo: pr.Base.Repo.FullName, UpdatedAt: pr.UpdatedAt,
		Draft: pr.Draft, Merged: pr.Merged, Mergeable: githubMergeable(mergeable),
		BaseBranch: pr.Base.Ref, HeadBranch: pr.Head.Ref,
		Additions: pr.Additions, Deletions: pr.Deletions, ChangedFiles: pr.ChangedFiles,
		// Both counts, because a PR discussed entirely in line comments otherwise reads as
		// untouched.
		Comments: pr.Comments + pr.ReviewComments,
		// Empty slices, never nil: a nil slice marshals to JSON null and the Console iterates
		// these (the null-labels white screen, docs/log/80 §80.17.5).
		Labels: []string{}, LabelColors: gitHubLabelColors(pr.Labels), Reviews: []workItemReviewOut{},
		Assignees: []string{}, MergeMethods: []string{},
		HeadSHA: pr.Head.SHA, MergeableState: strings.ToLower(strings.TrimSpace(pr.MergeableState)),
		MergeableRead: mergeableRead,
	}
	pr.Base.Repo.githubRepoMerge.apply(out)
	for _, a := range pr.Assignees {
		out.Assignees = append(out.Assignees, a.Login)
	}
	if len(pr.Assignees) > 0 {
		out.Assignee = pr.Assignees[0].Login
	}
	for _, l := range pr.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	// Whoever was asked and has not answered. They are listed with the reviews rather than
	// separately: "who is this waiting on" is one question.
	for _, r := range pr.RequestedReviewers {
		out.Reviews = append(out.Reviews, workItemReviewOut{Name: r.Login, State: "pending"})
	}
	return out, pr.Head.SHA, nil
}

// githubMergeable turns GitHub's tri-state into ours. null means "still computing", which is
// not the same as mergeable and must not be shown as one.
func githubMergeable(v *bool) string {
	if v == nil {
		return "unknown"
	}
	if *v {
		return "clean"
	}
	return "conflict"
}

// parseGitHubReviews folds a review list into one standing per reviewer.
//
// A reviewer can review many times, so only their LAST decision counts — the endpoint returns
// them oldest first, which is what makes "keep overwriting" correct. COMMENTED and PENDING
// reviews are not decisions and are skipped; DISMISSED removes an earlier approval, so it
// drops the reviewer from the list rather than adding a state of its own.
func parseGitHubReviews(body []byte) []workItemReviewOut {
	var rows []struct {
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil
	}
	order := []string{}
	byUser := map[string]string{}
	for _, r := range rows {
		name := r.User.Login
		if name == "" {
			continue
		}
		var state string
		switch strings.ToUpper(strings.TrimSpace(r.State)) {
		case "APPROVED":
			state = "approved"
		case "CHANGES_REQUESTED":
			state = "changes_requested"
		case "DISMISSED":
			state = ""
		default:
			continue // COMMENTED / PENDING: not a decision
		}
		if _, seen := byUser[name]; !seen {
			order = append(order, name)
		}
		byUser[name] = state
	}
	out := []workItemReviewOut{}
	for _, name := range order {
		if s := byUser[name]; s != "" {
			out = append(out, workItemReviewOut{Name: name, State: s})
		}
	}
	return out
}

// mergeGitHubReviews puts the decisions first and the still-pending reviewers after them,
// with one line per person.
//
// A name can be in both lists: GitHub drops a reviewer from requested_reviewers when they
// submit, but a re-request puts them back while their old review is still in the history.
// Pending wins there — the PR is waiting on them again, which is the whole question this
// line answers.
func mergeGitHubReviews(decided, pending []workItemReviewOut) []workItemReviewOut {
	stillAsked := map[string]bool{}
	for _, p := range pending {
		stillAsked[p.Name] = true
	}
	out := []workItemReviewOut{}
	for _, d := range decided {
		if !stillAsked[d.Name] {
			out = append(out, d)
		}
	}
	return append(out, pending...)
}

// parseGitHubCheckRuns folds every check run of the head commit into one state.
//
// Precedence is failure > pending > success, because the panel's single line has to answer
// "can I merge this": one red job among forty green ones is a red PR. neutral and skipped
// count as neither — they are jobs that decided not to have an opinion.
func parseGitHubCheckRuns(body []byte) workItemChecksOut {
	var cr struct {
		CheckRuns *[]struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	// A body without the array (`{}`, `null`) is not a check-run list, so it counts nothing.
	if err := json.Unmarshal(body, &cr); err != nil || cr.CheckRuns == nil {
		return workItemChecksOut{}
	}
	runs := make([]cifold.Run, 0, len(*cr.CheckRuns))
	for _, run := range *cr.CheckRuns {
		if !ciRunWhole(run.Status, run.Conclusion) {
			continue
		}
		runs = append(runs, cifold.Run{Status: run.Status, Conclusion: run.Conclusion})
	}
	return workItemChecksFrom(cifold.Fold(runs, nil))
}

// workItemChecksFrom settles shared counts into the panel's payload.
func workItemChecksFrom(c cifold.Counts) workItemChecksOut {
	return workItemChecksOut{State: c.State(), Total: c.Total, Failed: c.Failed, Pending: c.Pending}
}

// --- Bitbucket ----------------------------------------------------------------

// bitbucketPullRequestDetail reads one PR, its build statuses and its diffstat.
//
// The 401-refresh-and-retry is the same as the list path: an access token lives about two
// hours, so a panel opened in the afternoon routinely meets an expired one and must not tell
// the member to re-connect (docs/log/80 §80.19).
func bitbucketPullRequestDetail(s *secrets.Data, key string) (*workItemDetailOut, error) {
	repo, number, ok := parseGitHubIssueKey(key)
	if !ok {
		// Same "<workspace>/<repo>#<id>" shape as the GitHub key — both adapters build it in
		// parseBitbucketPullRequests / parseGitHubSearchItems.
		return nil, fmt.Errorf("cannot read %q (expected workspace/repo#number)", key)
	}
	auth, err := gitx.BitbucketAuthHeader(s)
	if err != nil {
		return nil, err
	}
	out, err := bitbucketFetchPRDetail(auth, repo, number, key)
	err = gitx.RefreshBitbucketAndRetry(s, err, func(a string) error {
		var e error
		out, e = bitbucketFetchPRDetail(a, repo, number, key)
		return e
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func bitbucketFetchPRDetail(auth, repo string, number int, key string) (*workItemDetailOut, error) {
	ws, name, _ := strings.Cut(repo, "/")
	prBase := fmt.Sprintf("%s/2.0/repositories/%s/%s/pullrequests/%d",
		BitbucketAPIBase, url.PathEscape(ws), url.PathEscape(name), number)
	// fields= keeps `description` out of the response, the same promise the list adapter makes.
	params := url.Values{"fields": {"id,title,state,draft,updated_on,comment_count,task_count," +
		"links.html.href,author.display_name,author.nickname," +
		"close_source_branch,source.branch.name,source.commit.hash,source.commit.links.self.href,destination.branch.name," +
		"destination.branch.merge_strategies,destination.branch.default_merge_strategy," +
		"destination.repository.full_name," +
		"participants.role,participants.approved,participants.state," +
		"participants.user.display_name,participants.user.nickname"}}
	body, status, hdr, err := gitx.BitbucketGetStatusHeader(workItemHTTPClient, auth, prBase+"?"+params.Encode())
	if err != nil {
		return nil, fmt.Errorf("could not reach %s", BitbucketAPIBase)
	}
	if status != http.StatusOK {
		return nil, bitbucketDetailError(status, body, key)
	}
	out, err := parseBitbucketPullRequest(body, key)
	if err != nil {
		return nil, err
	}
	// Best effort from here: a PR with no build status, or a connection that may not read them,
	// still leaves a usable panel. Only the first call decides whether this succeeded.
	if b, st, err := gitx.BitbucketGetStatus(workItemHTTPClient, auth,
		prBase+"/statuses?pagelen=50&fields=values.state,next"); err == nil && st == http.StatusOK {
		// Read in full only when every page is there and well formed: a first page of green with
		// more behind it, or a 200 that is not a status list, is not an answer about this head.
		out.Checks, out.ChecksRead = bitbucketReadStatuses(auth, b)
	}
	if b, st, err := gitx.BitbucketGetStatus(workItemHTTPClient, auth,
		fmt.Sprintf("%s/diffstat?pagelen=%d&fields=size,values.lines_added,values.lines_removed", prBase, workItemDetailFiles)); err == nil && st == http.StatusOK {
		out.ChangedFiles, out.Additions, out.Deletions = parseBitbucketDiffstat(b)
	}
	// Only an unfinished PR (a draft included) has anything left to merge.
	if out.State == "open" || out.State == "in_progress" {
		// The payload's head is 12 characters, which two commits can share, so the merge guard
		// needs the full id. HeadSHA is "" when it cannot be resolved, and the Console draws no
		// Merge button without one.
		if full, err := bitbucketResolveHead(auth, out.headCommitURL, out.HeadSHA); err == nil {
			out.HeadSHA = full
		} else {
			out.HeadSHA = ""
		}
		if b, st, err := gitx.BitbucketGetStatus(workItemHTTPClient, auth,
			prBase+"/mergeability/checks?fields=values.type,values.status,values.reason,values.blocking,values.check.kind,values.check.name,values.message"); err == nil && st == http.StatusOK {
			v := parseBitbucketMergeChecks(b)
			out.Mergeable, out.MergeableState = v.mergeable, v.state
			// A 200 that is not a list of checks parses to "unknown", which is no answer.
			out.MergeableRead = bitbucketValidMergeChecks(b)
			out.MergeBlockers = v.blockers
			// The Merge button needs a positive answer on both: the connection's write scope and
			// the checks' own word that this user may merge. Either unknown withholds it.
			out.CanMerge = v.permitted &&
				gitx.BitbucketScopesCanMerge(gitx.BitbucketGrantedScopes(auth, hdr.Get("X-OAuth-Scopes")))
		}
	}
	return out, nil
}

// bitbucketMergeVerdict is what the mergeability checks say, in the panel's vocabulary.
type bitbucketMergeVerdict struct {
	mergeable string // "clean" / "conflict" / "unknown" (conflicts only, like GitHub's)
	state     string // GitHub-style: "clean" / "dirty" / "blocked" / "unknown"
	permitted bool   // current_user_permission_check PASSED
	blockers  []bitbucketMergeBlocker
}

type bitbucketMergeBlocker struct {
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Message string `json:"message,omitempty"`
}

// parseBitbucketMergeability returns only the conflict verdict; see parseBitbucketMergeChecks.
func parseBitbucketMergeability(body []byte) string { return parseBitbucketMergeChecks(body).mergeable }

// parseBitbucketMergeChecks reads the mergeability checks. `mergeable` is about Git conflicts
// only, like GitHub's: a branch restriction that blocks the merge does not make the branch
// conflicted. Anything but a definite answer is "unknown" — Bitbucket omits reason when status
// is UNKNOWN (e.g. a timeout) and says that is not "conflict-free". `state` additionally folds
// in every check's `blocking` flag, which is what decides whether the Merge button is enabled.
func parseBitbucketMergeChecks(body []byte) bitbucketMergeVerdict {
	v := bitbucketMergeVerdict{mergeable: "unknown", state: "unknown"}
	var r struct {
		Values []struct {
			Type     string `json:"type"`
			Status   string `json:"status"`
			Reason   string `json:"reason"`
			Blocking bool   `json:"blocking"`
			// Optional display fields can have the wrong shape without invalidating the verdict.
			Check   json.RawMessage `json:"check"`
			Message json.RawMessage `json:"message"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return v
	}
	blocked := false
	for _, c := range r.Values {
		if c.Blocking {
			blocked = true
			if strings.EqualFold(c.Status, "FAILED") || strings.EqualFold(c.Status, "PENDING") {
				if blocker, ok := bitbucketBlockerDetail(c.Type, c.Check, c.Message); ok {
					v.blockers = append(v.blockers, blocker)
				}
			}
		}
		switch c.Type {
		case "current_user_permission_check":
			v.permitted = strings.EqualFold(c.Status, "PASSED")
			if c.Blocking && strings.EqualFold(c.Status, "FAILED") {
				v.blockers = append(v.blockers, bitbucketMergeBlocker{Kind: "permission"})
			}
		case "git_mergeability_check":
			switch {
			case strings.EqualFold(c.Status, "PASSED") && strings.EqualFold(c.Reason, "clean"):
				v.mergeable = "clean"
			case strings.EqualFold(c.Status, "FAILED") && strings.EqualFold(c.Reason, "conflicts"):
				v.mergeable = "conflict"
			}
		}
	}
	switch {
	case v.mergeable == "conflict":
		v.state = "dirty"
	case blocked:
		v.state = "blocked"
	case v.mergeable == "clean":
		v.state = "clean"
	}
	return v
}

func bitbucketBlockerDetail(checkType string, check, message json.RawMessage) (bitbucketMergeBlocker, bool) {
	switch checkType {
	case "standard_merge_check":
		var definition struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(check, &definition) == nil {
			switch definition.Kind {
			case "maximum_commits_behind", "minimum_approvals", "minimum_successful_builds", "resolved_tasks":
				return bitbucketMergeBlocker{Kind: definition.Kind}, true
			}
		}
	case "custom_pre_merge_check", "custom_on_merge_check":
		var definition struct {
			Name string `json:"name"`
		}
		var text string
		// The name and explanation are independent. Either can identify a useful blocker.
		_ = json.Unmarshal(check, &definition)
		_ = json.Unmarshal(message, &text)
		name, text := workItemProviderText(definition.Name), workItemProviderText(text)
		if name != "" || text != "" {
			return bitbucketMergeBlocker{Kind: "custom", Name: name, Message: text}, true
		}
	}
	return bitbucketMergeBlocker{}, false
}

// bitbucketDetailError mirrors the list path's wording. 403 names the missing permission
// rather than saying "re-connect", which would send the member round a loop that cannot fix it.
func bitbucketDetailError(status int, body []byte, key string) error {
	switch status {
	case http.StatusUnauthorized:
		return gitx.ErrBitbucketUnauthorized
	case http.StatusForbidden:
		return fmt.Errorf("bitbucket refused this read — the connection is missing the pull request permission " +
			"(`pullrequest` on the OAuth consumer, `read:pullrequest:bitbucket` on an API token)")
	case http.StatusNotFound:
		return fmt.Errorf("bitbucket has no %s visible to this connection", key)
	}
	return fmt.Errorf("bitbucket answered %d: %s", status, gitx.BitbucketErrText(body))
}

func parseBitbucketPullRequest(body []byte, key string) (*workItemDetailOut, error) {
	var pr struct {
		ID           int    `json:"id"`
		Title        string `json:"title"`
		State        string `json:"state"`
		Draft        bool   `json:"draft"`
		UpdatedOn    string `json:"updated_on"`
		CommentCount int    `json:"comment_count"`
		Author       struct {
			DisplayName string `json:"display_name"`
			Nickname    string `json:"nickname"`
		} `json:"author"`
		CloseSourceBranch bool `json:"close_source_branch"`
		Source            struct {
			Branch struct {
				Name string `json:"name"`
			} `json:"branch"`
			Commit struct {
				Hash  string `json:"hash"`
				Links struct {
					Self struct {
						Href string `json:"href"`
					} `json:"self"`
				} `json:"links"`
			} `json:"commit"`
		} `json:"source"`
		Destination struct {
			Branch struct {
				Name                 string   `json:"name"`
				MergeStrategies      []string `json:"merge_strategies"`
				DefaultMergeStrategy string   `json:"default_merge_strategy"`
			} `json:"branch"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		} `json:"destination"`
		Links struct {
			HTML struct {
				Href string `json:"href"`
			} `json:"html"`
		} `json:"links"`
		Participants []struct {
			Role     string `json:"role"`
			Approved bool   `json:"approved"`
			State    string `json:"state"`
			User     struct {
				DisplayName string `json:"display_name"`
				Nickname    string `json:"nickname"`
			} `json:"user"`
		} `json:"participants"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, err
	}
	out := &workItemDetailOut{
		Provider: "bitbucket", Key: key, Kind: "pr", Title: pr.Title,
		State: normalizeBitbucketPRState(pr.State, pr.Draft), URL: pr.Links.HTML.Href,
		Author:    firstNonEmpty(pr.Author.DisplayName, pr.Author.Nickname),
		Repo:      strings.TrimSpace(pr.Destination.Repository.FullName),
		UpdatedAt: bitbucketTimeToRFC3339(pr.UpdatedOn),
		Draft:     pr.Draft,
		Merged:    strings.EqualFold(pr.State, "MERGED"),
		// Filled from the mergeability-checks endpoint by bitbucketFetchPRDetail.
		Mergeable:         "unknown",
		BaseBranch:        pr.Destination.Branch.Name,
		HeadBranch:        pr.Source.Branch.Name,
		Comments:          pr.CommentCount,
		Assignees:         []string{},
		Labels:            []string{},
		LabelColors:       map[string]string{},
		Reviews:           []workItemReviewOut{},
		MergeMethods:      []string{},
		HeadSHA:           strings.TrimSpace(pr.Source.Commit.Hash),
		headCommitURL:     pr.Source.Commit.Links.Self.Href,
		CloseSourceBranch: pr.CloseSourceBranch,
	}
	for _, m := range pr.Destination.Branch.MergeStrategies {
		if workItemBitbucketStrategies[m] {
			out.MergeMethods = append(out.MergeMethods, m)
		}
	}
	if len(out.MergeMethods) > 0 {
		out.DefaultMergeMethod = out.MergeMethods[0]
		for _, m := range out.MergeMethods {
			if m == pr.Destination.Branch.DefaultMergeStrategy {
				out.DefaultMergeMethod = m
			}
		}
	}
	// Only reviewers. A Bitbucket participant list also holds everyone who commented, and
	// "6 reviewers" that is really 4 bystanders is worse than no line at all.
	for _, p := range pr.Participants {
		if !strings.EqualFold(p.Role, "REVIEWER") {
			continue
		}
		state := "pending"
		switch {
		case p.Approved || strings.EqualFold(p.State, "approved"):
			state = "approved"
		case strings.EqualFold(p.State, "changes_requested"):
			state = "changes_requested"
		}
		out.Reviews = append(out.Reviews, workItemReviewOut{
			Name:  firstNonEmpty(p.User.DisplayName, p.User.Nickname),
			State: state,
		})
	}
	return out, nil
}

// parseBitbucketStatuses folds the build statuses. Same precedence as the GitHub side, and
// the same rule that no status at all is not "green" (docs/log/80 §80.24).
func parseBitbucketStatuses(body []byte) workItemChecksOut {
	var st struct {
		Values []struct {
			State string `json:"state"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return workItemChecksOut{}
	}
	out := workItemChecksOut{}
	for _, v := range st.Values {
		out.Total++
		switch strings.ToUpper(strings.TrimSpace(v.State)) {
		case "FAILED", "ERROR":
			out.Failed++
		case "INPROGRESS":
			out.Pending++
		case "STOPPED":
			// A cancelled build is not a pass. It is counted as failing so that the panel never
			// claims green for a run nobody finished.
			out.Failed++
		}
	}
	out.settle()
	return out
}

// bitbucketExtraPagesBudget bounds the pages after the first together. They are read one after
// another with no retry, so a slow Bitbucket costs the panel this much at most. What was read by
// then is returned, and the diffstat, head and mergeability reads that follow go on. A var for the
// tests.
var bitbucketExtraPagesBudget = 8 * time.Second

// bitbucketGetBounded is one GET under ctx with no retry (gitx.BitbucketGetStatus retries three
// times, each up to the client timeout, which a few pages could stretch past the Control Plane's
// two minutes). ok only for a complete 200.
func bitbucketGetBounded(ctx context.Context, auth, u string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	resp, err := workItemHTTPClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return nil, false
	}
	return body, true
}

// bitbucketDetailStatusPages bounds how many pages of build statuses the panel reads (50 each).
const bitbucketDetailStatusPages = 4

// bitbucketReadStatuses folds the build statuses of a pull request from their first page, following
// `next`. read says the answer may overwrite the row's stored CI: every page was read, well formed,
// and the last one has no `next`. A page that fails, is malformed (no `values` array, an unknown
// state), leaves the page budget or points off Bitbucket's API host (the next link would carry the
// Authorization header there) ends the read with what was counted. Such a partial answer is still
// returned for the panel, and it counts as read only when it already holds a failure: a red on one
// page is a red whatever the others say, with counts that are a lower bound.
func bitbucketReadStatuses(auth string, first []byte) (out workItemChecksOut, read bool) {
	body := first
	ctx, cancel := context.WithTimeout(context.Background(), bitbucketExtraPagesBudget)
	defer cancel()
	for page := 1; ; page++ {
		c, next, whole := bitbucketStatusPage(body)
		out.Total += c.Total
		out.Failed += c.Failed
		out.Pending += c.Pending
		if !whole {
			break
		}
		if next == "" {
			out.settle()
			return out, true
		}
		if page >= bitbucketDetailStatusPages || !strings.HasPrefix(next, BitbucketAPIBase+"/") {
			break
		}
		b, ok := bitbucketGetBounded(ctx, auth, next)
		if !ok {
			break
		}
		body = b
	}
	out.settle()
	return out, out.Failed > 0
}

// bitbucketStatusPage folds one page of build statuses. whole is false for a body that is not a
// statuses page (no `values` array) or that holds an entry the fold cannot trust (no state, or one
// Bitbucket does not document, which the counting parser would add to the total and let read as
// green). c counts the entries that are valid either way, so a red next to an unknown entry is not
// lost.
func bitbucketStatusPage(body []byte) (c workItemChecksOut, next string, whole bool) {
	var p struct {
		Values *[]struct {
			State *string `json:"state"`
		} `json:"values"`
		Next string `json:"next"`
	}
	if json.Unmarshal(body, &p) != nil || p.Values == nil {
		return workItemChecksOut{}, "", false
	}
	whole = true
	for _, v := range *p.Values {
		if v.State == nil {
			whole = false
			continue
		}
		st := strings.ToUpper(strings.TrimSpace(*v.State))
		if !bitbucketStatusStates[st] {
			whole = false
			continue
		}
		c.Total++
		switch st {
		case "FAILED", "STOPPED":
			c.Failed++
		case "INPROGRESS":
			c.Pending++
		}
	}
	return c, p.Next, whole
}

// parseBitbucketDiffstat sums the per-file line counts. `size` is the file count for the whole
// diff, so it is preferred over len(values) — which is only the first page.
func parseBitbucketDiffstat(body []byte) (files, added, removed int) {
	var ds struct {
		Size   int `json:"size"`
		Values []struct {
			LinesAdded   int `json:"lines_added"`
			LinesRemoved int `json:"lines_removed"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &ds); err != nil {
		return 0, 0, 0
	}
	for _, v := range ds.Values {
		added += v.LinesAdded
		removed += v.LinesRemoved
	}
	files = ds.Size
	if files == 0 {
		files = len(ds.Values)
	}
	return files, added, removed
}
