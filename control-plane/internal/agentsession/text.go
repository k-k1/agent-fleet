package agentsession

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// Text performs an authenticated CP→Agent request and returns the body as
// text (the Agent already returns JSON). client has to be the Control
// Plane's Agent client. A refusal is an *HTTPError.
func Text(ctx context.Context, client *http.Client, rt runtime.Runtime, method, path string, body []byte) (string, error) {
	text, _, err := TextWhole(ctx, client, rt, method, path, body)
	return text, err
}

// textMax is how much of a body Text reads.
const textMax = 1 << 20

// TextWhole is Text that also says whether the body arrived to its end. What was read of
// one that was cut off may still parse. One that fills textMax counts as cut off: nothing
// tells whether more followed.
func TextWhole(ctx context.Context, client *http.Client, rt runtime.Runtime, method, path string, body []byte) (text string, whole bool, err error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rt.Endpoint()+path, r)
	if err != nil {
		return "", false, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("workspace agent unreachable (is the workspace running?)")
	}
	defer resp.Body.Close()
	b, readErr := io.ReadAll(io.LimitReader(resp.Body, textMax))
	if resp.StatusCode >= 400 {
		return "", false, &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	return string(b), readErr == nil && len(b) < textMax, nil
}
