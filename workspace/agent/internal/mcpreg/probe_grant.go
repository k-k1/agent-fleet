package mcpreg

// The connection test of an OAuth server the member has signed in to (#5445). Google's Workspace
// servers list their tools to anyone, so the unauthenticated test passes whatever the project or
// the sign-in lacks. When the definition has a grant, the test also makes one authenticated
// tools/list, and says why the upstream refused it with 403 (the relay's reasons, relay_refusal.go).
// It reports a refusal and nothing else: any other answer (a legacy-era server that wants a session
// first, a 5xx, a timeout) says nothing about the grant, and the test result stands as it was.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
)

// probeGrantRefusal sends the one call. d is the definition being tested: the grant is looked up by
// its id, and the token goes only to a URL that is the one the grant was issued for, so a form
// edited to point elsewhere never sends it.
func probeGrantRefusal(ctx context.Context, d ServerDef) *Refusal {
	if d.ID == "" || d.Transport != TransportHTTP || d.Auth != AuthOAuth {
		return nil
	}
	target, err := url.Parse(d.URL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" || target.User != nil {
		return nil
	}
	token, resource, _, err := refreshGrantGen(ctx, d.ID, "")
	if err != nil || !relayBound(resource, target) {
		return nil
	}
	msg := statelessReq(1, "tools/list")
	body, err := json.Marshal(msg)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	req.Header.Set("Mcp-Method", msg.Method)
	req.Header.Set("Authorization", "Bearer "+token)
	// No redirect is followed: the token must not travel to another host.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusForbidden:
		// The same state as the relay's: a named missing scope is offered as the step-up.
		noteInsufficientScope(d.ID, resp.Header.Values("Www-Authenticate"))
		head, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
		if len(head) > maxRefusalBody {
			head = nil
		}
		r, ok := parseRefusal(head, resp.Header.Values("Www-Authenticate"), knownScopes(d.ID))
		if !ok {
			return nil
		}
		noteRefusal(d.ID, r, msg.Method)
		return &r
	case http.StatusOK:
		// Only a listing counts as the success of an earlier refused listing, and only an event
		// stream or JSON answer that carries a result for the call.
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "application/json" {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
			if keys, vals, ok := objectMembers(b); ok && vals != nil && !foldDuplicate(keys) && len(vals["result"]) > 0 && len(vals["error"]) == 0 {
				resolveRefusal(d.ID, msg.Method)
			}
		}
	}
	return nil
}
