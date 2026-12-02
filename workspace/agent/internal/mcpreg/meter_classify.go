package mcpreg

import (
	"encoding/json"
	"net/http"
	"strings"
)

// Every POST through the relay is sorted before it is forwarded (ADR 0149 decision 1), for every
// definition, so a tool call is counted whether or not the definition is flagged for elicitation.
// The sorting is as strict as the confirmation parser's: a body a lenient server could still read
// as a call the relay did not see (two members of one name, a member spelled in another case, a
// batch, a compressed body) is unclassifiable, never "not a tool call".

type postKind int

const (
	postUnclassifiable postKind = iota
	postRequest
	postNotification
	postResponse
)

// postClass is what one POST body carries. method is set for a request and a notification; tool
// for a tools/call request whose params name one ("" when they do not: it is still a tool call).
type postClass struct {
	kind   postKind
	method string
	tool   string
}

func (c postClass) toolCall() bool { return c.kind == postRequest && c.method == "tools/call" }

// eraWithoutClientResponses is the first protocol era in which a client never POSTs a JSON-RPC
// response: the server's questions come back as input_required results instead (MRTR).
const eraWithoutClientResponses = "2026-07-28"

// classifyPOST sorts one relayed POST body. h is the CLI's request header.
func classifyPOST(h http.Header, body []byte) postClass {
	unclassifiable := postClass{kind: postUnclassifiable}
	if contentEncoded(h) {
		return unclassifiable
	}
	keys, vals, ok := objectMembers(body)
	if !ok || vals == nil || foldDuplicate(keys) ||
		!canonical(keys, "jsonrpc", "id", "method", "params", "result", "error") {
		return unclassifiable
	}
	if v, isStr := jsonString(vals["jsonrpc"]); !isStr || v != "2.0" {
		return unclassifiable
	}
	idRaw, hasID := vals["id"]
	_, hasResult := vals["result"]
	_, hasError := vals["error"]
	if mraw, hasMethod := vals["method"]; hasMethod {
		method, isStr := jsonString(mraw)
		if !isStr || method == "" || hasResult || hasError {
			return unclassifiable
		}
		params, hasParams := vals["params"]
		if !hasID {
			// Every MCP notification is named notifications/…; a request method without an id (a
			// tools/call a lenient server would still run) is not one.
			if !strings.HasPrefix(method, "notifications/") || hasParams && firstByte(params) != '{' {
				return unclassifiable
			}
			return postClass{kind: postNotification, method: method}
		}
		if _, ok := idKey(idRaw); !ok {
			return unclassifiable
		}
		c := postClass{kind: postRequest, method: method}
		if method == "tools/call" {
			c.tool = toolCallName(params)
		}
		return c
	}
	// A response: an id and exactly one of result and error, in an era where a client sends one.
	if !hasID || hasResult == hasError {
		return unclassifiable
	}
	if hasResult && firstByte(vals["result"]) != '{' || hasError && !rpcErrorShape(vals["error"]) {
		return unclassifiable
	}
	if _, ok := idKey(idRaw); !ok {
		return unclassifiable
	}
	if v := strings.TrimSpace(h.Get("Mcp-Protocol-Version")); v >= eraWithoutClientResponses {
		return unclassifiable
	}
	return postClass{kind: postResponse}
}

// toolCallName is params.name when params is one object that spells it plainly.
func toolCallName(params json.RawMessage) string {
	if firstByte(params) != '{' {
		return ""
	}
	keys, vals, ok := objectMembers(params)
	if !ok || vals == nil || foldDuplicate(keys) || !canonical(keys, "name") {
		return ""
	}
	name, _ := jsonString(vals["name"])
	return name
}

// rpcErrorShape reports a JSON-RPC error object: an integer code and a string message.
func rpcErrorShape(raw json.RawMessage) bool {
	keys, vals, ok := objectMembers(raw)
	if !ok || vals == nil || foldDuplicate(keys) || !canonical(keys, "code", "message", "data") {
		return false
	}
	var code int64
	if c := firstByte(vals["code"]); c != '-' && (c < '0' || c > '9') || json.Unmarshal(vals["code"], &code) != nil {
		return false
	}
	_, isStr := jsonString(vals["message"])
	return isStr
}
