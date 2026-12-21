// Package mcpcatalog reads the official MCP Registry and mcporigin's verdicts, and maps a
// verdict to the badge af shows (ADR 0150, phase 2). It is a library: nothing here stores,
// routes or decides an add on its own.
//
// Every fetch goes through fetcher, which holds the guard of ADR 0150 decision 1: https only,
// a public address checked at dial time, no redirect followed, URL-encoded paths and queries,
// a deadline per request and a cap on the response size. The client only ever fetches its own
// base URL's endpoints; a URL found in the data (a remote, a websiteUrl, an issuer, a cursor)
// is never fetched.
package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
)

const (
	// DefaultTimeout bounds one request, connection and body included.
	DefaultTimeout = 10 * time.Second
	// DefaultMaxBytes caps one response body. The largest file read is a by-name shard,
	// about 300 KiB on 2026-12-08 (mcporigin SPEC, Lookup); a Registry search page of 100
	// full server.json entries stays well below it.
	DefaultMaxBytes = 4 << 20
)

var (
	// ErrNotFound is a 404 from the endpoint: the name, version or file does not exist.
	ErrNotFound = errors.New("mcpcatalog: not found")
	// ErrRedirect is any 3xx. Redirects are never followed (the target would be a URL the
	// client did not choose).
	ErrRedirect = errors.New("mcpcatalog: redirect refused")
	// ErrTooLarge is a body longer than the cap. The body is discarded, never truncated
	// into a partial answer.
	ErrTooLarge = errors.New("mcpcatalog: response exceeds the size cap")
	// ErrMalformed is a body that is not the JSON the endpoint promises, or that fails
	// validation.
	ErrMalformed = errors.New("mcpcatalog: malformed response")
)

// StatusError is an HTTP status other than 200, 404 or 3xx.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("mcpcatalog: HTTP %d", e.Code) }

// fetcher performs guarded GETs against one base URL.
type fetcher struct {
	base     *url.URL
	hc       *http.Client
	timeout  time.Duration
	maxBytes int64
}

// newFetcher validates base and builds a fetcher on the public-only client.
func newFetcher(base string) (*fetcher, error) {
	u, err := parseBase(base)
	if err != nil {
		return nil, err
	}
	return newFetcherWith(u, egressallow.NewStrictPublicOnlyClient(DefaultTimeout)), nil
}

// newFetcherWith is the constructor tests use to aim the fetcher at an httptest server. The
// redirect refusal is installed here on a copy of hc, so it holds whatever client is given.
func newFetcherWith(base *url.URL, hc *http.Client) *fetcher {
	c := *hc
	// The deadline of a request is the context's (open): a Client.Timeout shorter than a
	// caller's own would cut it, as it would a 60 s read of changes.json at 10 s.
	c.Timeout = 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &fetcher{base: base, hc: &c, timeout: DefaultTimeout, maxBytes: DefaultMaxBytes}
}

// parseBase accepts an https URL with a host and an optional path, nothing else: no
// userinfo, query or fragment, which a pasted URL could otherwise smuggle into every request.
func parseBase(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(s, "/"))
	if err != nil {
		return nil, fmt.Errorf("mcpcatalog: base URL: %w", err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("mcpcatalog: base URL must be https: %q", s)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("mcpcatalog: base URL must be scheme, host and path only: %q", s)
	}
	return u, nil
}

// endpoint is base plus the given path segments, each escaped with url.PathEscape, so a
// name holding "/" stays one segment ("com.notion%2Fmcp") and nothing in a segment can
// change the host or add a query. A proxy or server may decode the path and then resolve
// dot segments ("..%2F..%2Fadmin" becomes "../../admin"), which moves the request off the
// endpoint, so an empty segment and any segment with a "." or ".." component between "/"
// or a backslash are refused.
func (f *fetcher) endpoint(query url.Values, segments ...string) (*url.URL, error) {
	raw := f.base.EscapedPath()
	plain := f.base.Path
	for _, s := range segments {
		if !safeSegment(s) {
			return nil, fmt.Errorf("mcpcatalog: %q is not a path segment", s)
		}
		raw += "/" + url.PathEscape(s)
		plain += "/" + s
	}
	return &url.URL{
		Scheme:   f.base.Scheme,
		Host:     f.base.Host,
		Path:     plain,
		RawPath:  raw,
		RawQuery: query.Encode(),
	}, nil
}

func safeSegment(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		if c == "." || c == ".." {
			return false
		}
	}
	return true
}

// get builds the endpoint and fetches it.
func (f *fetcher) get(ctx context.Context, query url.Values, v any, segments ...string) error {
	u, err := f.endpoint(query, segments...)
	if err != nil {
		return err
	}
	return f.getJSON(ctx, u, v)
}

// getJSON fetches u and decodes a 200 body into v.
func (f *fetcher) getJSON(ctx context.Context, u *url.URL, v any) error {
	body, err := f.getBytes(ctx, u, false)
	if err != nil {
		return err
	}
	return decodeJSON(body, v)
}

func (f *fetcher) getBytes(ctx context.Context, u *url.URL, noCache bool) ([]byte, error) {
	resp, cancel, err := f.open(ctx, u, noCache, f.timeout)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, f.maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > f.maxBytes {
		return nil, ErrTooLarge
	}
	return body, nil
}

// open sends the guarded GET and returns the 200 response, its body unread. cancel ends the
// request's deadline and is the caller's to call once the body is read or abandoned.
func (f *fetcher) open(ctx context.Context, u *url.URL, noCache bool, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	if u.Scheme != f.base.Scheme || u.Host != f.base.Host {
		// endpoint never builds such a URL; this keeps a future caller from passing one.
		return nil, nil, fmt.Errorf("mcpcatalog: refusing to fetch outside %s", f.base.Host)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if noCache {
		req.Header.Set("Cache-Control", "no-cache")
	}
	resp, err := f.hc.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return resp, cancel, nil
	case resp.StatusCode == http.StatusNotFound:
		err = ErrNotFound
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		err = ErrRedirect
	default:
		err = &StatusError{Code: resp.StatusCode}
	}
	resp.Body.Close()
	cancel()
	return nil, nil, err
}

func decodeJSON(body []byte, v any) error {
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return nil
}
