// Package agentsignin is what the sign-ins that end in a member's Workspace share: registered MCP
// servers (ADR 0119) and Microsoft Teams (ADR 0154). The Control Plane mints the state and takes the
// browser's callback; the verifier and the grant stay in the Agent.
package agentsignin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// StateTTL is how long a started sign-in may take.
	StateTTL = 10 * time.Minute
	// agentTimeout bounds the Agent calls: the callback holds the member's tab, and the code
	// exchange reaches an authorization server through the workspace's egress.
	agentTimeout = 60 * time.Second
	// AbandonTimeout bounds the best-effort cleanup call, which runs while the member's browser
	// waits for the redirect.
	AbandonTimeout = 5 * time.Second
	// MaxCallbackParam bounds what a callback takes from the address bar.
	MaxCallbackParam = 4096
	// TeamsServerID marks a Teams sign-in in the MCP sign-in state table. The colon keeps it out of
	// the ids a registered MCP server can have, so none can share it.
	TeamsServerID = ":teams"
)

// Workspace is the member's workspace a sign-in belongs to.
type Workspace struct {
	RT    runtime.Runtime
	ID    string
	Ident store.Identity
	MV    store.MembershipView
}

// Error is the Agent's error envelope.
type Error struct {
	Error struct {
		Code         string `json:"code"`
		Message      string `json:"message"`
		Issuer       string `json:"issuer"`
		Registration string `json:"registration"`
	} `json:"error"`
}

// Call sends one request to the Agent of rt and returns the status and the (bounded) body. body is
// JSON already encoded, nil for none; hdr is added to the request. client has to be the Control
// Plane's Agent client: only that one finds a Workspace made after the process started.
func Call(ctx context.Context, client *http.Client, rt runtime.Runtime, method, path string, body []byte, hdr map[string]string) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	ctx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rt.Endpoint()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, b, nil
}

// WriteError relays an Agent refusal in the shared envelope. Only the fields of the envelope pass;
// the status is kept for the codes the Console reacts to and otherwise 502.
func WriteError(w http.ResponseWriter, status int, raw []byte) {
	var e Error
	var out errorWire
	if json.Unmarshal(raw, &e) != nil || e.Error.Code == "" {
		status = http.StatusBadGateway
		out.Error.Code, out.Error.Message = "agent_error", "the workspace agent could not prepare the sign-in"
		log.Printf("api error %d %s: %q", status, out.Error.Code, out.Error.Message)
	} else {
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		out.Error.Code, out.Error.Message = e.Error.Code, e.Error.Message
		out.Error.Issuer, out.Error.Registration = e.Error.Issuer, e.Error.Registration
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

// errorWire is the shared error envelope plus the issuer and registration path a refusal concerns
// (client_id_needed names the issuer to enter a client id for).
type errorWire struct {
	Error struct {
		Code         string `json:"code"`
		Message      string `json:"message"`
		Issuer       string `json:"issuer,omitempty"`
		Registration string `json:"registration,omitempty"`
	} `json:"error"`
}

// ClipAudit bounds a value from outside before it goes into an audit row.
func ClipAudit(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
