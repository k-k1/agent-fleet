package teamsx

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

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	graphMaxBody = 16 << 20
	// graphAttempts counts the first request too.
	graphAttempts    = 4
	graphDefaultWait = 2 * time.Second
)

// A var so a test can stand in for Microsoft.
var graphBase = "https://graph.microsoft.com/v1.0"

var graphClient = redirectpolicy.Client(20 * time.Second)

// GraphError is a refusal by Microsoft Graph.
type GraphError struct {
	Status int
	Code   string
}

func (e *GraphError) Error() string { return fmt.Sprintf("Microsoft Graph: %d %s", e.Status, e.Code) }

// errUnreachable marks a request that got no answer.
var errUnreachable = errors.New("Microsoft Graph could not be reached")

// graph reads Microsoft Graph as the member, with one access token.
type graph struct{ grant secrets.TeamsGrant }

func newGraph(ctx context.Context) (*graph, error) {
	g, err := Token(ctx)
	if err != nil {
		return nil, err
	}
	return &graph{g}, nil
}

// get reads base+path, waiting out throttling for as long as ctx allows.
func (g *graph) get(ctx context.Context, path string, out any) error {
	return g.getURL(ctx, graphBase+path, out)
}

// query sends a question Graph takes as a POST. It may be repeated, so it must not change anything.
func (g *graph) query(ctx context.Context, path string, body []byte, out any) error {
	return g.ask(ctx, http.MethodPost, graphBase+path, body, out)
}

func (g *graph) getURL(ctx context.Context, u string, out any) error {
	return g.ask(ctx, http.MethodGet, u, nil, out)
}

func (g *graph) ask(ctx context.Context, method, u string, body []byte, out any) error {
	for attempt := 1; ; attempt++ {
		wait, err := g.once(ctx, method, u, body, out)
		if err == nil || wait == 0 || attempt == graphAttempts {
			return err
		}
		if end, ok := ctx.Deadline(); ok && time.Until(end) <= wait {
			return err
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

// once sends one request. A wait above zero says the refusal is temporary and when to ask again.
func (g *graph) once(ctx context.Context, method, u string, body []byte, out any) (wait time.Duration, _ error) {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+g.grant.AccessToken)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := graphClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, graphMaxBody+1))
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			wait = graphDefaultWait
			if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
				wait = time.Duration(min(n, 3600)) * time.Second
			}
		}
		return wait, &GraphError{Status: resp.StatusCode, Code: clip(e.Error.Code, 100)}
	}
	if len(b) > graphMaxBody {
		return 0, errors.New("Microsoft Graph: the answer is too large")
	}
	if err := json.Unmarshal(b, out); err != nil {
		return 0, errors.New("Microsoft Graph: the answer is not valid JSON")
	}
	return 0, nil
}

type page[T any] struct {
	Value []T    `json:"value"`
	Next  string `json:"@odata.nextLink"`
}

// collect follows the pages from path until max items are held. more is true when something was
// left unread; an error comes with what was read before it.
func collect[T any](ctx context.Context, g *graph, path string, max int) (items []T, more bool, _ error) {
	for u := graphBase + path; ; {
		var p page[T]
		if err := g.getURL(ctx, u, &p); err != nil {
			return items, true, err
		}
		items = append(items, p.Value...)
		if len(items) >= max {
			return items[:max], len(items) > max || p.Next != "", nil
		}
		if p.Next == "" {
			return items, false, nil
		}
		// The token goes with the next request, so the link must not leave Graph. A link to the page
		// just read would never end.
		if p.Next == u || !onGraph(p.Next) {
			return items, true, errors.New("Microsoft Graph: the link to the next page is not usable")
		}
		u = p.Next
	}
}

func onGraph(raw string) bool {
	u, err := url.Parse(raw)
	base, berr := url.Parse(graphBase)
	return err == nil && berr == nil && u.User == nil &&
		redirectpolicy.Origin(u) == redirectpolicy.Origin(base) &&
		strings.HasPrefix(u.EscapedPath(), base.EscapedPath()+"/")
}

// clip cuts s to at most n bytes without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
