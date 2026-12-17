package workitems

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// One GitLab or Gitea / Forgejo item, read for the panel a session row's link opens (#6296): the
// same no-body field set as this file's siblings. The two writes are in workitems_forge_comment.go (the
// report-back comment) and workitems_forge_merge.go, the saved queries in workitems_forge_list.go.
// Every URL, the page included, is built from the connection's base URL: neither the key nor the
// forge's answer names the server a request goes to.

// forgeConnFor is replaced in tests: gitx.ForgeConnFor reads the connection store.
var forgeConnFor = gitx.ForgeConnFor

// errForgeNotConnected is the detail's "connect it first" answer, told apart from a provider error.
var errForgeNotConnected = errors.New("not connected")

// errForgeRedirect stops a redirect the credential must not follow (forgeInAPI).
var errForgeRedirect = errors.New("redirect outside the API")

// errForgeListRedirect stops any redirect of a list call (forgeReader.noRedirect).
var errForgeListRedirect = errors.New("redirected list")

// errForgeNotFound marks a 404 / 410, which a Gitea pull request read answers for an issue number.
var errForgeNotFound = errors.New("not found")

// forgeMaxBody bounds one answer. An issue's description is in it, and GitLab allows a million
// characters of it: as JSON escapes that is up to 6 MiB, which a 1 MiB cut would turn into an
// unreadable answer, title and state included.
const forgeMaxBody = 16 << 20

// forgeReferenceDetail reads the item key names on the forge provider is. kind "pr" reads a Gitea
// number as a pull request at once; otherwise the issue read says which it is (Gitea numbers both
// from one sequence). A GitLab key says it by its mark.
func forgeReferenceDetail(ctx context.Context, provider, key, kind string) (*workItemDetailOut, error) {
	f, err := newForgeReader(provider, key)
	if err != nil {
		return nil, err
	}
	out, err := f.detail(ctx, kind)
	if err != nil {
		return nil, err
	}
	// An item read through a redirect (a project that moved) can be another than the one a write to
	// this key would reach, and do follows no redirect of a write: neither is offered on it.
	if *f.redirected {
		out.CanMerge = false
		return out, nil
	}
	canComment, canMerge := f.askScopes(ctx, out)
	f.readMergeGate(ctx, out)
	out.CanComment = canComment()
	out.CanMerge = out.CanMerge && canMerge() && !*f.redirected
	return out, nil
}

func (f forgeReader) detail(ctx context.Context, kind string) (*workItemDetailOut, error) {
	if f.provider == session.LinkGitLab {
		if f.fk.MR {
			return f.gitlabMR(ctx)
		}
		return f.gitlabIssue(ctx)
	}
	// The pull request first: a token with the repository scope the connection asks for reads it,
	// while the issue read also needs read:issue. A number that is no pull request answers 404.
	out, err := f.giteaPR(ctx)
	if kind == "pr" || !errors.Is(err, errForgeNotFound) {
		return out, err
	}
	return f.giteaIssue(ctx)
}

// newForgeReader resolves key to the connection that serves it now.
func newForgeReader(provider, key string) (forgeReader, error) {
	// The key as a link records it, so the answer names the item as the row and the link do.
	if k, ok := session.NormalizeLinkKey(provider, key, ""); ok {
		key = k
	}
	fk, ok := session.ParseForgeLinkKey(provider, key)
	if !ok {
		return forgeReader{}, fmt.Errorf("cannot read %q (expected <host>/<path>#N%s)", key, map[bool]string{true: " or <host>/<path>!N"}[provider == session.LinkGitLab])
	}
	c, err := forgeConnOf(provider, fk.Host, forgeConnFor)
	if err != nil {
		return forgeReader{}, err
	}
	return forgeReader{c: c, provider: provider, key: key, fk: fk, redirected: new(bool)}, nil
}

// forgeConnOf is the connection of kind provider at host, as connFor reads it.
func forgeConnOf(provider, host string, connFor func(string) (gitx.ForgeConn, error)) (gitx.ForgeConn, error) {
	c, err := connFor(host)
	if errors.Is(err, gitx.ErrForgeNotConnected) || err == nil && c.Kind != provider {
		return gitx.ForgeConn{}, fmt.Errorf("%w: no %s is connected at %s", errForgeNotConnected, forgeName(provider), host)
	}
	if err != nil {
		return gitx.ForgeConn{}, fmt.Errorf("cannot read the %s connection at %s", forgeName(provider), host)
	}
	return c, nil
}

func forgeName(provider string) string {
	if provider == session.LinkGitLab {
		return "GitLab"
	}
	return "Gitea / Forgejo"
}

type forgeReader struct {
	c        gitx.ForgeConn
	provider string
	key      string
	fk       session.ForgeLinkKey
	// redirected is set once any request of this reader was answered from another URL.
	redirected *bool
	// timeout replaces the connection's own for one call that may take longer (a merge).
	timeout time.Duration
	// noRedirect refuses every redirect: a list's answer from another URL may have lost its filters.
	noRedirect bool
}

// page is the item's web page under the connection's base URL (see sessionx.forgeItemPage, which
// builds a link's page the same way). Gitea answers /issues/N for a pull request with a redirect,
// but the panel names the page it is.
func (f forgeReader) page(segment string) string {
	return strings.TrimRight(f.c.BaseURL, "/") + "/" + f.fk.Repo + "/" + segment + "/" + strconv.Itoa(f.fk.Number)
}

// forgeNoAnswer is a request nothing answered, or not readably. Its outcome is unknown: a write that
// ends this way may have gone through.
type forgeNoAnswer struct{ msg string }

func (e *forgeNoAnswer) Error() string { return e.msg }

// do sends one request under the connection's API base and returns its status and body. Every call
// to a forge goes through it, so the credential follows no redirect out of the API whatever the
// method (a write follows none at all: redirectpolicy.SameOriginReadOnly).
func (f forgeReader) do(ctx context.Context, method, path string, payload []byte) (int, []byte, error) {
	status, _, body, err := f.doHeader(ctx, method, path, payload)
	return status, body, err
}

// doHeader is do with the response header, where both forges put a list's total.
func (f forgeReader) doHeader(ctx context.Context, method, path string, payload []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, f.c.APIBase+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, nil, err
	}
	f.c.Authorize(req)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The connection's client follows a redirect within the same origin, which for a forge under a
	// sub-path can be another application on that origin: the credential must not follow it there.
	client := *f.c.Client
	if f.timeout > 0 {
		client.Timeout = f.timeout
	}
	api := strings.TrimRight(f.c.APIBase, "/") + "/"
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if f.noRedirect {
			return errForgeListRedirect
		}
		if !forgeInAPI(r.URL, api) {
			return errForgeRedirect
		}
		if err := redirectpolicy.SameOriginReadOnly(r, via); err != nil {
			return err
		}
		*f.redirected = true
		return nil
	}
	resp, err := client.Do(req)
	if errors.Is(err, redirectpolicy.ErrRefused) {
		return 0, nil, nil, fmt.Errorf("%s redirected the request for %s, which is not followed", forgeName(f.provider), f.key)
	}
	if errors.Is(err, errForgeListRedirect) {
		return 0, nil, nil, fmt.Errorf("%s redirected the list of %s: if it was renamed or moved, save the query with its new path", forgeName(f.provider), f.key)
	}
	if errors.Is(err, errForgeRedirect) {
		return 0, nil, nil, fmt.Errorf("%s redirected %s outside its API, which is not followed", forgeName(f.provider), f.key)
	}
	if err != nil {
		return 0, nil, nil, &forgeNoAnswer{fmt.Sprintf("could not reach %s at %s", forgeName(f.provider), f.fk.Host)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, forgeMaxBody+1))
	if err != nil {
		return resp.StatusCode, nil, nil, &forgeNoAnswer{fmt.Sprintf("%s answered with an unreadable body for %s", forgeName(f.provider), f.key)}
	}
	if len(body) > forgeMaxBody {
		return resp.StatusCode, nil, nil, &forgeNoAnswer{fmt.Sprintf("%s answered more than %d MiB for %s", forgeName(f.provider), forgeMaxBody>>20, f.key)}
	}
	return resp.StatusCode, resp.Header, body, nil
}

// get reads one API path. The forge's error body is never forwarded: it can echo the request, and
// the status says what the panel needs.
func (f forgeReader) get(ctx context.Context, path string) ([]byte, error) {
	status, body, err := f.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return body, nil
	case http.StatusNotFound, http.StatusGone:
		return nil, fmt.Errorf("%w: %s has no %s visible to this connection", errForgeNotFound, forgeName(f.provider), f.key)
	case http.StatusForbidden:
		if f.provider == session.LinkGitea && strings.Contains(path, "/issues/") {
			return nil, fmt.Errorf("the Gitea / Forgejo token cannot read issues: give it the read:issue scope and re-connect it in Settings > Connections")
		}
		return nil, fmt.Errorf("%s rejected the credentials (re-connect it in Settings > Connections)", forgeName(f.provider))
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("%s rejected the credentials (re-connect it in Settings > Connections)", forgeName(f.provider))
	case http.StatusTooManyRequests:
		return nil, fmt.Errorf("%s rate limit reached", forgeName(f.provider))
	}
	return nil, fmt.Errorf("%s answered %d for %s", forgeName(f.provider), status, f.key)
}

// forgeInAPI reports whether u is under api (the API base with a trailing slash) however a server
// or a proxy in front of it reads the path: no query-less trick, no backslash, and no segment that
// is, or decodes into, a dot segment. An encoded slash inside a segment stays allowed, since GitLab
// names a project by its encoded full path.
func forgeInAPI(u *url.URL, api string) bool {
	b, err := url.Parse(api)
	// The host in any spelling, as a server may write it in Location.
	if err != nil || u.Scheme != b.Scheme || !forgehost.Same(u.Host, b.Host) || u.User != nil {
		return false
	}
	p := u.EscapedPath()
	if !strings.HasPrefix(p, b.EscapedPath()) || strings.Contains(p, `\`) || strings.Contains(strings.ToLower(p), "%5c") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		dec, err := url.PathUnescape(seg)
		if err != nil {
			return false
		}
		for _, part := range strings.Split(dec, "/") {
			if part == "." || part == ".." {
				return false
			}
		}
	}
	return true
}

// newForgeDetail is the fields every forge answer shares, with the slices the Console iterates
// never nil.
func (f forgeReader) newForgeDetail(kind, title string) *workItemDetailOut {
	return &workItemDetailOut{
		Provider: f.provider, Key: f.key, Kind: kind, Title: title, Repo: f.fk.Host + "/" + f.fk.Repo,
		Mergeable: "unknown", Labels: []string{}, LabelColors: map[string]string{},
		Assignees: []string{}, Reviews: []workItemReviewOut{}, MergeMethods: []string{},
	}
}

func (f *forgeReader) setAssignees(out *workItemDetailOut, names []string) {
	for _, n := range names {
		if n != "" {
			out.Assignees = append(out.Assignees, n)
		}
	}
	if len(out.Assignees) > 0 {
		out.Assignee = out.Assignees[0]
	}
}

// --- GitLab -------------------------------------------------------------------

type gitlabUser struct {
	Username string `json:"username"`
}

// gitlabItem is the part of a GitLab issue or merge request the panel shows. The description is
// never decoded.
type gitlabItem struct {
	Title          string       `json:"title"`
	State          string       `json:"state"` // opened, closed, merged, locked
	UpdatedAt      string       `json:"updated_at"`
	UserNotesCount int          `json:"user_notes_count"`
	Author         gitlabUser   `json:"author"`
	Assignees      []gitlabUser `json:"assignees"`
	Labels         []string     `json:"labels"`
	IssueType      string       `json:"issue_type"`
	// Merge request only.
	Draft          bool   `json:"draft"`
	WorkInProgress bool   `json:"work_in_progress"` // the field's name before GitLab 13.12
	SourceBranch   string `json:"source_branch"`
	TargetBranch   string `json:"target_branch"`
	SHA            string `json:"sha"`
	// The source project is null once a fork was deleted.
	SourceProjectID int64 `json:"source_project_id"`
	TargetProjectID int64 `json:"target_project_id"`
	HasConflicts    bool  `json:"has_conflicts"`
	// Only "mergeable" says a merge would go through; every other value is a reason it would not
	// yet, or GitLab still checking.
	DetailedMergeStatus string `json:"detailed_merge_status"`
	// SquashOnMerge is what a merge would do, the project's and the branch's rules applied; absent
	// on an older GitLab, where Squash is the merge request's own option alone.
	SquashOnMerge *bool `json:"squash_on_merge"`
	Squash        bool  `json:"squash"`
	User          struct {
		CanMerge bool `json:"can_merge"` // this account, into the target branch
	} `json:"user"`
	// HeadPipeline is null when there is none, and absent for an account that may not see pipelines.
	HeadPipeline json.RawMessage `json:"head_pipeline"`
}

func (f forgeReader) gitlabProject() string {
	// GitLab names a project by its URL-encoded full path, slashes included.
	return "/projects/" + url.PathEscape(f.fk.Repo)
}

func (f forgeReader) gitlabIssue(ctx context.Context) (*workItemDetailOut, error) {
	body, err := f.get(ctx, f.gitlabProject()+"/issues/"+strconv.Itoa(f.fk.Number))
	if err != nil {
		return nil, err
	}
	var it gitlabItem
	if err := json.Unmarshal(body, &it); err != nil || !knownState(it.State, "opened", "closed") {
		return nil, fmt.Errorf("GitLab answered an unreadable issue for %s", f.key)
	}
	return f.gitlabIssueFields(it), nil
}

// gitlabIssueFields is an issue's fields as both the detail and a saved query's list carry them.
func (f forgeReader) gitlabIssueFields(it gitlabItem) *workItemDetailOut {
	out := f.newForgeDetail("issue", it.Title)
	out.URL = f.page("-/issues")
	out.State = forgeIssueState(it.State == "opened")
	f.fillGitLab(out, it)
	// "issue" is every plain issue; only another type (incident, task…) is worth naming.
	if it.IssueType != "" && it.IssueType != "issue" {
		out.Type = it.IssueType
	}
	return out
}

func (f forgeReader) gitlabMR(ctx context.Context) (*workItemDetailOut, error) {
	body, err := f.get(ctx, f.gitlabProject()+"/merge_requests/"+strconv.Itoa(f.fk.Number))
	if err != nil {
		return nil, err
	}
	var it gitlabItem
	if err := json.Unmarshal(body, &it); err != nil || !knownState(it.State, "opened", "closed", "merged", "locked") {
		return nil, fmt.Errorf("GitLab answered an unreadable merge request for %s", f.key)
	}
	out := f.gitlabMRFields(it)
	out.BaseBranch, out.HeadBranch, out.HeadSHA = it.TargetBranch, it.SourceBranch, it.SHA
	if it.SourceProjectID != it.TargetProjectID || out.State == "done" {
		out.HeadRef = "refs/merge-requests/" + strconv.Itoa(f.fk.Number) + "/head"
	}
	switch {
	case it.HasConflicts:
		out.Mergeable = "conflict"
	case it.DetailedMergeStatus == "mergeable":
		out.Mergeable = "clean"
	}
	if out.State != "done" {
		out.MergeableState = gitlabMergeState(it.DetailedMergeStatus) // the checks are added in readMergeGate
		// "locked" is a merge GitLab is already making.
		out.CanMerge = it.User.CanMerge && it.State == "opened"
		out.gitlab = &it
	}
	return out, nil
}

// gitlabMRFields is gitlabIssueFields for a merge request.
func (f forgeReader) gitlabMRFields(it gitlabItem) *workItemDetailOut {
	out := f.newForgeDetail("pr", it.Title)
	out.URL = f.page("-/merge_requests")
	out.Draft = it.Draft || it.WorkInProgress
	out.Merged = it.State == "merged"
	// locked is an open merge request GitLab holds while it merges it.
	out.State = forgePRState(it.State == "opened" || it.State == "locked", out.Draft)
	f.fillGitLab(out, it)
	return out
}

func (f forgeReader) fillGitLab(out *workItemDetailOut, it gitlabItem) {
	out.Author, out.UpdatedAt, out.Comments = it.Author.Username, bitbucketTimeToRFC3339(it.UpdatedAt), it.UserNotesCount
	for _, l := range it.Labels {
		if l != "" {
			out.Labels = append(out.Labels, l)
		}
	}
	names := make([]string, 0, len(it.Assignees))
	for _, a := range it.Assignees {
		names = append(names, a.Username)
	}
	f.setAssignees(out, names)
}

// --- Gitea / Forgejo ------------------------------------------------------------

type giteaUser struct {
	Login string `json:"login"`
}

// giteaItem is the part of a Gitea issue or pull request the panel shows. The body is never
// decoded.
type giteaItem struct {
	Title     string        `json:"title"`
	State     string        `json:"state"` // open, closed
	UpdatedAt string        `json:"updated_at"`
	Comments  int           `json:"comments"`
	User      giteaUser     `json:"user"`
	Assignees []giteaUser   `json:"assignees"`
	Labels    []gitHubLabel `json:"labels"` // name and "rrggbb" colour, as GitHub's
	// Set (an object) on an issue that is a pull request.
	PullRequest json.RawMessage `json:"pull_request"`
	// Pull request only.
	Draft        *bool `json:"draft"` // absent before Gitea 1.22
	Merged       bool  `json:"merged"`
	Mergeable    bool  `json:"mergeable"`
	Additions    int   `json:"additions"`
	Deletions    int   `json:"deletions"`
	ChangedFiles int   `json:"changed_files"`
	Head         struct {
		// Label is the source branch's name. Ref is the same while the branch exists, and the
		// pull request's own refs/pull/N/head once it was deleted.
		Label string `json:"label"`
		Ref   string `json:"ref"`
		SHA   string `json:"sha"`
		// The source repository, the base's own id when the branch is in it.
		RepoID int64 `json:"repo_id"`
	} `json:"head"`
	Base struct {
		Ref    string        `json:"ref"`
		SHA    string        `json:"sha"` // the target branch's tip
		Repo   giteaBaseRepo `json:"repo"`
		RepoID int64         `json:"repo_id"`
	} `json:"base"`
	MergeBase string `json:"merge_base"`
}

func (f forgeReader) giteaRepo() string {
	owner, name, _ := strings.Cut(f.fk.Repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func (f forgeReader) giteaIssue(ctx context.Context) (*workItemDetailOut, error) {
	body, err := f.get(ctx, f.giteaRepo()+"/issues/"+strconv.Itoa(f.fk.Number))
	if err != nil {
		return nil, err
	}
	var it giteaItem
	if err := json.Unmarshal(body, &it); err != nil || !knownState(it.State, "open", "closed") {
		return nil, fmt.Errorf("Gitea answered an unreadable issue for %s", f.key)
	}
	if len(it.PullRequest) > 0 && string(it.PullRequest) != "null" {
		return f.giteaPR(ctx)
	}
	return f.giteaIssueFields(it), nil
}

// giteaIssueFields is an issue's fields as both the detail and a saved query's list carry them.
func (f forgeReader) giteaIssueFields(it giteaItem) *workItemDetailOut {
	out := f.newForgeDetail("issue", it.Title)
	out.URL = f.page("issues")
	out.State = forgeIssueState(it.State == "open")
	f.fillGitea(out, it)
	return out
}

func (f forgeReader) giteaPR(ctx context.Context) (*workItemDetailOut, error) {
	body, err := f.get(ctx, f.giteaRepo()+"/pulls/"+strconv.Itoa(f.fk.Number))
	if err != nil {
		return nil, err
	}
	var it giteaItem
	if err := json.Unmarshal(body, &it); err != nil || !knownState(it.State, "open", "closed") {
		return nil, fmt.Errorf("Gitea answered an unreadable pull request for %s", f.key)
	}
	out := f.newForgeDetail("pr", it.Title)
	out.URL = f.page("pulls")
	out.Draft = giteaDraft(it.Draft, it.Title)
	out.Merged = it.Merged
	out.State = forgePRState(it.State == "open", out.Draft)
	out.BaseBranch, out.HeadBranch, out.HeadSHA = it.Base.Ref, it.Head.Label, it.Head.SHA
	if out.HeadBranch == "" {
		out.HeadBranch = it.Head.Ref
	}
	// A Ref that is not the branch's name says the branch is gone, or never was one (a pull request
	// pushed to refs/for/…).
	if out.State == "done" || it.Head.RepoID != it.Base.RepoID || strings.HasPrefix(it.Head.Ref, "refs/") {
		out.HeadRef = "refs/pull/" + strconv.Itoa(f.fk.Number) + "/head"
	}
	out.Additions, out.Deletions, out.ChangedFiles = it.Additions, it.Deletions, it.ChangedFiles
	// mergeable false also means a status check is running or failed, not only a conflict, so
	// it is never read as one here.
	if it.Mergeable && it.State == "open" {
		out.Mergeable = "clean"
	}
	if out.State != "done" {
		out.MergeableState = "not_mergeable"
		if out.Mergeable == "clean" {
			out.MergeableState = "clean" // until the checks are read (giteaMergeGate)
		}
		out.MergeMethods, out.DefaultMergeMethod = it.Base.Repo.methods(it.MergeBase != "" && it.MergeBase == it.Base.SHA)
		out.CanMerge = !it.Base.Repo.Archived && len(out.MergeMethods) > 0
	}
	f.fillGitea(out, it)
	return out, nil
}

// giteaDraft is Gitea's draft field, or before it existed (1.22) its default WIP title prefixes,
// which Gitea matches without case.
func giteaDraft(field *bool, title string) bool {
	if field != nil {
		return *field
	}
	t := strings.ToUpper(strings.TrimSpace(title))
	return strings.HasPrefix(t, "WIP:") || strings.HasPrefix(t, "[WIP]")
}

func (f forgeReader) fillGitea(out *workItemDetailOut, it giteaItem) {
	out.Author, out.UpdatedAt, out.Comments = it.User.Login, bitbucketTimeToRFC3339(it.UpdatedAt), it.Comments
	out.LabelColors = gitHubLabelColors(it.Labels)
	for _, l := range it.Labels {
		if l.Name != "" {
			out.Labels = append(out.Labels, l.Name)
		}
	}
	names := make([]string, 0, len(it.Assignees))
	for _, a := range it.Assignees {
		names = append(names, a.Login)
	}
	f.setAssignees(out, names)
}

// knownState reports a state the forge's API documents. A 200 whose body is null (Gitea answers
// one when it cannot convert a pull request) or carries no state decodes to the zero value, which
// must not read as closed.
func knownState(state string, known ...string) bool {
	for _, k := range known {
		if state == k {
			return true
		}
	}
	return false
}

// forgeIssueState is the panel's vocabulary for an issue: neither forge records why one closed.
func forgeIssueState(open bool) string {
	if open {
		return "open"
	}
	return "done"
}

// forgePRState is the panel's vocabulary for a pull request, a draft as in_progress as GitHub's is.
func forgePRState(open, draft bool) string {
	switch {
	case !open:
		return "done"
	case draft:
		return "in_progress"
	}
	return "open"
}
