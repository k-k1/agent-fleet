// Package enginedial is how the Control Plane talks to an engine's own URL: the upstream client,
// the health and loaded-model questions, what an external ComfyUI has on disk, and the short
// memories that keep a switched-off machine from being asked on every request.
//
// It never starts anything. What an unanswered call means for a row is the caller's to decide.
package enginedial

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
)

// Target is one engine as a caller dials it: its row, and the bearer it is asked with ("" = none).
type Target struct {
	Def    engine.Def
	APIKey string
}

// Client is the upstream client. No timeout at all, and that is deliberate: a
// generation legitimately runs for many minutes, and the bound that matters (the wake
// timeout, and the caller hanging up) is carried on the context instead. Only the connection
// phase is bounded.
var Client = &http.Client{
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       90 * time.Second,
		// The engine is one task behind one Cloud Map name; more than a handful of idle
		// connections to it is pointless.
		MaxIdleConnsPerHost: 4,
	},
	CheckRedirect: checkRedirect,
}

// originPinKey marks an upstream request whose redirects must stay on the URL's own origin.
type originPinKey struct{}

// errRedirectOffOrigin is the refusal checkRedirect answers for such a request.
var errRedirectOffOrigin = errors.New("the engine answered with a redirect to another origin, which is not followed for a URL set in the admin panel")

// Do sends one upstream request to t. For the admin panel's row it pins redirects to the
// URL's origin: net/http copies Authorization onto a redirect to the same host name on another
// port (and onto a subdomain), so a 302 from the saved URL would hand the panel's key to a
// machine nobody saved. Other rows keep net/http's own redirect rules.
func Do(t Target, req *http.Request) (*http.Response, error) {
	if t.Def.Origin == engine.OriginPanel {
		req = req.WithContext(context.WithValue(req.Context(), originPinKey{}, true))
	}
	return Client.Do(req)
}

// checkRedirect is Client's redirect policy: net/http's default (stop after 10), and
// for a pinned request no hop off the first request's scheme, host and effective port.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if pinned, _ := req.Context().Value(originPinKey{}).(bool); pinned && !sameOrigin(req.URL, via[0].URL) {
		return errRedirectOffOrigin
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}
