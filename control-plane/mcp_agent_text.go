// The plain CP→Agent HTTP helper. Its error is agentsession.HTTPError, a type every family can
// name: callers read the status and body back with errors.As, which would compile and never match
// if two packages each had their own.

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// agentText performs an authenticated CP→Agent request and returns the body as
// text (the Agent already returns JSON; we pass it through to the model).
func agentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (string, error) {
	text, _, err := agentTextWhole(ctx, rt, method, path, body)
	return text, err
}

// agentTextMax is how much of a body agentText reads.
const agentTextMax = 1 << 20

// agentTextWhole is agentText that also says whether the body arrived to its end. What was read of
// one that was cut off may still parse. One that fills agentTextMax counts as cut off: nothing
// tells whether more followed.
func agentTextWhole(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (text string, whole bool, err error) {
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
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("workspace agent unreachable (is the workspace running?)")
	}
	defer resp.Body.Close()
	b, readErr := io.ReadAll(io.LimitReader(resp.Body, agentTextMax))
	if resp.StatusCode >= 400 {
		return "", false, &agentsession.HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	return string(b), readErr == nil && len(b) < agentTextMax, nil
}
