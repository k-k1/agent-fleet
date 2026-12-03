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
	"net/url"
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
	// RefusalScopeNotDistributed: a tenant definition with explicit scopes was refused for a scope
	// outside them. It is not recorded as a step-up and nothing is offered; the row only says so.
	RefusalScopeNotDistributed = "scope_not_distributed"
)

// Refusal is the last 403 an upstream gave a server, reduced to fields that are safe to show.
type Refusal struct {
	// key is the request the refusal came from (callKey) and need the scopes the challenge asked
	// for, as the upstream wrote them: both stay inside the Agent. Only a later success of the same
	// request, or a sign-in that grants what was asked, resolves the refusal.
	key  string
	need []string
	// gen and resource are the sign-in and the address the call was made with: a refusal belongs to
	// them and is neither recorded nor shown for another (refusalCurrent).
	gen, resource string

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

// googleScopes are the published Google Workspace scope names, the ones a Workspace MCP server asks
// for. A shape check would let an upstream make up any identifier under the prefix: only a name in
// this list is trusted, and only for a server that is at a Google API host (refusalContext).
var googleScopes = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(`gmail.readonly gmail.compose gmail.modify gmail.send gmail.labels gmail.metadata
		gmail.insert gmail.settings.basic gmail.settings.sharing drive drive.readonly drive.file drive.metadata
		drive.metadata.readonly drive.appdata documents documents.readonly spreadsheets spreadsheets.readonly
		presentations presentations.readonly calendar calendar.readonly calendar.events calendar.events.readonly
		calendar.freebusy chat.messages chat.messages.readonly chat.messages.create chat.spaces chat.spaces.readonly
		chat.memberships chat.memberships.readonly tasks tasks.readonly contacts contacts.readonly
		classroom.courses.readonly classroom.courses classroom.rosters.readonly classroom.coursework.students`) {
		m["https://www.googleapis.com/auth/"+n] = true
	}
	return m
}()

// googleHost reports whether a server is at a Google API host: only then is an upstream's
// self-declared Google ErrorInfo or Google scope name taken as Google's.
func googleHost(rawURL string) bool {
	return googleHostFn(rawURL)
}

// googleHostFn is the check itself; a test swaps it to treat a local upstream as a Google one.
var googleHostFn = func(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && (u.Hostname() == "googleapis.com" || strings.HasSuffix(u.Hostname(), ".googleapis.com"))
}

// refusalContext is what a refusal from serverID may be judged against: whether it is a Google
// server, and the scope names its own definition and grant carry (the only other names shown).
type refusalContext struct {
	google bool
	known  map[string]bool
	// tenantScopes are the scopes of a tenant definition that names some (ADR 0146 decision 2),
	// nil for any other server.
	tenantScopes []string
	// granted are the scope names of the server's sign-in.
	granted map[string]bool
}

func (c refusalContext) scopeShowable(tok string) bool {
	return c.known[tok] || (c.google && googleScopes[tok])
}

// publicScopes keeps the names of a scope list that may be shown (the rest is not published).
func (c refusalContext) publicScopes(scope string) string {
	var out []string
	for _, tok := range strings.Fields(scope) {
		if c.scopeShowable(tok) {
			out = append(out, tok)
		}
	}
	return strings.Join(out, " ")
}

func contextOf(serverID string) refusalContext {
	c := refusalContext{known: map[string]bool{}, granted: map[string]bool{}}
	if d, err := Get(serverID); err == nil {
		c.google = googleHost(d.URL)
		for _, sc := range d.Scopes {
			c.known[sc] = true
		}
		if d.Origin == OriginTenant && len(d.Scopes) > 0 {
			c.tenantScopes = d.Scopes
		}
	}
	if g := currentGrant(serverID); g != nil {
		for _, sc := range splitScopes(g.Scope) {
			c.known[sc] = true
			c.granted[sc] = true
		}
	}
	return c
}

// parseRefusal reads a 403's body and challenges. ok is false when no kind can be named, in which
// case the answer is passed on as before. body may be nil (too large or unread): the challenge
// alone can still name a missing scope.
func parseRefusal(body []byte, challenges []string, ctx refusalContext) (Refusal, bool) {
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
				if ctx.scopeShowable(tok) {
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
			googleInfo := ctx.google && strings.HasSuffix(d.Type, "google.rpc.ErrorInfo") && d.Domain == "googleapis.com"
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
	// What a tenant definition with explicit scopes was refused for beyond them is not the member's
	// to grant: the row says the tenant does not distribute it. When the answer names no scope it is
	// said only if the sign-in holds everything the tenant distributes (then what is missing lies
	// outside it); otherwise the missing scope may be one of theirs, and the text stays general.
	if r.Kind == RefusalInsufficientScope && ctx.tenantScopes != nil {
		outside := len(r.need) > 0 && !scopesWithin(r.need, ctx.tenantScopes)
		holdsAll := len(r.need) == 0 && scopesWithin(ctx.tenantScopes, keys(ctx.granted))
		if outside || holdsAll {
			// Nothing of what was asked is kept: the kind resolves by success only, never by a sign-in.
			r.Kind, r.Scope, r.need = RefusalScopeNotDistributed, "", nil
		}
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
	case RefusalScopeNotDistributed:
		return "the MCP server refused the call: it needs a permission your administrator does not distribute for this server. Signing in again does not change that"
	default:
		return "the MCP server refused the call (permission denied for this account). Signing in again does not change that"
	}
}

var (
	refusalMu sync.Mutex
	refusals  = map[string]Refusal{}
)

// noteRefusal records r for the call made with the sign-in gen at resource. It does nothing when
// that is no longer the server's sign-in or address, and never displaces the refusal of the current
// sign-in with one of another: a slow answer to an older call must not rewrite what is true now.
func noteRefusal(serverID string, r Refusal, key, gen, resource string) {
	if !refusalCurrent(serverID, gen, resource) {
		return
	}
	r.key, r.gen, r.resource = key, gen, normResource(resource)
	refusalMu.Lock()
	defer refusalMu.Unlock()
	if cur, ok := refusals[serverID]; ok && (cur.gen != gen || cur.resource != r.resource) && refusalCurrent(serverID, cur.gen, cur.resource) {
		return
	}
	refusals[serverID] = r
}

// resolveRefusal forgets the last refusal of a server when the same request (key) went through.
// Another request, a notification or an error resolves nothing: the refusal was about one request,
// and a later initialize or a different tool says nothing of it.
//
// It is bound like the refusal: a success of a call made with an older sign-in or address never
// clears the refusal of a newer one.
func resolveRefusal(serverID, key, gen, resource string) {
	if key == "" {
		return
	}
	refusalMu.Lock()
	if r, ok := refusals[serverID]; ok && r.key == key && r.gen == gen && r.resource == normResource(resource) {
		delete(refusals, serverID)
	}
	refusalMu.Unlock()
}

// clearRefusalsOf forgets the refusals of servers ids that were made with one of the sign-ins gens
// (a disconnect ends exactly those). A server that uses another sign-in keeps its own.
func clearRefusalsOf(ids map[string]bool, gens map[string]bool) {
	refusalMu.Lock()
	defer refusalMu.Unlock()
	for id := range ids {
		if r, ok := refusals[id]; ok && gens[r.gen] {
			delete(refusals, id)
		}
	}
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
		if r.Kind != RefusalInsufficientScope {
			continue
		}
		// Covered means served: a member of the grant at the address it was issued for. A server the
		// group's sign-in did not include (switched off at the time, joined later) is not fixed by it.
		if _, served := grantResource(g, defIn(reg, id)); !served {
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

// normResource is the one form addresses are compared in, whichever path (relay, test) supplied
// them: the canonical resource, so an equivalent spelling (a root with its "/", the case of the host,
// a default port) is the same address while another path or query is not.
func normResource(raw string) string {
	if c, ok := canonicalResource(raw); ok {
		return c
	}
	return raw
}

// refusalCurrent reports whether a call made with the sign-in gen at resource is still the server's:
// the grant is the same sign-in and the definition still points at that address. A slow answer to a
// call made before a new sign-in or a re-pointing must not change what the server shows now.
func refusalCurrent(serverID, gen, resource string) bool {
	g := currentGrant(serverID)
	if g == nil || gen == "" || grantGeneration(g) != gen {
		return false
	}
	d, err := Get(serverID)
	if err != nil {
		return false
	}
	u, err := url.Parse(d.URL)
	return err == nil && relayBound(resource, u)
}

// LastRefusal is the last 403 reason the relay or a connection test saw for serverID, while the
// sign-in and address it was seen with are still the server's.
func LastRefusal(serverID string) *Refusal {
	refusalMu.Lock()
	r, ok := refusals[serverID]
	refusalMu.Unlock()
	if !ok || !refusalCurrent(serverID, r.gen, r.resource) {
		return nil
	}
	return &r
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
//
// headersOnly judges the challenge alone and never reads the body: an event stream the upstream
// keeps open after its first event would hold the read-ahead, and with it the CLI's headers.
func refusalOf(serverID string, resp *http.Response, key, gen, resource string, headersOnly bool) *relayProblem {
	var head []byte
	if !headersOnly {
		head, _ = io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
		resp.Body = refusedBody{Reader: io.MultiReader(strings.NewReader(string(head)), resp.Body), c: resp.Body}
		if len(head) > maxRefusalBody {
			head = nil
		}
	}
	r, ok := parseRefusal(head, resp.Header.Values("Www-Authenticate"), contextOf(serverID))
	if !ok {
		return nil
	}
	// Told to the CLI either way; recorded, and the step-up offered, only for the sign-in and address
	// the call was made with (both check it when they write).
	noteInsufficientScope(serverID, resp.Header.Values("Www-Authenticate"), gen, resource)
	noteRefusal(serverID, r, key, gen, resource)
	return &relayProblem{status: http.StatusBadGateway, msg: r.text()}
}

// A disabled Google service also arrives as an HTTP 200 JSON-RPC answer (measured 2026-11-29: a
// tools/call result with isError, "<Product> MCP API has not been used in project <n> before or it
// is disabled. Enable it by visiting https://console.developers.google.com/apis/api/<service>/overview…"),
// or as a JSON-RPC error. The relay only reads such an answer to record the refusal; the bytes the
// CLI gets are the upstream's own. Nothing but the service host is taken from the text, and only
// for a Google server (the caller checks), because the sentence is free text anyone can write.
// The sentence is matched whole, from the start of the text: "<Product> API has not been used in
// project <n> before or it is disabled." and, right after "Enable it by visiting", the console URL
// that carries the service host. A text that merely quotes the phrase, or names other hosts, is not
// it. An isError text with exactly this wording cannot be told from Google's, which is accepted.
var (
	disabledSentenceRe = regexp.MustCompile(`^\s*[A-Za-z0-9 ._()-]{1,80} API has not been used in project \S+ before or it is disabled\.`)
	// disabledURLRe is what must directly follow the sentence, and is bounded at the path's end.
	disabledURLRe = regexp.MustCompile(`^\s+Enable it by visiting https://console\.developers\.google\.com/apis/api/([a-z0-9][a-z0-9.-]{0,100}\.googleapis\.com)/overview(?:[?#\s]|$)`)
)

const maxDisabledText = 4 << 10

var disabledReasonSet = map[string]bool{"SERVICE_DISABLED": true, "API_DISABLED": true}

// disabledText reports whether s is Google's disabled-service sentence and names the service host
// its console URL carries (empty when it names none that is well formed).
func disabledText(s string) (service string, ok bool) {
	if len(s) > maxDisabledText {
		s = s[:maxDisabledText]
	}
	end := disabledSentenceRe.FindStringIndex(s)
	if end == nil {
		return "", false
	}
	if m := disabledURLRe.FindStringSubmatch(s[end[1]:]); m != nil && serviceHostRe.MatchString(m[1]) {
		return m[1], true
	}
	return "", true
}

// disabledAnswer reads the members of a JSON-RPC message (error, result) for Google's
// disabled-service answer: an error object carrying a Google ErrorInfo with the SERVICE_DISABLED
// reason or the sentence as its message, or a tool result with isError whose text is the sentence.
// A result is decoded past its top-level isError only when that is true.
func disabledAnswer(errObj, result json.RawMessage) (service string, ok bool) {
	if len(errObj) > 0 {
		var e struct {
			Message string          `json:"message"`
			Details json.RawMessage `json:"details"`
			Data    json.RawMessage `json:"data"`
		}
		if json.Unmarshal(errObj, &e) != nil {
			return "", false
		}
		holders := []json.RawMessage{e.Details}
		var data struct {
			Details json.RawMessage `json:"details"`
		}
		if json.Unmarshal(e.Data, &data) == nil {
			holders = append(holders, data.Details)
		} else {
			holders = append(holders, e.Data)
		}
		for _, h := range holders {
			var ds []struct {
				Type     string            `json:"@type"`
				Reason   string            `json:"reason"`
				Domain   string            `json:"domain"`
				Metadata map[string]string `json:"metadata"`
			}
			if json.Unmarshal(h, &ds) != nil {
				continue
			}
			for _, d := range ds {
				if strings.HasSuffix(d.Type, "google.rpc.ErrorInfo") && d.Domain == "googleapis.com" && disabledReasonSet[d.Reason] {
					if svc := d.Metadata["service"]; serviceHostRe.MatchString(svc) {
						return svc, true
					}
					svc, _ := disabledText(e.Message)
					return svc, true
				}
			}
		}
		return disabledText(e.Message)
	}
	// Read as resultSucceeded reads it: one object, no two names that fold to one, and the control
	// members under their exact names. What a CLI could read differently records nothing.
	keys, vals, ok := objectMembers(result)
	if !ok || vals == nil || foldDuplicate(keys) || !canonical(keys, "isError", "content") {
		return "", false
	}
	var isErr bool
	if json.Unmarshal(vals["isError"], &isErr) != nil || !isErr {
		return "", false
	}
	var items []json.RawMessage
	if json.Unmarshal(vals["content"], &items) != nil {
		return "", false
	}
	for _, it := range items {
		ik, iv, ok := objectMembers(it)
		if !ok || iv == nil || foldDuplicate(ik) || !canonical(ik, "type", "text") {
			continue
		}
		if typ, _ := jsonString(iv["type"]); typ != "text" {
			continue
		}
		if text, isStr := jsonString(iv["text"]); isStr {
			if svc, ok := disabledText(text); ok {
				return svc, true
			}
		}
	}
	return "", false
}

// disabledRefusal is the record for a disabled-service answer naming service (possibly empty).
func disabledRefusal(service string) Refusal {
	return Refusal{Kind: RefusalServiceDisabled, Service: service, At: time.Now().Unix()}
}

// resultSucceeded reports whether a JSON-RPC result is a finished success: not a tool result that
// says it failed (isError, the form Google's Slides server uses for a disabled API) and not an
// answer that asks for more (resultType other than complete).
func resultSucceeded(result json.RawMessage) bool {
	keys, vals, ok := objectMembers(result)
	if !ok || vals == nil || foldDuplicate(keys) {
		return false
	}
	if raw, has := vals["isError"]; has {
		var failed bool
		if json.Unmarshal(raw, &failed) != nil || failed {
			return false
		}
	}
	if raw, has := vals["resultType"]; has {
		if t, isStr := jsonString(raw); !isStr || (t != "complete" && t != "") {
			return false
		}
	}
	return true
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
