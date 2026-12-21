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
)

// ErrEgressRefused marks a download the Fleet egress proxy refused because the host is not on
// the allowlist. It is its own class because only an admin can fix it, and the member must be
// told which host to ask for instead of being sent to retry.
var ErrEgressRefused = errors.New("egress policy refused the connection")

// egressDeniedBody is what the Fleet proxy writes with its 403 when the allowlist refuses a
// host (control-plane/egress_proxy.go, pinned by TestEgressProxyDenialBodyIsTheAgentsMarker).
// The status alone is not enough: the same proxy answers 403 for a destination that resolves
// to an internal address, which adding the host to the allowlist does not fix, and any other
// proxy in front of the workspace may use 403 for its own reasons.
const egressDeniedBody = "egress blocked by policy"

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
func egressTransport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, req *http.Request, res *http.Response) error {
		if res.StatusCode != http.StatusForbidden || res.Body == nil {
			return nil
		}
		b, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		if !strings.HasPrefix(strings.TrimSpace(string(b)), egressDeniedBody) {
			return nil
		}
		return egressRefusedError{host: connectHost(req)}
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
