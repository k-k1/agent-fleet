// Package agentsignintest is a member's Agent for the tests of the sign-ins that end in one.
package agentsignintest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Call is one request the Agent got.
type Call struct {
	Method, Path, Query, Raw string
	Header                   http.Header
	Body                     map[string]string
}

// Agent answers the Agent's OAuth routes and records every call.
type Agent struct {
	Server *httptest.Server
	mu     sync.Mutex
	// calls are in arrival order.
	calls []Call
	// StartStatus/StartBody and CallbackStatus/CallbackBody are the canned answers.
	StartStatus, CallbackStatus int
	StartBody, CallbackBody     string
	StatusBody                  string
	DisconnectBody              string
	DisconnectStatus            int
	// ConfirmStatus answers the Teams confirmation; 0 is 200.
	ConfirmStatus int
}

// NewAgent starts an Agent that accepts every sign-in; t closes it.
func NewAgent(t *testing.T) *Agent {
	a := &Agent{
		StartStatus: 200, CallbackStatus: 200,
		StartBody:      `{"authorizeUrl":"https://as.example.com/authorize?x=1","serverName":"hosted","issuer":"https://as.example.com","registration":"cimd","scope":"mcp:read"}`,
		CallbackBody:   `{"serverId":"mcp-1","serverName":"hosted","issuer":"https://as.example.com","registration":"cimd"}`,
		DisconnectBody: `{"serverId":"mcp-1","issuer":"https://as.example.com","hadGrant":true,"revoked":true}`,
	}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c := Call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Raw: string(b), Header: r.Header.Clone()}
		_ = json.Unmarshal(b, &c.Body)
		a.mu.Lock()
		a.calls = append(a.calls, c)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/oauth/start"):
			w.WriteHeader(a.StartStatus)
			_, _ = w.Write([]byte(a.StartBody))
		case strings.HasSuffix(r.URL.Path, "/oauth/callback"):
			w.WriteHeader(a.CallbackStatus)
			_, _ = w.Write([]byte(a.CallbackBody))
		case r.URL.Path == "/connections/teams/confirm":
			w.WriteHeader(max(a.ConfirmStatus, http.StatusOK))
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/oauth"):
			_, _ = w.Write([]byte(a.StatusBody))
		case r.Method == http.MethodDelete:
			if a.DisconnectStatus != 0 {
				w.WriteHeader(a.DisconnectStatus)
			}
			_, _ = w.Write([]byte(a.DisconnectBody))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/connections/"):
			_, _ = w.Write([]byte(`{}`)) // the Jira / Bitbucket token save
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.Server.Close)
	return a
}

// Snapshot is every call so far, in arrival order.
func (a *Agent) Snapshot() []Call {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Call(nil), a.calls...)
}

// CallsTo is the calls whose path ends in suffix.
func (a *Agent) CallsTo(suffix string) []Call {
	var out []Call
	for _, c := range a.Snapshot() {
		if strings.HasSuffix(c.Path, suffix) {
			out = append(out, c)
		}
	}
	return out
}
