package jirax

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// jiraOutageHint adds, after a helper's own error, one line naming the status watch that waits for
// Jira Cloud to recover (ADR 0133), when the connection's site answered status with a 5xx. It is
// a hint only: nothing creates the watch. A site that is not under atlassian.net may be
// self-hosted, which has no public status page, so it gets none. The status is the last
// attempt's: jiraDo re-sends GET, PUT and DELETE on a 5xx and never a POST.
func jiraOutageHint(w io.Writer, c *secrets.JiraCreds, status int) {
	if status < 500 || status > 599 || c == nil || !watch.JiraCloudHost(jiraSiteHost(c.Site)) {
		return
	}
	fmt.Fprintf(w, "agent-fleet: Jira answered %d (%s)\n", status, watch.StatusHint("jira"))
}

// jiraOutageHintFor is jiraOutageHint for an error that carries Jira's answer (*HTTPError).
func jiraOutageHintFor(w io.Writer, c *secrets.JiraCreds, err error) {
	var he *HTTPError
	if errors.As(err, &he) {
		jiraOutageHint(w, c, he.Code)
	}
}

// jiraSiteHost is the lower-case host of a site URL, "" when it is not an http(s) URL with one.
func jiraSiteHost(site string) string {
	u, err := url.Parse(strings.TrimSpace(site))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}
