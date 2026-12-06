package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// watchJiraGet is the Jira watch source's read: one GET of the member's Jira site through the
// connection the jira wrapper uses (jirax renews an expired OAuth token and persists it), never
// re-sent, because the source charges each request to its own budget. An error that is not an
// HTTP status is worded here, never forwarded: the renewal path returns the refresh bridge's
// answer or an internal URL as plain text, and a watch error reaches the session.
func watchJiraGet(ctx context.Context, path string) (watch.JiraAnswer, error) {
	if err := ctx.Err(); err != nil {
		return watch.JiraAnswer{}, err
	}
	s, err := secrets.Load()
	if err != nil {
		return watch.JiraAnswer{}, errors.New("the Jira connection could not be read")
	}
	c := s.Jira
	if !jirax.Connected(c) {
		return watch.JiraAnswer{}, watch.ErrJiraNotConnected
	}
	host := jiraSiteHost(c.Site)
	if host == "" {
		return watch.JiraAnswer{}, watch.ErrJiraNotConnected
	}
	a, err := jirax.GetOnce(ctx, c, jirax.APIBase(c)+path)
	out, err := jiraWatchAnswer(ctx, a, err)
	out.Host = host
	return out, err
}

// jiraWatchAnswer keeps the body of a 200 only and a fixed text of a failed read: neither Jira's
// error body nor the renewal path's text may reach a watch error.
func jiraWatchAnswer(ctx context.Context, a jirax.OnceAnswer, err error) (watch.JiraAnswer, error) {
	out := watch.JiraAnswer{Status: a.Status, RetryAfter: a.RetryAfter, Sent: a.Sent}
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, errors.New("could not reach Jira or renew its authorization (re-connect Jira if this persists)")
	}
	if a.Status == http.StatusOK {
		out.Body = a.Body
	}
	return out, nil
}

// jiraSiteHost is the lower-case host of the connection's site URL, "" when it has none.
func jiraSiteHost(site string) string {
	u, err := url.Parse(strings.TrimSpace(site))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}
