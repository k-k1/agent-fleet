package jirax

import (
	"context"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// OnceAnswer is what GetOnce got.
type OnceAnswer struct {
	Body   []byte
	Status int
	// RetryAfter is the wait a 429 or 503 named, 0 when none.
	RetryAfter time.Duration
	// Sent counts the requests that left this host: 2 when a 401 made it renew the token and ask
	// again, 0 when none did.
	Sent int
}

// jiraOnceClient follows no redirect: a hop is a request the caller's budget never reserved, and
// no Jira Cloud call needs one (see jiraHTTPClient). The 3xx comes back as the answer.
var jiraOnceClient = &http.Client{
	Timeout:       jiraHTTPClient.Timeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// GetOnce is Get for a caller that keeps its own request budget and retries on its own schedule
// (the watch engine's Jira source): one attempt, no re-send on a 429, a 5xx or a transport error,
// and ctx cuts the request. An expired OAuth token is renewed first, and a 401 renews it and asks
// once more, as Get does; the renewal is not cut by ctx (the grant spends the old refresh token,
// so its answer must be saved). The error never quotes the transport error's text.
func GetOnce(ctx context.Context, c *secrets.JiraCreds, u string) (OnceAnswer, error) {
	var a OnceAnswer
	if err := ctx.Err(); err != nil {
		return a, err
	}
	if err := EnsureFresh(c); err != nil {
		return a, err
	}
	if err := ctx.Err(); err != nil {
		return a, err
	}
	body, status, hdr, err := onceStatus(jiraOnceCtx(ctx, jiraOnceClient, c, http.MethodGet, u, nil, true))
	a.Sent = 1
	if err == nil && status == http.StatusUnauthorized && c.AuthKind == "oauth" && ctx.Err() == nil {
		if RefreshNow(c) == nil && ctx.Err() == nil {
			body, status, hdr, err = onceStatus(jiraOnceCtx(ctx, jiraOnceClient, c, http.MethodGet, u, nil, true))
			a.Sent = 2
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return a, ctx.Err()
		}
		return a, jiraTransportError(err)
	}
	a.Body, a.Status = body, status
	if hdr != nil {
		a.RetryAfter = jiraRetryAfter(hdr)
	}
	return a, nil
}

// onceStatus keeps a refusal whose body was cut: the status and headers are what the caller acts
// on (a 429's Retry-After above all), and only a 200's body is ever read.
func onceStatus(body []byte, status int, hdr http.Header, err error) ([]byte, int, http.Header, error) {
	if err != nil && status != 0 && status != http.StatusOK {
		return nil, status, hdr, nil
	}
	return body, status, hdr, err
}
