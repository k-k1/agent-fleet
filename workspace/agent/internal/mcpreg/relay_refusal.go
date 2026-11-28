package mcpreg

// Why an upstream MCP server refused a call with 403 (#5445).
//
// The relay never passes a 403 challenge on (relay.go), and a bare 403 reads to a CLI as a sign-in
// problem: Claude Code answers "Needs authentication" and Codex shows no tools. The causes behind
// it are different and none is fixed by signing in: a Google API that is not enabled in the
// tenant's Cloud project, a sign-in that lacks a scope, a permission the account does not have.
// The relay therefore reads a refused answer's small JSON body, keeps only what it can name from a
// closed set (a kind, a service host, a scope), tells the CLI in its own words with a 502, and
// remembers the last refusal per server for the Console. Nothing of the body's own text is passed
// on or stored: it is the upstream's, and the relay forwards none of it by design.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Refusal kinds.
const (
	RefusalServiceDisabled   = "service_disabled"
	RefusalInsufficientScope = "insufficient_scope"
	RefusalPermissionDenied  = "permission_denied"
)

// Refusal is the last 403 an upstream gave a server, reduced to fields that are safe to show.
type Refusal struct {
	// key is the request the refusal came from (callKey) and need the scopes the challenge asked
	// for, as the upstream wrote them: both stay inside the Agent. Only a later success of the same
	// request, or a sign-in that grants what was asked, resolves the refusal.
	key  string
	need []string

	Kind string `json:"kind"`
	// Service is the API host to enable for a service_disabled refusal (docsmcp.googleapis.com).
	Service string `json:"service,omitempty"`
	// Scope is the permission an insufficient_scope refusal asked for, when the answer named it and
	// every name is one the Agent can vouch for (scopeShowable); otherwise empty and the text is fixed.
	Scope string `json:"scope,omitempty"`
	At    int64  `json:"at"`
}

// maxRefusalBody bounds what is read to find the reason; a larger answer is not a Google error body.
const maxRefusalBody = 64 << 10

var serviceHostRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,100}\.googleapis\.com$`)

// googleScopeRe is the shape of Google's own scope names, which a Workspace server may ask for.
var googleScopeRe = regexp.MustCompile(`^https://www\.googleapis\.com/auth/[A-Za-z0-9._-]{1,80}$`)

// scopeShowable reports whether a scope name from an upstream's challenge may be shown: it is a
// Google scope name, or one the definition or the grant of this server already lists. The challenge
// is the upstream's text, so anything else (a URL, a value that looks like a credential) is not
// repeated to the CLI or the Console.
func scopeShowable(tok string, known map[string]bool) bool {
	return googleScopeRe.MatchString(tok) || known[tok]
}

// knownScopes are the scope names the definition and the grant of serverID carry.
func knownScopes(serverID string) map[string]bool {
	known := map[string]bool{}
	if d, err := Get(serverID); err == nil {
		for _, sc := range d.Scopes {
			known[sc] = true
		}
	}
	if g := currentGrant(serverID); g != nil {
		for _, sc := range splitScopes(g.Scope) {
			known[sc] = true
		}
	}
	return known
}

// parseRefusal reads a 403's body and challenges. ok is false when no kind can be named, in which
// case the answer is passed on as before. body may be nil (too large or unread): the challenge
// alone can still name a missing scope.
func parseRefusal(body []byte, challenges []string, known map[string]bool) (Refusal, bool) {
	var r Refusal
	for _, c := range parseBearerChallenges(challenges) {
		if strings.EqualFold(c.errCode, "insufficient_scope") {
			r.Kind = RefusalInsufficientScope
			var shown []string
			for _, tok := range strings.Fields(c.scope) {
				if !validScope(tok) {
					continue
				}
				r.need = append(r.need, tok)
				if scopeShowable(tok, known) {
					shown = append(shown, tok)
				}
			}
			// One unverifiable name makes the whole list unnamed: a partial list would read as complete.
			if len(shown) == len(r.need) && len(shown) <= 6 {
				r.Scope = strings.Join(shown, " ")
			}
			break
		}
	}
	var env struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Type     string            `json:"@type"`
				Reason   string            `json:"reason"`
				Domain   string            `json:"domain"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if body != nil && json.Unmarshal(body, &env) == nil {
		for _, d := range env.Error.Details {
			// Google's ErrorInfo only: another server's 403 that says SERVICE_DISABLED is not about a
			// Cloud project, and must not send the member to enable an API.
			googleInfo := strings.HasSuffix(d.Type, "google.rpc.ErrorInfo") && d.Domain == "googleapis.com"
			switch {
			case googleInfo && (d.Reason == "SERVICE_DISABLED" || d.Reason == "API_DISABLED"):
				r = Refusal{Kind: RefusalServiceDisabled}
				if svc := d.Metadata["service"]; serviceHostRe.MatchString(svc) {
					r.Service = svc
				}
			case googleInfo && d.Reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" && r.Kind == "":
				r.Kind = RefusalInsufficientScope
			}
			if r.Kind == RefusalServiceDisabled {
				break
			}
		}
		if r.Kind == "" && env.Error.Status == "PERMISSION_DENIED" {
			r.Kind = RefusalPermissionDenied
		}
	}
	if r.Kind == "" {
		return Refusal{}, false
	}
	r.At = time.Now().Unix()
	return r, true
}

// text is what the CLI is told: it says what is wrong and that signing in again does not fix it
// (or, for a missing scope, what does).
func (r Refusal) text() string {
	switch r.Kind {
	case RefusalServiceDisabled:
		if r.Service != "" {
			return fmt.Sprintf("the MCP server refused the call: the API %s is not enabled in the Cloud project. Ask the project's administrator to enable it. This is not a sign-in problem", r.Service)
		}
		return "the MCP server refused the call: a Google API it needs is not enabled in the Cloud project. Ask the project's administrator to enable it. This is not a sign-in problem"
	case RefusalInsufficientScope:
		if r.Scope != "" {
			return fmt.Sprintf("the MCP server refused the call: the sign-in lacks the permission %s; %s", r.Scope, consoleHint)
		}
		return "the MCP server refused the call: the sign-in lacks a permission this call needs; " + consoleHint
	default:
		return "the MCP server refused the call (permission denied for this account). Signing in again does not change that"
	}
}

var (
	refusalMu sync.Mutex
	refusals  = map[string]Refusal{}
)

func noteRefusal(serverID string, r Refusal, key string) {
	r.key = key
	refusalMu.Lock()
	refusals[serverID] = r
	refusalMu.Unlock()
}

// resolveRefusal forgets the last refusal of a server when the same request (key) went through.
// Another request, a notification or an error resolves nothing: the refusal was about one request,
// and a later initialize or a different tool says nothing of it.
func resolveRefusal(serverID, key string) {
	if key == "" {
		return
	}
	refusalMu.Lock()
	if r, ok := refusals[serverID]; ok && r.key == key {
		delete(refusals, serverID)
	}
	refusalMu.Unlock()
}

// clearRefusal forgets a server's refusal whatever it was about.
func clearRefusal(serverID string) {
	refusalMu.Lock()
	delete(refusals, serverID)
	refusalMu.Unlock()
}

// clearCoveredScopeRefusals forgets the missing-scope refusals a finished sign-in fixes: those of
// the servers the saved grant covers, and only when it holds what the challenge asked for (when the
// asked-for names are unknown, any grant that covers the server counts). A sign-in on another grant
// leaves the others' refusals alone.
func clearCoveredScopeRefusals(g *secrets.MCPOAuthGrant) {
	reg, err := Load()
	if err != nil {
		return
	}
	granted := map[string]bool{}
	for _, sc := range splitScopes(g.Scope) {
		granted[sc] = true
	}
	refusalMu.Lock()
	defer refusalMu.Unlock()
	for id, r := range refusals {
		if r.Kind != RefusalInsufficientScope || !grantApplies(g, defIn(reg, id)) {
			continue
		}
		fixed := true
		for _, tok := range r.need {
			fixed = fixed && granted[tok]
		}
		if fixed {
			delete(refusals, id)
		}
	}
}

// callKey names the request a body carries: its method, with the tool for tools/call. "" for what
// is not one JSON-RPC request (a notification, a batch, anything unreadable).
func callKey(body []byte) string {
	if _, ok := watchedCallID(body); !ok {
		return ""
	}
	var m struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &m) != nil || m.Method == "" {
		return ""
	}
	if m.Method == "tools/call" {
		return m.Method + ":" + m.Params.Name
	}
	return m.Method
}

// LastRefusal is the last 403 reason the relay or a connection test saw for serverID.
func LastRefusal(serverID string) *Refusal {
	refusalMu.Lock()
	defer refusalMu.Unlock()
	if r, ok := refusals[serverID]; ok {
		return &r
	}
	return nil
}

// refusedBody closes the original body together with the read-ahead copy of it.
type refusedBody struct {
	io.Reader
	c io.Closer
}

func (b refusedBody) Close() error { return b.c.Close() }

// refusalOf reads a 403 answer (bounded) and names its reason. A recognized refusal is recorded
// against the request it answers (key) and returned as the problem to tell the CLI; otherwise the
// body is put back so the answer passes on unchanged. A body past the bound is not parsed, but a
// challenge naming a missing scope still is.
func refusalOf(serverID string, resp *http.Response, key string) *relayProblem {
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
	resp.Body = refusedBody{Reader: io.MultiReader(strings.NewReader(string(head)), resp.Body), c: resp.Body}
	if len(head) > maxRefusalBody {
		head = nil
	}
	r, ok := parseRefusal(head, resp.Header.Values("Www-Authenticate"), knownScopes(serverID))
	if !ok {
		return nil
	}
	noteRefusal(serverID, r, key)
	return &relayProblem{http.StatusBadGateway, r.text()}
}
