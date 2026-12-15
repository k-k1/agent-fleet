package workitems

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Saved queries on a connected GitLab or Gitea / Forgejo (#6297). As on Bitbucket (ADR 0061
// decision 17), the query starts with where to look and one query is one list call:
//
//	<host>[/<repository path>] issues|merge_requests|pulls[?<the list API's own parameters>]
//
//	gitlab.com issues?scope=assigned_to_me
//	gitlab.com merge_requests?scope=all&reviewer_username=@me
//	git.example.com pulls?review_requested=true
//	git.example.com/acme/web issues?labels=bug
//
// Both forges ignore a parameter they do not know, so a misspelt filter would list everything as if
// it had matched. Only the parameters below are accepted, each measured to narrow the list it is
// named for; paging, sorting and credential parameters are never the query's to set.

// forgeListTimeout bounds one list call. The Control Plane gives the whole refresh 30 s, and a
// private server that cannot be reached must cost its own queries only.
const forgeListTimeout = 15 * time.Second

// forgeListQuery is one saved query taken apart.
type forgeListQuery struct {
	host, repo string // repo "" = everything this account can see on the server
	list       string // issues, merge_requests, pulls
	params     url.Values
}

// target is the query's "where", for messages.
func (q forgeListQuery) target() string {
	if q.repo == "" {
		return q.host
	}
	return q.host + "/" + q.repo
}

// The filter parameters of GET /issues and GET /merge_requests, and of their per-project forms,
// which take the same ones. weight and my_reaction_emoji are absent because an edition or an
// account without them ignores them.
var (
	gitlabIssueParams = []string{
		"scope", "state", "search", "in", "iids[]", "labels", "milestone", "assignee_id", "assignee_username",
		"author_id", "author_username", "confidential", "issue_type", "due_date",
		"created_after", "created_before", "updated_after", "updated_before",
		"not[labels]", "not[milestone]", "not[author_username]", "not[assignee_username]",
	}
	gitlabMRParams = []string{
		"scope", "state", "search", "in", "labels", "milestone", "assignee_id",
		"author_id", "author_username", "reviewer_id", "reviewer_username", "wip",
		"source_branch", "target_branch",
		"created_after", "created_before", "updated_after", "updated_before",
		"not[labels]", "not[milestone]", "not[author_username]", "not[reviewer_username]",
	}
	// The server-wide GET /merge_requests ignores iids[] (measured on gitlab.com); GET /issues does not.
	gitlabProjectMRParams = append([]string{"iids[]"}, gitlabMRParams...)
	// GET /repos/issues/search reads the account from the token. created_by is absent because
	// Forgejo ignores it there.
	giteaSearchParams = []string{
		"state", "q", "labels", "milestones", "owner", "since", "before",
		"assigned", "created", "mentioned",
	}
	giteaSearchPRParams = append([]string{"review_requested", "reviewed"}, giteaSearchParams...)
	// GET /repos/{owner}/{repo}/issues names the account instead.
	giteaRepoParams = []string{
		"state", "q", "labels", "milestones", "since", "before",
		"assigned_by", "created_by", "mentioned_by",
	}
)

// forgeUserParams take a username, where @me is the connected account.
var forgeUserParams = map[string]bool{
	"assignee_username": true, "author_username": true, "reviewer_username": true,
	"not[assignee_username]": true, "not[author_username]": true, "not[reviewer_username]": true,
	"assigned_by": true, "created_by": true, "mentioned_by": true,
}

// giteaFlagParams are read as false, and so ignored, for anything but a true value.
var giteaFlagParams = map[string]bool{
	"assigned": true, "created": true, "mentioned": true, "review_requested": true, "reviewed": true,
}

var forgeNumberRe = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

func (q forgeListQuery) allowed(provider string) []string {
	switch {
	case provider == session.LinkGitLab && q.list == "issues":
		return gitlabIssueParams
	case provider == session.LinkGitLab && q.repo != "":
		return gitlabProjectMRParams
	case provider == session.LinkGitLab:
		return gitlabMRParams
	case q.repo != "":
		return giteaRepoParams
	case q.list == "pulls":
		return giteaSearchPRParams
	}
	return giteaSearchParams
}

func forgeLists(provider string) (issues, requests string) {
	if provider == session.LinkGitLab {
		return "issues", "merge_requests"
	}
	return "issues", "pulls"
}

// parseForgeListQuery takes a saved query apart and refuses, by name, whatever the forge would
// silently ignore.
func parseForgeListQuery(provider, query string) (forgeListQuery, error) {
	issues, requests := forgeLists(provider)
	target, rest, _ := strings.Cut(strings.TrimSpace(query), " ")
	list, rawParams, _ := strings.Cut(strings.TrimSpace(rest), "?")
	list = strings.TrimSpace(list)
	if strings.Contains(target, "://") {
		return forgeListQuery{}, fmt.Errorf("start the query with the server's host, without https://")
	}
	if list != issues && list != requests {
		return forgeListQuery{}, fmt.Errorf("a %s query is \"<host> %s\" or \"<host>/<repository> %s\", with filters after a ?", forgeName(provider), issues, requests)
	}
	host, repo, _ := strings.Cut(strings.TrimSuffix(target, "/"), "/")
	probe := repo
	if repo == "" {
		probe = "owner/name"
	} else if !gitx.ValidForgeRepo(provider, repo) {
		return forgeListQuery{}, fmt.Errorf("%q is not a repository path (a group or an owner alone cannot be listed)", repo)
	}
	// The link key's own normalisation, so the host here is the one the connection store and the
	// rows' keys use.
	key, ok := session.NormalizeLinkKey(provider, host+"/"+probe+"#1", "")
	fk, parsed := session.ParseForgeLinkKey(provider, key)
	if !ok || !parsed {
		return forgeListQuery{}, fmt.Errorf("%q is not a server's host", host)
	}
	q := forgeListQuery{host: fk.Host, list: list}
	if repo != "" {
		q.repo = fk.Repo
	}
	var err error
	if q.params, err = url.ParseQuery(rawParams); err != nil {
		return forgeListQuery{}, fmt.Errorf("the filters after ? cannot be read: write them as name=value, joined with &")
	}
	return q, q.checkParams(provider)
}

func (q forgeListQuery) checkParams(provider string) error {
	allowed := map[string]bool{}
	for _, p := range q.allowed(provider) {
		allowed[p] = true
	}
	names := make([]string, 0, len(q.params))
	for name := range q.params {
		names = append(names, name)
	}
	sort.Strings(names) // the same query reports the same problem each time
	for _, name := range names {
		v := q.params[name]
		switch {
		case !allowed[name]:
			return fmt.Errorf("%q is not a filter for %s here (use %s)", name, q.list, strings.Join(q.allowed(provider), ", "))
		case len(v) != 1:
			return fmt.Errorf("%q is given more than once", name)
		case strings.TrimSpace(v[0]) == "":
			return fmt.Errorf("%q has no value", name)
		case forgeUserParams[name] && strings.Contains(v[0], ","):
			// GitLab takes the whole value as one name, so this would match nobody.
			return fmt.Errorf("%q takes one username", name)
		case name == "iids[]" && !forgeNumberRe.MatchString(v[0]):
			// GitLab reads anything else as 0 and matches nothing, without saying so.
			return fmt.Errorf("%q takes one item's number", name)
		case provider == session.LinkGitea && giteaFlagParams[name] && v[0] != "true":
			return fmt.Errorf("%q takes only true", name)
		case provider == session.LinkGitea && name == "state" && !knownState(v[0], "open", "closed", "all"):
			return fmt.Errorf("\"state\" is open, closed or all")
		}
	}
	return nil
}

// path is the list call, newest update first where the forge can sort (Gitea cannot, and ignores
// the parameter).
func (q forgeListQuery) path(provider, login string) (string, error) {
	p := url.Values{}
	for name, v := range q.params {
		p.Set(name, v[0])
		if forgeUserParams[name] && v[0] == "@me" {
			if login == "" {
				return "", fmt.Errorf("the account behind @me is not known (re-connect %s in Settings > Connections)", q.host)
			}
			p.Set(name, login)
		}
	}
	limit := strconv.Itoa(workItemFetchPerQuery)
	if provider == session.LinkGitLab {
		if !p.Has("state") {
			p.Set("state", "opened") // GitLab's own default is every state
		}
		p.Set("order_by", "updated_at")
		p.Set("sort", "desc")
		p.Set("per_page", limit)
		base := "/"
		if q.repo != "" {
			base = "/projects/" + url.PathEscape(q.repo) + "/"
		}
		return base + q.list + "?" + p.Encode(), nil
	}
	if !p.Has("state") {
		p.Set("state", "open")
	}
	p.Set("type", q.list)
	p.Set("sort", "recentupdate")
	p.Set("limit", limit)
	base := "/repos/issues/search"
	if owner, name, ok := strings.Cut(q.repo, "/"); ok {
		base = "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/issues"
	}
	return base + "?" + p.Encode(), nil
}

// forgeListConn is replaced in tests, as forgeConnFor is.
var forgeListConn = gitx.ForgeConnFrom

// forgeListWorkItems resolves one saved query. The second result is the forge's count of matches,
// or 0 when it does not say (GitLab leaves it out above 10,000).
func forgeListWorkItems(ctx context.Context, s *secrets.Data, provider, queryID, query string) ([]workItemOut, int, error) {
	q, err := parseForgeListQuery(provider, query)
	if err != nil {
		return nil, 0, err
	}
	// From the store the refresh has read: reading it again could wait for its lock, outside
	// forgeListTimeout, and hold up the other providers' rows.
	c, err := forgeConnOf(provider, q.host, func(h string) (gitx.ForgeConn, error) { return forgeListConn(s, h) })
	if err != nil {
		return nil, 0, err
	}
	path, err := q.path(provider, c.Login)
	if err != nil {
		return nil, 0, err
	}
	f := forgeReader{
		c: c, provider: provider, key: q.target(), fk: session.ForgeLinkKey{Host: q.host},
		redirected: new(bool), timeout: forgeListTimeout, noRedirect: true,
	}
	status, header, body, err := f.doHeader(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, err
	}
	if status != http.StatusOK {
		return nil, 0, f.listError(status, body, q)
	}
	var rows []workItemOut
	var n int
	if provider == session.LinkGitLab {
		rows, n, err = f.gitlabRows(body, q)
	} else {
		rows, n, err = f.giteaRows(body, q)
	}
	if err != nil {
		return nil, 0, err
	}
	// An entry that names no item, or one the query cannot match, means the list is not the query's
	// answer. Its other rows must not stand for it: they would replace the cached ones.
	if len(rows) != n {
		return nil, 0, fmt.Errorf("%s answered an unreadable list for %s", forgeName(provider), f.key)
	}
	for i := range rows {
		rows[i].QueryID = queryID
	}
	total, _ := strconv.Atoi(firstNonEmpty(header.Get("X-Total"), header.Get("X-Total-Count")))
	return rows, total, nil
}

// gitlabBadParamRe is GitLab's validation message. Only the parameter's name is taken from it: an
// error body is never forwarded (forgeReader.get).
var gitlabBadParamRe = regexp.MustCompile(`^([a-z_]{1,40}) (?:does not have a valid value|is invalid)`)

func (f forgeReader) listError(status int, body []byte, q forgeListQuery) error {
	name := forgeName(f.provider)
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		var e struct {
			Error string `json:"error"`
		}
		if f.provider == session.LinkGitLab && json.Unmarshal(body, &e) == nil {
			if m := gitlabBadParamRe.FindStringSubmatch(e.Error); m != nil {
				return fmt.Errorf("GitLab rejected the value of %q", m[1])
			}
		}
		if f.provider == session.LinkGitLab && q.host == "gitlab.com" && q.repo == "" && q.list == "issues" && q.params.Get("scope") == "all" {
			// A self-managed GitLab takes it.
			return fmt.Errorf("GitLab rejected the query: GitLab.com does not list every issue (scope=all). Use scope=assigned_to_me or scope=created_by_me, or name a project")
		}
		return fmt.Errorf("%s rejected the query: check the values of its filters", name)
	case http.StatusNotFound, http.StatusGone:
		if q.repo == "" {
			return fmt.Errorf("%s at %s has no such list", name, q.host)
		}
		// Gitea answers the same for a user a filter names.
		return fmt.Errorf("%s has no %s visible to this connection, or no user the filters name", name, q.target())
	case http.StatusForbidden:
		if f.provider == session.LinkGitea {
			// Pull requests too: both are listed through the issue API.
			return fmt.Errorf("the Gitea / Forgejo token cannot list issues or pull requests: give it the read:issue scope and re-connect it in Settings > Connections")
		}
		return fmt.Errorf("%s rejected the credentials (re-connect it in Settings > Connections)", name)
	case http.StatusUnauthorized:
		return fmt.Errorf("%s rejected the credentials (re-connect it in Settings > Connections)", name)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s rate limit reached", name)
	}
	return fmt.Errorf("%s answered %d for %s", name, status, f.key)
}

// at is f for the item a row names, or false when the row names none this Agent could open.
func (f forgeReader) at(key string) (forgeReader, bool) {
	key, ok := session.NormalizeLinkKey(f.provider, key, "")
	if !ok {
		return f, false
	}
	f.key = key
	f.fk, ok = session.ParseForgeLinkKey(f.provider, key)
	return f, ok
}

// row is a detail's fields as a list row. Checks and mergeability stay unread: the list carries
// neither, and a call per row is what decision 17 rules out. The detail reads them.
func (f forgeReader) row(d *workItemDetailOut) workItemOut {
	return workItemOut{
		Provider: f.provider, Kind: d.Kind, Key: f.key, Title: d.Title, State: d.State, URL: d.URL,
		Assignee: d.Assignee, Labels: d.Labels, Type: d.Type, LabelColors: d.LabelColors,
		Repo: d.Repo, UpdatedAt: d.UpdatedAt, CommentCount: &d.Comments,
	}
}

// wrongState reports whether a row is in another state than the query lists (opened on GitLab, open
// on Gitea, when it names none). It is left out: a forge's search index can lag behind a close.
func (q forgeListQuery) wrongState(state, unset string) bool {
	want := firstNonEmpty(q.params.Get("state"), unset)
	return want != "all" && want != state
}

// elsewhere reports whether a row is of another repository than the one the query names.
func (q forgeListQuery) elsewhere(repo string) bool {
	return q.repo != "" && !strings.EqualFold(q.repo, repo)
}

// gitlabRows also returns how many entries the answer held, readable or not, less those wrongState
// left out.
func (f forgeReader) gitlabRows(body []byte, q forgeListQuery) ([]workItemOut, int, error) {
	var list []struct {
		gitlabItem
		References struct {
			Full string `json:"full"` // group/project#N or group/project!N
		} `json:"references"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list == nil { // null is not an empty list
		return nil, 0, fmt.Errorf("GitLab answered an unreadable list for %s", f.key)
	}
	rows, n := make([]workItemOut, 0, len(list)), len(list)
	for _, it := range list {
		r, ok := f.at(q.host + "/" + it.References.Full)
		if !ok || r.fk.MR != (q.list == "merge_requests") || q.elsewhere(r.fk.Repo) || !knownState(it.State, "opened", "closed", "merged", "locked") {
			continue
		}
		if q.wrongState(it.State, "opened") {
			n--
			continue
		}
		if r.fk.MR {
			rows = append(rows, r.row(r.gitlabMRFields(it.gitlabItem)))
		} else {
			rows = append(rows, r.row(r.gitlabIssueFields(it.gitlabItem)))
		}
	}
	return rows, n, nil
}

func (f forgeReader) giteaRows(body []byte, q forgeListQuery) ([]workItemOut, int, error) {
	var list []struct {
		giteaItem
		Number     int `json:"number"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Milestone struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"milestone"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list == nil { // null is not an empty list
		return nil, 0, fmt.Errorf("Gitea / Forgejo answered an unreadable list for %s", f.key)
	}
	rows, n := make([]workItemOut, 0, len(list)), len(list)
	for _, it := range list {
		r, ok := f.at(q.host + "/" + it.Repository.FullName + "#" + strconv.Itoa(it.Number))
		pull := len(it.PullRequest) > 0 && string(it.PullRequest) != "null"
		if !ok || pull != (q.list == "pulls") || q.elsewhere(r.fk.Repo) || !knownState(it.State, "open", "closed") {
			continue
		}
		if q.wrongState(it.State, "open") {
			n--
			continue
		}
		d := r.giteaIssueFields(it.giteaItem)
		if pull {
			// The list carries a pull request's own fields one level down.
			var pr struct {
				Draft *bool `json:"draft"`
			}
			_ = json.Unmarshal(it.PullRequest, &pr)
			d.Kind, d.URL = "pr", r.page("pulls")
			d.State = forgePRState(it.State == "open", giteaDraft(pr.Draft, it.Title))
		}
		// Gitea drops a label or a milestone name it does not know from the filter, and then lists
		// items that have none of them. The comparison is exact, as Gitea's is on most databases:
		// folding case would take a page of "bug" items for a match of the unknown name "BUG".
		labels, milestones := q.params.Get("labels"), q.params.Get("milestones")
		milestoneID := it.Milestone.ID
		if q.repo == "" {
			// The search trims each filter as a whole, and takes no milestone id.
			labels, milestones, milestoneID = strings.TrimSpace(labels), strings.TrimSpace(milestones), 0
		}
		if labels != "" && !slices.ContainsFunc(strings.Split(labels, ","), func(want string) bool { return slices.Contains(d.Labels, want) }) {
			return nil, 0, fmt.Errorf("Gitea / Forgejo has no label named %q (names are case-sensitive)", labels)
		}
		if milestones != "" && !slices.ContainsFunc(strings.Split(milestones, ","), func(want string) bool {
			id, err := strconv.ParseInt(want, 10, 64)
			return want == it.Milestone.Title || err == nil && id > 0 && id == milestoneID
		}) {
			return nil, 0, fmt.Errorf("Gitea / Forgejo has no milestone named %q (names are case-sensitive)", milestones)
		}
		rows = append(rows, r.row(d))
	}
	return rows, n, nil
}
