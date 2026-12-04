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
// connection the jira wrapper uses (jirax renews an expired OAuth token and persists it). An
// error that is not an HTTP status is worded here, never forwarded: the renewal path returns the
// refresh bridge's answer or an internal URL as plain text, and a watch error reaches the session.
func watchJiraGet(ctx context.Context, path string) (string, []byte, int, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, 0, err
	}
	s, err := secrets.Load()
	if err != nil {
		return "", nil, 0, errors.New("the Jira connection could not be read")
	}
	c := s.Jira
	if !jirax.Connected(c) {
		return "", nil, 0, watch.ErrJiraNotConnected
	}
	host := jiraSiteHost(c.Site)
	if host == "" {
		return "", nil, 0, watch.ErrJiraNotConnected
	}
	body, status, err := jiraWatchAnswer(jirax.Get(c, jirax.APIBase(c)+path))
	return host, body, status, err
}

// jiraWatchAnswer keeps only the status of a refused read and only a fixed text of a failed one:
// neither Jira's error body nor the renewal path's text may reach a watch error.
func jiraWatchAnswer(body []byte, err error) ([]byte, int, error) {
	var he *jirax.HTTPError
	if errors.As(err, &he) {
		return nil, he.Code, nil
	}
	if err != nil {
		return nil, 0, errors.New("could not reach Jira or renew its authorization (re-connect Jira if this persists)")
	}
	return body, http.StatusOK, nil
}

// jiraSiteHost is the lower-case host of the connection's site URL, "" when it has none.
func jiraSiteHost(site string) string {
	u, err := url.Parse(strings.TrimSpace(site))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}
