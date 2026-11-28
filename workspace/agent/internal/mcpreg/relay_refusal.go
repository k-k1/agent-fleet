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
)

// Refusal kinds.
const (
	RefusalServiceDisabled   = "service_disabled"
	RefusalInsufficientScope = "insufficient_scope"
	RefusalPermissionDenied  = "permission_denied"
)

// Refusal is the last 403 an upstream gave a server, reduced to fields that are safe to show.
type Refusal struct {
	Kind string `json:"kind"`
	// Service is the API host to enable for a service_disabled refusal (docsmcp.googleapis.com).
	Service string `json:"service,omitempty"`
	// Scope is the permission an insufficient_scope refusal asked for, when the answer named it.
	Scope string `json:"scope,omitempty"`
	At    int64  `json:"at"`
}

// maxRefusalBody bounds what is read to find the reason; a larger answer is not a Google error body.
const maxRefusalBody = 64 << 10

var serviceHostRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,100}\.googleapis\.com$`)

// parseRefusal reads a 403's body and challenges. ok is false when no kind can be named, in which
// case the answer is passed on as before.
func parseRefusal(body []byte, challenges []string) (Refusal, bool) {
	var r Refusal
	for _, c := range parseBearerChallenges(challenges) {
		if strings.EqualFold(c.errCode, "insufficient_scope") {
			r.Kind = RefusalInsufficientScope
			if sc := strings.TrimSpace(c.scope); sc != "" && validScope(sc) {
				r.Scope = sc
			}
			break
		}
	}
	var env struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Reason   string            `json:"reason"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil {
		for _, d := range env.Error.Details {
			switch d.Reason {
			case "SERVICE_DISABLED", "API_DISABLED":
				r = Refusal{Kind: RefusalServiceDisabled}
				if svc := d.Metadata["service"]; serviceHostRe.MatchString(svc) {
					r.Service = svc
				}
			case "ACCESS_TOKEN_SCOPE_INSUFFICIENT":
				if r.Kind == "" {
					r.Kind = RefusalInsufficientScope
				}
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

func noteRefusal(serverID string, r Refusal) {
	refusalMu.Lock()
	refusals[serverID] = r
	refusalMu.Unlock()
}

// clearRefusal forgets the last refusal of a server once a call went through.
func clearRefusal(serverID string) {
	refusalMu.Lock()
	delete(refusals, serverID)
	refusalMu.Unlock()
}

// clearScopeRefusals forgets the missing-scope refusals: a finished sign-in is what fixes them.
func clearScopeRefusals() {
	refusalMu.Lock()
	for id, r := range refusals {
		if r.Kind == RefusalInsufficientScope {
			delete(refusals, id)
		}
	}
	refusalMu.Unlock()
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
// and returned as the problem to tell the CLI; otherwise the body is put back so the answer passes
// on unchanged.
func refusalOf(serverID string, resp *http.Response) *relayProblem {
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
	resp.Body = refusedBody{Reader: io.MultiReader(strings.NewReader(string(head)), resp.Body), c: resp.Body}
	if len(head) > maxRefusalBody {
		return nil
	}
	r, ok := parseRefusal(head, resp.Header.Values("Www-Authenticate"))
	if !ok {
		return nil
	}
	noteRefusal(serverID, r)
	return &relayProblem{http.StatusBadGateway, r.text()}
}
