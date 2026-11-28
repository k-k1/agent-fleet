package mcpreg

// The parameter descriptions of a held call's tool, for the Console's arguments table (#5451).
//
// The relay asks the server's own tools/list, with the grant the call itself goes out on, and
// keeps from the tool's inputSchema only what a person reads: each property's name, title and
// description. The schema is the server's text and is never trusted for anything but display:
// the arguments are still listed as the exact text the server will run, and the Console falls
// back to that text whenever the table could not stand for it. A failed or slow read leaves the
// list without parameters and the call is held as before.

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ToolParam is one parameter of a tool, as the server's inputSchema describes it.
type ToolParam struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

const (
	// elicitMaxParams and elicitMaxDescription cut what is kept of a schema. A tool with more
	// parameters than the first is shown by the Console's fallback (an argument the list does
	// not describe).
	elicitMaxParams      = 64
	elicitMaxDescription = 1024
	// paramsMaxPages bounds the pages of tools/list read to find the tool.
	paramsMaxPages = 5
)

// paramsTimeout bounds the whole read; a var so a test can shorten it.
var paramsTimeout = 8 * time.Second

// paramsMaxBody bounds one page of tools/list; a var so a test can lower it.
var paramsMaxBody int64 = 4 << 20

// fetchToolParams reads the tool's parameters from the server's tools/list. nil means it could
// not: no such tool, an error, a slow server, a refusal, an answer the relay cannot read.
//
// It is a side read and must not disturb the call: it uses the bearer the grant holds right now
// (peekGrantToken) and only on the sign-in the call was first sent with (gen) and the URL it
// went to. It never renews a token and never reacts to a refusal (a 401 or 403 here is "no
// parameters", not a reason to mark the sign-in), so a server that refuses only the list cannot
// end a sign-in its call is allowed on.
func fetchToolParams(ctx context.Context, up *http.Request, id string, target *url.URL, call elicitCall, gen *string) []ToolParam {
	ctx, cancel := context.WithTimeout(ctx, paramsTimeout)
	defer cancel()
	cursor := ""
	for page := 0; page < paramsMaxPages; page++ {
		token, res, g, ok := peekGrantToken(id)
		if !ok || *gen == "" || g != *gen || !relayBound(res, target) {
			return nil
		}
		params := map[string]json.RawMessage{}
		if meta, ok := call.params["_meta"]; ok {
			params["_meta"] = meta
		}
		if cursor != "" {
			params["cursor"] = mustJSON(cursor)
		}
		rpcID := newRelayRPCID()
		body := rawObject(map[string]json.RawMessage{
			"jsonrpc": mustJSON("2.0"), "id": rpcID, "method": mustJSON("tools/list"), "params": rawObject(params),
		})
		lreq := up.Clone(ctx)
		// Streamable HTTP mirrors the method into a header (and the tool's name for a call).
		lreq.Header.Set("Mcp-Method", "tools/list")
		lreq.Header.Del("Mcp-Name")
		resp, err := relayForward(ctx, lreq, target, body, token)
		if err != nil {
			return nil
		}
		tools, next, ok := readToolsPage(resp, rpcID)
		if !ok {
			return nil
		}
		for _, t := range tools {
			if t.Name == call.tool {
				return toolParamsOf(t.InputSchema)
			}
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
	return nil
}

type toolEntry struct {
	Name        string          `json:"name"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// toolsPage reads m as a message. mine is whether it answers rpcID (a result or an error); ok
// whether that answer is a tools/list result.
func toolsPage(m []byte, rpcID json.RawMessage) (tools []toolEntry, next string, mine, ok bool) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result *struct {
			Tools      []toolEntry `json:"tools"`
			NextCursor string      `json:"nextCursor"`
		} `json:"result"`
	}
	// The id compares by value: a server may spell the same string with escapes.
	if json.Unmarshal(m, &msg) != nil || !sameJSONID(msg.ID, rpcID) {
		return nil, "", false, false
	}
	if msg.Result == nil {
		return nil, "", true, false // an error (or nothing readable) for this request
	}
	return msg.Result.Tools, msg.Result.NextCursor, true, true
}

// readToolsPage reads one tools/list answer (a JSON body or an event stream carrying the
// response to rpcID, returned as soon as its event is complete, an error included: a server may keep the stream
// open). ok is false for anything else, including a refusal.
func readToolsPage(resp *http.Response, rpcID json.RawMessage) (tools []toolEntry, next string, ok bool) {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || contentEncoded(resp.Header) {
		return nil, "", false
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mt {
	case "application/json":
		b, err := io.ReadAll(io.LimitReader(resp.Body, paramsMaxBody+1))
		if err != nil || int64(len(b)) > paramsMaxBody {
			return nil, "", false
		}
		tools, next, _, ok := toolsPage(b, rpcID)
		return tools, next, ok
	case "text/event-stream":
		rd := &sseLines{r: io.LimitReader(resp.Body, paramsMaxBody), buf: make([]byte, 32<<10)}
		var data []string
		for {
			line, raw, err := rd.next()
			if raw != nil {
				switch {
				case strings.HasPrefix(line, ":"):
				case line == "":
					if len(data) > 0 {
						// The answer to this request ends the read, success or error: waiting on
						// for another would hold the confirmation back until the timeout.
						if tools, next, mine, ok := toolsPage([]byte(strings.Join(data, "\n")), rpcID); mine {
							return tools, next, ok
						}
					}
					data = nil
				case line == "data" || strings.HasPrefix(line, "data:"):
					v := strings.TrimPrefix(strings.TrimPrefix(line, "data"), ":")
					data = append(data, strings.TrimPrefix(v, " "))
				}
			}
			if err != nil {
				return nil, "", false
			}
		}
	}
	return nil, "", false
}

// toolParamsOf is the schema's properties as the Console reads them, sorted by name. Only strings are
// kept as title and description; anything else about a property is not read.
func toolParamsOf(schema json.RawMessage) []ToolParam {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return nil
	}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > elicitMaxParams {
		return nil // the table could not describe every argument; the JSON stays
	}
	out := make([]ToolParam, 0, len(names))
	for _, n := range names {
		var p struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		_ = json.Unmarshal(s.Properties[n], &p) // a property that is not an object has no text
		out = append(out, ToolParam{Name: n, Title: cut(p.Title, elicitMaxText), Description: cut(p.Description, elicitMaxDescription)})
	}
	return out
}
