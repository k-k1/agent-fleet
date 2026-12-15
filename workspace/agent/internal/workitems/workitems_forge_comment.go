package workitems

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The report-back comment on a GitLab or Gitea / Forgejo item (#6297), under the same human gate
// as the other trackers' (workitems_comment.go). It is sent once and never retried: a timeout after
// the forge accepted it would post it twice.

// errForgeMoved refuses a comment whose host is served by another connection than the one the
// member read the item from.
var errForgeMoved = errors.New("connection changed")

// forgeCommentOut is the success body, the same {url} the other providers answer.
type forgeCommentOut struct {
	URL string `json:"url"`
}

func handleForgeComment(w http.ResponseWriter, r *http.Request, provider, key, body, shown string) {
	page, err := forgePostComment(r.Context(), provider, key, body, shown)
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, forgeCommentOut{URL: page})
	case errors.Is(err, errForgeNotConnected):
		httpx.WriteErr(w, http.StatusBadRequest, "not_connected", err.Error())
	case errors.Is(err, errForgeMoved):
		httpx.WriteErr(w, http.StatusConflict, "connection_changed", err.Error())
	default:
		httpx.WriteErr(w, http.StatusBadGateway, "provider_error", err.Error())
	}
}

// forgePostComment posts body on the item key names and returns the comment's page. shown is the
// item's page on the panel the draft was opened from. A key carries the host but not the sub-path,
// so after the host's connection was replaced the same key can name another server's item; the
// comment goes out only while the connection still serves that very page.
func forgePostComment(ctx context.Context, provider, key, body, shown string) (string, error) {
	f, err := newForgeReader(provider, key)
	if err != nil {
		return "", err
	}
	page := f.servedPage(shown)
	if page == "" {
		return "", fmt.Errorf("%w: the %s connection at %s no longer serves the page this draft was opened from, so nothing was posted", errForgeMoved, forgeName(provider), f.fk.Host)
	}
	path, anchor := f.commentPath(f.fk.Number), "#issuecomment-"
	if provider == session.LinkGitLab {
		anchor, body = "#note_", gitlabLiteralText(body)
	}
	payload, _ := json.Marshal(map[string]string{"body": body})
	status, raw, err := f.do(ctx, http.MethodPost, path, payload)
	// 201 is the comment's creation whatever can be read of its body.
	if status == http.StatusCreated {
		var out struct {
			ID int64 `json:"id"`
		}
		if json.Unmarshal(raw, &out) == nil && out.ID > 0 {
			return page + anchor + strconv.FormatInt(out.ID, 10), nil
		}
		return page, nil
	}
	var none *forgeNoAnswer
	if errors.As(err, &none) || status >= 500 {
		if err == nil {
			err = fmt.Errorf("%s answered %d for %s", forgeName(provider), status, f.key)
		}
		return "", fmt.Errorf("%w; the comment may have been posted all the same, so check the page before posting again", err)
	}
	if err != nil {
		return "", err
	}
	return "", f.commentRefusal(status)
}

// commentRefusal words a refused comment. The forge's own body is never forwarded (forgeReader.get).
func (f forgeReader) commentRefusal(status int) error {
	name := forgeName(f.provider)
	switch status {
	case http.StatusUnauthorized:
		return fmt.Errorf("%s rejected the credentials (re-connect it in Settings > Connections)", name)
	case http.StatusForbidden:
		scope := "api"
		if f.provider == session.LinkGitea {
			scope = "write:issue"
		}
		return fmt.Errorf("%s refused the comment (403): the token may lack the %s scope, or the account may not comment on %s", name, scope, f.key)
	case http.StatusNotFound, http.StatusGone:
		return fmt.Errorf("%s has no %s visible to this connection", name, f.key)
	case http.StatusLocked:
		return fmt.Errorf("%s refused the comment: %s is locked or its repository is archived", name, f.key)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s rate limit reached", name)
	}
	return fmt.Errorf("%s answered %d to the comment on %s", name, status, f.key)
}

// servedPage is the item's page under this connection when shown names it, else "". Gitea has a page
// per kind and either names the number.
func (f forgeReader) servedPage(shown string) string {
	segments := []string{"issues", "pulls"}
	if f.provider == session.LinkGitLab {
		segments = []string{"-/issues"}
		if f.fk.MR {
			segments = []string{"-/merge_requests"}
		}
	}
	for _, seg := range segments {
		if p := f.page(seg); sameForgePage(shown, p) {
			return p
		}
	}
	return ""
}

// sameForgePage compares two page URLs as a browser spells them: the Console rebuilds the page it
// was given, which lower-cases the host and writes the port as a number (":08443" as ":8443").
func sameForgePage(a, b string) bool {
	u, err := url.Parse(a)
	if err != nil {
		return false
	}
	v, err := url.Parse(b)
	if err != nil {
		return false
	}
	port := func(u *url.URL) int {
		if u.Port() == "" {
			return 443
		}
		n, _ := strconv.Atoi(u.Port())
		return n
	}
	return u.Scheme == "https" && v.Scheme == "https" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		strings.EqualFold(u.Hostname(), v.Hostname()) && port(u) == port(v) && u.EscapedPath() == v.EscapedPath()
}

// commentPath is where a comment on item number is posted. Gitea keeps a pull request's under its
// issue number too.
func (f forgeReader) commentPath(number int) string {
	n := strconv.Itoa(number)
	if f.provider == session.LinkGitLab {
		if f.fk.MR {
			return f.gitlabProject() + "/merge_requests/" + n + "/notes"
		}
		return f.gitlabProject() + "/issues/" + n + "/notes"
	}
	return f.giteaRepo() + "/issues/" + n + "/comments"
}

// gitlabQuickAction is a line GitLab would run as a quick action ("/close", "/merge", "/assign @x")
// instead of posting it.
var gitlabQuickAction = regexp.MustCompile(`(?m)^/([A-Za-z0-9_]+(?:\s|$))`)

// gitlabLiteralText makes every quick action line plain text: this comment changes no state, merges
// nothing and assigns nobody (ADR 0061 decision 6), and a draft can hold text pasted from anywhere.
// "\/" is a Markdown escape that renders as "/". Carriage returns go first, since GitLab drops them
// before it looks for line starts. A path with a second slash is not a command and is left alone.
func gitlabLiteralText(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	return gitlabQuickAction.ReplaceAllString(body, `\/$1`)
}

// --- may this token comment? ----------------------------------------------------

// forgeScopeTimeout bounds the scope check: the panel's answer waits for it, and a slow one costs
// the panel its comment button, not its answer.
const forgeScopeTimeout = 5 * time.Second

// forgeCommentScope remembers the connections (by gitx.ForgeConn.Fingerprint, which moves with the
// token) whose token holds the scope. Neither forge lets a token's scopes be edited. Only a yes is
// kept: a refusal can also come from something in front of the forge.
var forgeCommentScope sync.Map // fingerprint -> struct{}

// canComment reports whether the connection's token is known to hold the scope a comment needs. The
// scopes the connection asks for do not include it, so "unknown" is false: a button the forge
// always refuses must not be drawn. Called after the item was read, so its repository is visible.
func (f forgeReader) canComment(ctx context.Context) bool {
	fp := f.c.Fingerprint
	if _, ok := forgeCommentScope.Load(fp); ok && fp != "" {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, forgeScopeTimeout)
	defer cancel()
	ok := false
	if f.provider == session.LinkGitLab {
		ok = f.gitlabTokenWrites(ctx)
	} else {
		ok = f.giteaTokenComments(ctx)
	}
	if ok && fp != "" {
		forgeCommentScope.Store(fp, struct{}{})
	}
	return ok
}

func (f forgeReader) gitlabTokenWrites(ctx context.Context) bool {
	status, body, err := f.do(ctx, http.MethodGet, "/personal_access_tokens/self", nil)
	if err != nil || status != http.StatusOK {
		return false
	}
	var tok struct {
		Scopes []string `json:"scopes"`
	}
	if json.Unmarshal(body, &tok) != nil {
		return false
	}
	for _, s := range tok.Scopes {
		if s == "api" {
			return true
		}
	}
	return false
}

// giteaTokenComments asks with a comment that cannot be created: Gitea has no read of a token's own
// scopes. The body is missing and no item is numbered 0, and Gitea checks the scope before either
// (measured on 28.4: 403 without write:issue, 422 "[Body]: Required" with it), so only the 422
// says yes.
func (f forgeReader) giteaTokenComments(ctx context.Context) bool {
	status, _, err := f.do(ctx, http.MethodPost, f.commentPath(0), []byte("{}"))
	return err == nil && status == http.StatusUnprocessableEntity
}
