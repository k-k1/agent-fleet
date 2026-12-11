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
	// Sent only while the sign-in still serves the definition as it is now, under the catalog's
	// network rules when it has a reference then (sendFenced).
	resp, err := sendFenced(req, d.ID, gen, resource, probeGrantHTTP, probeGrantCatalogHTTP)
	if err != nil {
		return grantProbe{}
	}
	defer resp.Body.Close()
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
		// Recorded only if the sign-in and address are still the ones used, judged now (after the body
		// came in) and again where the state is written; a named missing scope is offered as the
		// step-up, as the relay does.
		noteInsufficientScope(d.ID, resp.Header.Values("Www-Authenticate"), gen, resource)
		noteRefusal(d.ID, r, msg.Method, gen, resource)
		return grantProbe{refusal: &r}
	case http.StatusOK:
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		result, dis, ok := readListing(mt, resp.Body)
		if !ok {
			return grantProbe{}
		}
		if dis != nil {
			// Google's disabled-service answer in a 200 (relay_refusal.go), recorded like the 403.
			if !contextOf(d.ID).google {
				return grantProbe{}
			}
			r := disabledRefusal(dis.service)
			noteRefusal(d.ID, r, msg.Method, gen, resource)
			return grantProbe{refusal: &r}
		}
		listing, ok := listingOf(result)
		if !ok {
			return grantProbe{}
		}
		resolveRefusal(d.ID, msg.Method, gen, resource)
		return grantProbe{listing: listing}
	}
	return grantProbe{}
}

// maxListingBody bounds the tool list read for the test.
const maxListingBody = 4 << 20

// readListing reads the response for the call (id 1) from a JSON body or an event stream, and stops
// at the event that carries it: a server that keeps its stream open after answering does not hold
// the test until its deadline.
func readListing(mt string, body io.Reader) (json.RawMessage, *disabledListing, bool) {
	lr := io.LimitReader(body, maxListingBody+1)
	switch mt {
	case "application/json":
		b, err := io.ReadAll(lr)
		if err != nil || len(b) > maxListingBody {
			return nil, nil, false
		}
		return listingMessage(b)
	case "text/event-stream":
		// Read as the relay reads a stream (CR, LF or CRLF line ends, a leading BOM, an event's id
		// and data fields), stopping at the event that answers the call.
		w := &respWatch{id: json.RawMessage("1"), observe: true, stream: true, keep: true}
		buf := make([]byte, 4<<10)
		for !w.answered {
			n, err := lr.Read(buf)
			w.feed(buf[:n])
			if err != nil {
				break
			}
		}
		if w.answer == nil {
			return nil, nil, false
		}
		return listingMessage(w.answer)
	}
	return nil, nil, false
}

// disabledListing marks a listing answer that is Google's disabled-service answer.
type disabledListing struct{ service string }

// listingMessage is the result of a message that answers id 1 with a result and no error, or the
// disabled-service marker when the answer is that (an error object or an isError result).
func listingMessage(b []byte) (json.RawMessage, *disabledListing, bool) {
	keys, vals, ok := objectMembers(b)
	if !ok || vals == nil || foldDuplicate(keys) || !sameJSONID(vals["id"], json.RawMessage("1")) {
		return nil, nil, false
	}
	if svc, dis := disabledAnswer(vals["error"], vals["result"]); dis {
		return nil, &disabledListing{svc}, true
	}
	if len(vals["error"]) > 0 || len(vals["result"]) == 0 {
		return nil, nil, false
	}
	return vals["result"], nil, true
}

// listingOf is the test's success for a tool list that came back: a finished result whose tools
// are an array of named tools (an empty one is a server without tools, and still a success). A
// failed or unfinished result, or one that is not a list, is not.
func listingOf(result json.RawMessage) (*ProbeResult, bool) {
	if !resultSucceeded(result) {
		return nil, false
	}
	var tr struct {
		Tools *[]struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if json.Unmarshal(result, &tr) != nil || tr.Tools == nil {
		return nil, false
	}
	res := &ProbeResult{OK: true, Revision: ProtocolVersion}
	for _, t := range *tr.Tools {
		res.Tools = append(res.Tools, t.Name)
	}
	res.ToolCount = len(res.Tools)
	return res, true
}

// The clients of the stored test's authenticated call. No redirect is followed: the token must not
// travel to another host.
var (
	probeGrantHTTP        = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	probeGrantCatalogHTTP = &http.Client{Transport: catalogTransport(nil),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
)
