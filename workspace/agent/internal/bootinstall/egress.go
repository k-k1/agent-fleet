package bootinstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrEgressRefused marks a download the Fleet egress proxy refused because the host is not on
// the allowlist. It is its own class because only an admin can fix it, and the member must be
// told which host to ask for instead of being sent to retry.
var ErrEgressRefused = errors.New("egress policy refused the connection")

// egressDeniedBody is what the Fleet proxy writes with its 403 when the allowlist refuses a
// host (control-plane/internal/egresssrv/proxy.go, pinned by TestEgressProxyDenialBodyIsTheAgentsMarker).
// It is matched whole, so another proxy whose own reason merely starts with these words is not
// taken for the Fleet's.
// The status alone is not enough: the same proxy answers 403 for a destination that resolves
// to an internal address, which adding the host to the allowlist does not fix, and any other
// proxy in front of the workspace may use 403 for its own reasons.
const egressDeniedBody = "egress blocked by policy"

// egressBodyWait bounds how long the hook waits for the 403's body. The hook runs inside the
// transport's dial, after the CONNECT timeout has stopped applying, so a proxy that sends the
// headers and then stalls would otherwise hold the install for the client's whole timeout on
// every attempt. A var so a test can shorten it.
var egressBodyWait = 2 * time.Second

// egressRefusedError carries the host the proxy refused, for the log line and the error text.
type egressRefusedError struct{ host string }

func (e egressRefusedError) Error() string {
	return fmt.Sprintf("%v: add %s to the egress allowlist", ErrEgressRefused, e.host)
}

func (e egressRefusedError) Is(target error) bool { return target == ErrEgressRefused }

// egressTransport is the default transport with a hook that turns the Fleet proxy's allowlist
// refusal of a CONNECT into egressRefusedError. A 403 from the origin never reaches the hook
// (it answers inside the tunnel), and any other CONNECT failure stays the plain transport
// error, so it is still recorded as "network". Without the hook the refusal is a transport
// error that names no host.
func egressTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.OnProxyConnectResponse = func(ctx context.Context, _ *url.URL, req *http.Request, res *http.Response) error {
		if res.StatusCode != http.StatusForbidden || res.Body == nil {
			return nil
		}
		// Read in a goroutine: returning nil makes the transport close the connection, which is
		// what ends a read that is still waiting.
		got := make(chan string, 1)
		go func() {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 256))
			got <- string(b)
		}()
		select {
		case body := <-got:
			if strings.TrimSpace(body) == egressDeniedBody {
				return egressRefusedError{host: connectHost(req)}
			}
		case <-time.After(egressBodyWait):
		case <-ctx.Done():
		}
		return nil
	}
	return t
}

// connectHost is the destination of a CONNECT request. The transport builds that request with
// the target in Host ("host:443") and an opaque URL, so URL.Hostname() is empty.
func connectHost(req *http.Request) string {
	if h, _, err := net.SplitHostPort(req.Host); err == nil {
		return h
	}
	return req.Host
}

// EgressHost returns the host the proxy refused in err, "" when err is not an egress refusal.
func EgressHost(err error) string {
	var e egressRefusedError
	if errors.As(err, &e) {
		return e.host
	}
	return ""
}

// egressProbeTimeout (a var so a test can shorten it) bounds one RefusedHost call across all its URLs: a refusal is answered at
// the CONNECT, so a probe that takes longer is not going to learn anything, and the caller is
// waiting to report a failure.
var egressProbeTimeout = 10 * time.Second

// egressProbeMaxRedirects is the redirect limit of a probe; the same as net/http's default.
const egressProbeMaxRedirects = 10

// RefusedHost says which host the Fleet egress proxy refuses on the way to the first of urls
// that it refuses (the URL's own host, or a redirect hop such as cdn.playwright.dev to
// storage.googleapis.com), "" when nothing is refused or the failure is some other. It is for an
// installer that downloads with curl, which reports a refused CONNECT as a bare exit status and
// cannot tell an allowlist refusal from any other 403: call it after the download has failed,
// not before. One deadline covers all the urls, and a URL that would not go through a proxy is
// skipped: with no proxy there is no refusal to find.
func RefusedHost(ctx context.Context, urls []string) string {
	return refusedHost(ctx, egressTransport(), urls)
}

func refusedHost(ctx context.Context, tr *http.Transport, urls []string) string {
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, egressProbeTimeout)
	defer cancel()
	client := &http.Client{
		Transport: tr,
		// Like the installers' curl (--proto-redir =https): never follow a hop onto plain HTTP.
		// A hop the proxy would not carry (NO_PROXY) is not followed either: the probe only
		// ever talks to the proxy.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || !viaProxy(tr, req) {
				return http.ErrUseLastResponse
			}
			if len(via) >= egressProbeMaxRedirects {
				return errors.New("stopped after too many redirects")
			}
			return nil
		},
	}
	for _, u := range urls {
		// HEAD: a tunnel that opens is all the probe needs, and it moves no body.
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
		if err != nil || req.URL.Scheme != "https" {
			continue
		}
		if !viaProxy(tr, req) {
			continue
		}
		res, err := client.Do(req)
		if err != nil {
			if h := EgressHost(err); h != "" {
				return h
			}
			continue
		}
		res.Body.Close()
	}
	return ""
}

// viaProxy reports whether tr would send req through a proxy. With none (no proxy configured, or
// the host excluded by NO_PROXY) there is no refusal to find, and the probe must not dial.
func viaProxy(tr *http.Transport, req *http.Request) bool {
	if tr.Proxy == nil {
		return false
	}
	p, err := tr.Proxy(req)
	return err == nil && p != nil
}
