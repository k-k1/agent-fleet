package bootinstall

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// ErrEgressRefused marks a download the egress proxy refused (HTTP 403 to the CONNECT), which
// only happens where egress is enforced and the host is not on the allowlist. It is its own
// class because only an admin can fix it, and the member must be told which host to ask for
// instead of being sent to retry.
var ErrEgressRefused = errors.New("egress policy refused the connection")

// egressRefusedError carries the host the proxy refused, for the log line and the error text.
type egressRefusedError struct{ host string }

func (e egressRefusedError) Error() string {
	return fmt.Sprintf("%v: add %s to the egress allowlist", ErrEgressRefused, e.host)
}

func (e egressRefusedError) Is(target error) bool { return target == ErrEgressRefused }

// egressTransport is the default transport with a hook that turns the proxy's 403 to CONNECT
// into egressRefusedError. A 403 from the origin never reaches the hook (it answers inside
// the tunnel), so the hook cannot mistake a missing object for a policy refusal. Without it
// the refusal is a transport error that names no host.
func egressTransport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, req *http.Request, res *http.Response) error {
		if res.StatusCode == http.StatusForbidden {
			return egressRefusedError{host: req.URL.Hostname()}
		}
		return nil
	}
	return t
}

// EgressHost returns the host the proxy refused in err, "" when err is not an egress refusal.
func EgressHost(err error) string {
	var e egressRefusedError
	if errors.As(err, &e) {
		return e.host
	}
	return ""
}
