package workitems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Merging a GitLab merge request or a Gitea / Forgejo pull request from the detail modal (#6297).
// Same stance as the GitHub merge in workitems_merge.go: reachable only through the member-origin
// route, no MCP tool, no trigger, sent once and never retried. Both forges take the expected head
// with the merge and refuse another one themselves, so a push the member did not see is not merged.
//
// As with the report-back comment, the page the member saw is part of the request: a forge key names
// its server by host only.

// forgeGateTimeout bounds every read that only decides whether Merge is offered: an item already
// read must not wait for the connection's own timeout because one of them stalls.
var forgeGateTimeout = 3 * time.Second // replaced in tests

// forgeMergeTimeout is what a merge may take. A large one runs inside the request on both forges,
// longer than a read may take, and giving up on it leaves the member with an unknown outcome.
const forgeMergeTimeout = 60 * time.Second

// readMergeGate adds to an open merge / pull request what the Merge button needs beyond the item's
// own answer. Anything that cannot be read withholds the button or leaves it disabled.
func (f forgeReader) readMergeGate(ctx context.Context, out *workItemDetailOut) {
	if out.Kind != "pr" || out.State == "done" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, forgeGateTimeout)
	defer cancel()
	if f.provider == session.LinkGitLab {
		f.gitlabMergeGate(ctx, out)
	} else {
		f.giteaMergeGate(ctx, out)
	}
	if out.MergeableState == "clean" {
		out.MergeableState = checkedMergeState(out.Checks, out.ChecksRead)
	}
	out.CanMerge = out.CanMerge && len(out.MergeMethods) > 0
}

// --- GitLab ---------------------------------------------------------------------

// gitlabMergeState words detailed_merge_status in the vocabulary of GitHub's mergeable_state, which
// the panel explains. Only "mergeable" is clean.
func gitlabMergeState(status string) string {
	switch status {
	case "mergeable":
		return "clean"
	case "conflict":
		return "dirty"
	case "need_rebase":
		return "behind"
	case "unchecked", "checking", "preparing", "approvals_syncing":
		return "unknown" // GitLab checks in the background once asked; the panel reads again
	case "not_approved", "requested_changes", "discussions_not_resolved", "ci_must_pass", "ci_still_running",
		"status_checks_must_pass", "security_policy_violations", "security_policy_pipeline_check":
		return "blocked"
	}
	// Another reason, or a GitLab before 15.6, which names none.
	return "not_mergeable"
}

// gitlabPipelineChecks is the head pipeline as the panel's one check: GitLab folds its jobs into that
// verdict itself (allowed failures, blocking manual jobs). A skipped pipeline ran nothing.
func gitlabPipelineChecks(status string) workItemChecksOut {
	c := workItemChecksOut{Total: 1}
	switch status {
	case "", "skipped":
		return workItemChecksOut{}
	case "success":
	case "failed", "canceled":
		c.Failed = 1
	default:
		c.Pending = 1
	}
	c.settle()
	return c
}

// gitlabHeadChecks reads the pipeline of the head the panel shows. GitLab keeps the last pipeline on
// the merge request when a new commit has none yet, and hides it from an account that may not see
// pipelines: neither says anything about this head.
func (f forgeReader) gitlabHeadChecks(ctx context.Context, out *workItemDetailOut) (workItemChecksOut, bool) {
	if string(out.gitlab.HeadPipeline) == "null" {
		return workItemChecksOut{}, true // no pipeline
	}
	var p struct {
		Status string `json:"status"`
		SHA    string `json:"sha"`
		Ref    string `json:"ref"`
	}
	if json.Unmarshal(out.gitlab.HeadPipeline, &p) != nil || p.Status == "" || !workItemMergeSHARe.MatchString(p.SHA) || out.HeadSHA == "" {
		return workItemChecksOut{}, false
	}
	if strings.EqualFold(p.SHA, out.HeadSHA) {
		return gitlabPipelineChecks(p.Status), true
	}
	// A merged-results pipeline runs on a commit GitLab made of the target branch and the head.
	if p.Ref != fmt.Sprintf("refs/merge-requests/%d/merge", f.fk.Number) {
		return workItemChecksOut{}, false
	}
	body, err := f.get(ctx, f.gitlabProject()+"/repository/commits/"+p.SHA)
	if err != nil {
		return workItemChecksOut{}, false
	}
	var commit struct {
		Parents []string `json:"parent_ids"`
	}
	if json.Unmarshal(body, &commit) != nil || !slices.Contains(commit.Parents, out.HeadSHA) {
		return workItemChecksOut{}, false
	}
	return gitlabPipelineChecks(p.Status), true
}

// gitlabUpToDate is the state of a mergeable out whose project wants a branch that contains its target's
// tip: "clean" only when it is known to. GitLab counts commits for it before it answers, so it is asked
// here, under the gate's timeout, and not with the item.
func (f forgeReader) gitlabUpToDate(ctx context.Context, out *workItemDetailOut) string {
	body, err := f.get(ctx, f.gitlabProject()+"/merge_requests/"+strconv.Itoa(f.fk.Number)+"?include_diverged_commits_count=true")
	if err != nil {
		return "behind"
	}
	var now struct {
		gitlabItem
		Diverged *int `json:"diverged_commits_count"`
	}
	if json.Unmarshal(body, &now) != nil || now.Diverged == nil || *now.Diverged != 0 {
		return "behind"
	}
	// This answer is newer than out: when the two differ, out is not what would be merged.
	type verdict struct {
		base, sha, state, status string
		draft, squash, canMerge  bool
		onMerge, pipeline        string
	}
	of := func(it gitlabItem) verdict {
		// As gitlabHeadChecks reads it: none (null), hidden (absent) and unreadable are three answers.
		pipeline := string(it.HeadPipeline)
		var p struct {
			Status string `json:"status"`
			SHA    string `json:"sha"`
			Ref    string `json:"ref"`
		}
		if json.Unmarshal(it.HeadPipeline, &p) == nil && p.Status != "" {
			pipeline = p.Status + " " + p.SHA + " " + p.Ref
		}
		onMerge := ""
		if it.SquashOnMerge != nil {
			onMerge = strconv.FormatBool(*it.SquashOnMerge)
		}
		return verdict{it.TargetBranch, it.SHA, it.State, it.DetailedMergeStatus, it.Draft || it.WorkInProgress,
			it.Squash, it.User.CanMerge, onMerge, pipeline}
	}
	if of(now.gitlabItem) != of(*out.gitlab) {
		return "unknown" // the panel reads again
	}
	return "clean"
}

// gitlabMergeGate reads the head's CI and names the one way GitLab would merge out. The project decides
// the method and the merge request carries its squash option, which the merge API can only switch on:
// offering the other choice would end in a merge the member did not confirm.
func (f forgeReader) gitlabMergeGate(ctx context.Context, out *workItemDetailOut) {
	out.Checks, out.ChecksRead = f.gitlabHeadChecks(ctx, out)
	if !out.CanMerge {
		return
	}
	body, err := f.get(ctx, f.gitlabProject())
	if err != nil {
		return
	}
	var p struct {
		MergeMethod  string `json:"merge_method"`
		SquashOption string `json:"squash_option"`
		MergeTrains  bool   `json:"merge_trains_enabled"`
		Builds       string `json:"builds_access_level"`
	}
	// On a project with merge trains the merge API goes past the train, which restarts every
	// pipeline in it.
	if json.Unmarshal(body, &p) != nil || p.MergeTrains {
		return
	}
	if out.gitlab.HeadPipeline == nil && p.Builds == "disabled" {
		out.ChecksRead = true // hidden because the project has no CI/CD
	}
	// These two methods need a branch that contains its target's tip. On one that does not, "mergeable"
	// means the project's automatic rebase: GitLab would merge commits nobody has seen, past their CI.
	// The setting itself is in the API only from GitLab 19.4 on.
	if p.MergeMethod != "merge" && out.MergeableState == "clean" {
		out.MergeableState = f.gitlabUpToDate(ctx, out)
	}
	squash := false
	switch {
	case out.gitlab.SquashOnMerge != nil:
		squash = *out.gitlab.SquashOnMerge
	case p.SquashOption == "always":
		squash = true
	case p.SquashOption != "never":
		squash = out.gitlab.Squash
	}
	method := ""
	switch {
	case p.MergeMethod == "ff" && squash:
		method = "squash_fast_forward"
	case p.MergeMethod == "ff":
		method = "fast_forward"
	case p.MergeMethod != "merge" && p.MergeMethod != "rebase_merge":
		return
	case squash:
		method = "squash"
	default:
		// rebase_merge rebases nothing by itself: it is a merge commit GitLab allows only when the
		// branch is up to date.
		method = "merge"
	}
	out.MergeMethods, out.DefaultMergeMethod = []string{method}, method
}

// --- Gitea / Forgejo ------------------------------------------------------------

// giteaMergeStyles pairs the forge's merge styles with the panel's methods, in the order offered.
var giteaMergeStyles = []struct{ style, method string }{
	{"merge", "merge"}, {"squash", "squash"}, {"rebase", "rebase"},
	{"rebase-merge", "rebase_merge"}, {"fast-forward-only", "fast_forward"},
}

// giteaBaseRepo is what a pull request's answer says of the repository it merges into.
type giteaBaseRepo struct {
	Archived     bool   `json:"archived"`
	AllowMerge   bool   `json:"allow_merge_commits"`
	AllowSquash  bool   `json:"allow_squash_merge"`
	AllowRebase  bool   `json:"allow_rebase"`
	AllowRebaseM bool   `json:"allow_rebase_explicit"`
	AllowFF      bool   `json:"allow_fast_forward_only_merge"`
	DefaultStyle string `json:"default_merge_style"`
}

// methods are the styles the repository allows, its default first chosen. A fast-forward is offered
// only where one is possible: on a diverged branch the forge answers 500 to it (measured on Gitea
// 28.4 and Forgejo 17.0.3), which reads as an unknown outcome.
func (r giteaBaseRepo) methods(canFF bool) (methods []string, def string) {
	allowed := map[string]bool{"merge": r.AllowMerge, "squash": r.AllowSquash, "rebase": r.AllowRebase,
		"rebase-merge": r.AllowRebaseM, "fast-forward-only": r.AllowFF && canFF}
	methods = []string{}
	for _, s := range giteaMergeStyles {
		if !allowed[s.style] {
			continue
		}
		methods = append(methods, s.method)
		if s.style == r.DefaultStyle {
			def = s.method
		}
	}
	if def == "" && len(methods) > 0 {
		def = methods[0]
	}
	return methods, def
}

// giteaMergeGate reads whether this account may merge into the target branch, the token's scope, and
// the head's statuses. "mergeable" speaks of conflicts only (measured: it stays true with approvals or
// required checks missing), so a red or unread CI keeps the button disabled here; missing approvals are
// the forge's refusal.
func (f forgeReader) giteaMergeGate(ctx context.Context, out *workItemDetailOut) {
	if !out.CanMerge {
		return
	}
	// Branch names keep their slashes: the route takes the rest of the path.
	segs := strings.Split(out.BaseBranch, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	out.CanMerge = false
	body, err := f.get(ctx, f.giteaRepo()+"/branches/"+strings.Join(segs, "/"))
	if err != nil {
		return
	}
	var b struct {
		UserCanMerge bool `json:"user_can_merge"`
	}
	if json.Unmarshal(body, &b) != nil || !b.UserCanMerge {
		return
	}
	out.CanMerge = true
	out.Checks, out.ChecksRead = f.giteaChecks(ctx, out.HeadSHA)
}

// checkedMergeState is a conflict-free request's state once its checks are known.
func checkedMergeState(c workItemChecksOut, read bool) string {
	switch {
	case !read:
		return "not_mergeable"
	case c.State == "failure" || c.State == "pending":
		return "unstable"
	}
	return "clean"
}

// giteaStatusPages bounds the pages of statuses read. A head with more is not read in full, and so
// never green.
const giteaStatusPages = 6

// giteaChecks folds the latest status of each context of the head. The endpoint's own state and
// total_count describe one page alone (measured), so the statuses are counted here, until a page
// carries none: a server may answer shorter pages than asked for. The list is ordered by the last
// update, so a status that arrives between two pages moves past the ones already read and pushes one of
// them onto the next page: a context seen twice means another was missed.
func (f forgeReader) giteaChecks(ctx context.Context, sha string) (workItemChecksOut, bool) {
	var c workItemChecksOut
	seen := map[string]bool{}
	if !workItemMergeSHARe.MatchString(sha) {
		return c, false
	}
	for page := 1; page <= giteaStatusPages; page++ {
		body, err := f.get(ctx, f.giteaRepo()+"/commits/"+sha+"/status?limit=50&page="+strconv.Itoa(page))
		if err != nil {
			return workItemChecksOut{}, false
		}
		var cs struct {
			Statuses json.RawMessage `json:"statuses"`
		}
		var statuses []struct {
			Context string `json:"context"`
			Status  string `json:"status"`
		}
		// The list is null on an empty page; an answer without one is not the forge's.
		if json.Unmarshal(body, &cs) != nil || json.Unmarshal(cs.Statuses, &statuses) != nil {
			return workItemChecksOut{}, false
		}
		if len(statuses) == 0 {
			c.settle()
			return c, true
		}
		for _, s := range statuses {
			if seen[s.Context] {
				return workItemChecksOut{}, false
			}
			seen[s.Context] = true
			switch s.Status {
			case "success":
			case "failure", "error", "warning": // the forge's own verdict counts a warning as a failure
				c.Failed++
			case "pending":
				c.Pending++
			case "skipped":
				continue
			default:
				return workItemChecksOut{}, false
			}
			c.Total++
		}
	}
	return workItemChecksOut{}, false
}

// forgeMergeScope is forgeCommentScope for the scope a Gitea / Forgejo merge needs. GitLab's one
// `api` scope covers both writes.
var forgeMergeScope sync.Map // fingerprint -> struct{}

// giteaTokenMerges asks with a merge that cannot happen, as giteaTokenComments does: no style is named
// and no pull request is numbered 0. Measured on Gitea 28.4 and Forgejo 17.0.3: 403 without
// write:repository, 422 for the missing style with it.
func (f forgeReader) giteaTokenMerges(ctx context.Context) bool {
	status, body, err := f.do(ctx, http.MethodPost, f.giteaRepo()+"/pulls/0/merge", []byte("{}"))
	if err != nil || status != http.StatusUnprocessableEntity {
		return false
	}
	var refusal struct {
		Message string `json:"message"`
	}
	return json.Unmarshal(body, &refusal) == nil && strings.HasPrefix(refusal.Message, "[Do]:")
}

// --- the merge --------------------------------------------------------------------

// forgeMergeReq is the merge the member confirmed. page, base and sha are what the panel showed them.
type forgeMergeReq struct{ provider, key, page, base, sha, method string }

func handleForgeMerge(w http.ResponseWriter, r *http.Request, in forgeMergeReq) {
	if !workItemMergeSHARe.MatchString(in.sha) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "sha must be the full head commit id shown in the panel")
		return
	}
	// A merge the forge has started must not be cut off because the browser went away.
	merged, err := forgeMerge(context.WithoutCancel(r.Context()), in)
	var me *githubMergeError
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, workItemMergeOut{Merged: true, SHA: merged})
	case errors.As(err, &me):
		httpx.WriteErr(w, me.status, me.code, me.msg)
	case errors.Is(err, errForgeNotConnected):
		httpx.WriteErr(w, http.StatusBadRequest, "not_connected", err.Error())
	case errors.Is(err, errForgeMoved):
		httpx.WriteErr(w, http.StatusConflict, "connection_changed", err.Error())
	default:
		httpx.WriteErr(w, http.StatusBadGateway, "provider_error", err.Error())
	}
}

// forgeMerge reads the item again, so that it merges the way the member confirmed or not at all, then
// sends the merge with the head they saw.
func forgeMerge(ctx context.Context, in forgeMergeReq) (string, error) {
	provider, key := in.provider, in.key
	f, err := newForgeReader(provider, key)
	if err != nil {
		return "", err
	}
	if provider == session.LinkGitLab && !f.fk.MR {
		return "", &githubMergeError{http.StatusBadRequest, "bad_request", "key must be <host>/<path>!N"}
	}
	if f.servedPage(in.page) == "" {
		return "", fmt.Errorf("%w: the %s connection at %s no longer serves the page this panel showed, so nothing was merged", errForgeMoved, forgeName(provider), f.fk.Host)
	}
	cur, err := f.detail(ctx, "pr")
	if err != nil {
		return "", fmt.Errorf("%w; nothing was merged", err)
	}
	refuse := func(why string) error {
		return &githubMergeError{http.StatusConflict, "not_mergeable", why + ", so nothing was merged"}
	}
	switch {
	case cur.State == "done":
		return "", refuse(key + " is no longer open")
	case !strings.EqualFold(cur.HeadSHA, in.sha):
		return "", errForgeHeadChanged
	case cur.BaseBranch != in.base:
		return "", errForgeBaseChanged
	case cur.Draft:
		return "", refuse(key + " is a draft")
	}
	f.readMergeGate(ctx, cur)
	// The write would reach the old address, which another project may have taken since.
	if *f.redirected {
		return "", refuse(key + " has moved")
	}
	switch {
	case !cur.CanMerge:
		return "", refuse("this connection cannot merge " + key + " now")
	case !slices.Contains(cur.MergeMethods, in.method):
		return "", refuse(fmt.Sprintf("%s no longer merges %s the way this panel showed", forgeName(provider), key))
	case cur.MergeableState == "unstable":
		return "", refuse("the checks of " + key + " are no longer all green")
	case cur.MergeableState != "clean":
		return "", refuse(fmt.Sprintf("%s does not say now that %s can be merged, or its checks could not be read", forgeName(provider), key))
	}
	f.timeout = forgeMergeTimeout
	if provider == session.LinkGitLab {
		return f.gitlabMerge(ctx, in.sha, strings.HasPrefix(in.method, "squash"))
	}
	return f.giteaMerge(ctx, in.sha, in.method)
}

var errForgeHeadChanged = &githubMergeError{http.StatusConflict, "head_changed",
	"the branch changed after this panel was drawn, so nothing was merged"}

var errForgeBaseChanged = &githubMergeError{http.StatusConflict, "head_changed",
	"the target branch changed after this panel was drawn, so nothing was merged"}

func (f forgeReader) gitlabMerge(ctx context.Context, sha string, squash bool) (string, error) {
	// squash is said where it was confirmed; the API ignores a false one.
	payload, _ := json.Marshal(struct {
		SHA    string `json:"sha"`
		Squash bool   `json:"squash,omitempty"`
	}{sha, squash})
	status, body, err := f.do(ctx, http.MethodPut, f.gitlabProject()+"/merge_requests/"+strconv.Itoa(f.fk.Number)+"/merge", payload)
	if status != http.StatusOK {
		return "", f.mergeRefusal(status, "", err)
	}
	var mr struct {
		State           string `json:"state"`
		SHA             string `json:"sha"`
		MergeCommitSHA  string `json:"merge_commit_sha"`
		SquashCommitSHA string `json:"squash_commit_sha"`
	}
	if err != nil || json.Unmarshal(body, &mr) != nil || mr.State != "merged" {
		return "", f.mergePending()
	}
	for _, s := range []string{mr.MergeCommitSHA, mr.SquashCommitSHA} {
		if s != "" {
			return s, nil
		}
	}
	return mr.SHA, nil // a fast-forward makes no commit
}

func (f forgeReader) giteaMerge(ctx context.Context, sha, method string) (string, error) {
	style := ""
	for _, s := range giteaMergeStyles {
		if s.method == method {
			style = s.style
		}
	}
	payload, _ := json.Marshal(map[string]string{"Do": style, "head_commit_id": sha})
	status, body, err := f.do(ctx, http.MethodPost, f.giteaRepo()+"/pulls/"+strconv.Itoa(f.fk.Number)+"/merge", payload)
	if status == http.StatusCreated || status == http.StatusAccepted {
		return "", f.mergePending() // queued by a forge with a merge queue
	}
	if status != http.StatusOK {
		var refusal struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &refusal)
		return "", f.mergeRefusal(status, refusal.Message, err)
	}
	// A merge answers an empty body (measured on both); anything else is not the forge's word.
	if err != nil || len(strings.TrimSpace(string(body))) > 0 {
		return "", f.mergePending()
	}
	return "", nil
}

// mergePending is an accepted merge whose result the answer does not show.
func (f forgeReader) mergePending() error {
	return &githubMergeError{http.StatusAccepted, "merge_pending",
		forgeName(f.provider) + " accepted the merge but did not confirm it; reopen the panel to see the result"}
}

// giteaRefusals words the refusals Gitea and Forgejo answer with 405 or 409, matched by a part of their
// text that both use (measured on Gitea 28.4 and Forgejo 17.0.3).
var giteaRefusals = []struct{ part, why string }{
	{"enough approvals", "it does not have enough approvals"},
	{"status checks", "a required status check has not passed"},
	{"User not allowed", "this account may not merge into the target branch"},
	{"try again later", "it has conflicts, or the forge is still checking it"},
	{"push out of date", "the target branch moved meanwhile"},
}

// mergeRefusal words a merge that was not confirmed. The forge's own body is never forwarded
// (forgeReader.get); message only picks one of the known reasons.
func (f forgeReader) mergeRefusal(status int, message string, err error) error {
	name := forgeName(f.provider)
	not := func(why string) error {
		return &githubMergeError{http.StatusConflict, "not_mergeable", name + " did not accept the merge: " + why}
	}
	switch status {
	case http.StatusUnauthorized:
		// GitLab answers 401 to an account without the right to merge as well.
		return fmt.Errorf("%s refused the merge (401): this account may not merge into the target branch, or the connection's token is no longer valid", name)
	case http.StatusForbidden:
		scope := "api"
		if f.provider == session.LinkGitea {
			scope = "write:repository"
		}
		return fmt.Errorf("%s refused the merge (403): the token may lack the %s scope, or the account may not merge here", name, scope)
	case http.StatusNotFound, http.StatusGone:
		return fmt.Errorf("%s has no open %s visible to this connection", name, f.key)
	case http.StatusLocked:
		return not("its repository is archived")
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s rate limit reached", name)
	case http.StatusConflict:
		if f.provider == session.LinkGitLab || message == "head out of date" {
			return errForgeHeadChanged
		}
	}
	if status == http.StatusConflict || status == http.StatusMethodNotAllowed || status == http.StatusUnprocessableEntity {
		for _, r := range giteaRefusals {
			if strings.Contains(message, r.part) {
				return not(r.why)
			}
		}
		return not("it has conflicts, or a rule of the repository or of the target branch is not met; its page says which")
	}
	if status >= 400 && status < 500 {
		return fmt.Errorf("%s answered %d to the merge of %s", name, status, f.key)
	}
	var none *forgeNoAnswer
	if err != nil && !errors.As(err, &none) {
		return err
	}
	if err == nil {
		err = fmt.Errorf("%s answered %d to the merge of %s", name, status, f.key)
	}
	return &githubMergeError{http.StatusBadGateway, "merge_unknown",
		err.Error() + "; it may have been merged all the same, so check the state shown before trying again"}
}
