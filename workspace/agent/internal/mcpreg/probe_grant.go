package mcpreg

// The connection test of an OAuth server the member has signed in to (#5445). Google's Workspace
// servers list their tools to anyone, so the unauthenticated test passes whatever the project or
// the sign-in lacks; a protected server answers it with 401 whatever its grant could do. When the
// definition has a grant, the test also makes one authenticated tools/list. A 403 is reported with
// its reason (relay_refusal.go); a listing that came back is the test's success, so a server whose
// grant works no longer reads "sign-in required". Any other answer (a legacy-era server that wants
// a session first, a 5xx, a timeout) says nothing about the grant, and the test result stands.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// grantProbe is what the authenticated call found: a refusal, or the listing.
type grantProbe struct {
	refusal *Refusal
	listing *ProbeResult
}

// probeWithGrant sends the one call. d is the definition being tested: the grant is looked up by
// its id, and the token goes only to a URL that is the one the grant was issued for, so a form
// edited to point elsewhere never sends it. What the answer changes in the Agent's state (a
// recorded refusal, a step-up) is applied only while the sign-in and address it was made with are
// still the server's: a slow answer to a call made before a new sign-in is not about that sign-in.
func probeWithGrant(ctx context.Context, d ServerDef) grantProbe {
	if d.ID == "" || d.Transport != TransportHTTP || d.Auth != AuthOAuth {
		return grantProbe{}
	}
	target, err := url.Parse(d.URL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" || target.User != nil {
		return grantProbe{}
	}
	token, resource, gen, err := refreshGrantGen(ctx, d.ID, "")
	if err != nil || !relayBound(resource, target) {
		return grantProbe{}
	}
	msg := statelessReq(1, "tools/list")
	body, err := json.Marshal(msg)
	if err != nil {
		return grantProbe{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return grantProbe{}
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
		return grantProbe{}
	}
	defer resp.Body.Close()
	current := refusalCurrent(d.ID, gen, resource)
	switch resp.StatusCode {
	case http.StatusForbidden:
		head, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
		if len(head) > maxRefusalBody {
			head = nil
		}
		r, ok := parseRefusal(head, resp.Header.Values("Www-Authenticate"), contextOf(d.ID))
		if !ok {
			return grantProbe{}
		}
		if current {
			// The same state as the relay's: a named missing scope is offered as the step-up.
			noteInsufficientScope(d.ID, resp.Header.Values("Www-Authenticate"))
			noteRefusal(d.ID, r, msg.Method, gen, resource)
		}
		return grantProbe{refusal: &r}
	case http.StatusOK:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxListingBody+1))
		if len(b) > maxListingBody {
			return grantProbe{}
		}
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		result, ok := listingResult(mt, b)
		if !ok {
			return grantProbe{}
		}
		if current {
			resolveRefusal(d.ID, msg.Method)
		}
		return grantProbe{listing: listingOf(result)}
	}
	return grantProbe{}
}

// maxListingBody bounds the tool list read for the test.
const maxListingBody = 4 << 20

// listingResult finds the success response for the call (id 1) in a JSON body or an event stream.
func listingResult(mt string, body []byte) (json.RawMessage, bool) {
	var candidates [][]byte
	if mt == "text/event-stream" {
		for _, ev := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n\n") {
			var data []string
			for _, line := range strings.Split(ev, "\n") {
				if v, ok := strings.CutPrefix(line, "data:"); ok {
					data = append(data, strings.TrimPrefix(v, " "))
				}
			}
			if len(data) > 0 {
				candidates = append(candidates, []byte(strings.Join(data, "\n")))
			}
		}
	} else if mt == "application/json" {
		candidates = [][]byte{body}
	}
	for _, c := range candidates {
		keys, vals, ok := objectMembers(c)
		if !ok || vals == nil || foldDuplicate(keys) || len(vals["error"]) > 0 || len(vals["result"]) == 0 || !sameJSONID(vals["id"], json.RawMessage("1")) {
			continue
		}
		return vals["result"], true
	}
	return nil, false
}

// listingOf is the test's success for a tool list that came back: the tools' names and count.
func listingOf(result json.RawMessage) *ProbeResult {
	var tr toolsResult
	_ = json.Unmarshal(result, &tr)
	res := &ProbeResult{OK: true, Revision: ProtocolVersion}
	for _, t := range tr.Tools {
		res.Tools = append(res.Tools, t.Name)
	}
	res.ToolCount = len(res.Tools)
	return res
}
