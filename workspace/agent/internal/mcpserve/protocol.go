package mcpserve

import (
	"bytes"
	"encoding/json"
)

// The MCP framing these servers need, kept to what they answer. It mirrors the af server's
// (internal/mcpx/mcp_stdio.go) on purpose, including the stateless era's required list fields
// (ttlMs, cacheScope): a client that misses one drops the whole server. It is a copy rather
// than an import because mcpx launches the servers built on this package.

const (
	protocolLegacy = "2025-06-18" // echoed back to clients that send initialize

	metaProtocolVersion = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo      = "io.modelcontextprotocol/clientInfo"
	metaClientCaps      = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo      = "io.modelcontextprotocol/serverInfo"

	errUnsupportedVersion = -32022
	errMethodNotFound     = -32601
	errInvalidParams      = -32602
)

// supportedVersions is what server/discover advertises, newest first.
var supportedVersions = []string{"2026-07-28", "2025-11-25", protocolLegacy}

// initializeVersions are the versions an initialize request may negotiate: the stateless era
// has no initialize.
var initializeVersions = []string{"2025-11-25", protocolLegacy}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (r rpcReq) isNotification() bool {
	id := bytes.TrimSpace(r.ID)
	return len(id) == 0 || string(id) == "null"
}

func rpcResult(id json.RawMessage, result any) []byte {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return b
}

func rpcError(id json.RawMessage, code int, msg string, data any) []byte {
	e := map[string]any{"code": code, "message": msg}
	if data != nil {
		e["data"] = data
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": e})
	return b
}

// validateMeta checks a stateless-era request's `_meta`; stop=true means resp is the whole
// answer (nil for a notification). A request without the version key is from the initialize
// era and passes.
func validateMeta(req rpcReq) (resp []byte, stop bool) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &p)
	}
	raw, ok := p.Meta[metaProtocolVersion]
	if !ok {
		return nil, false
	}
	fail := func(code int, msg string, data any) ([]byte, bool) {
		if req.isNotification() {
			return nil, true
		}
		return rpcError(req.ID, code, msg, data), true
	}
	// A version key that is there but not a version is a malformed request, not one from the
	// initialize era: passing it would skip the checks below.
	var ver string
	if json.Unmarshal(raw, &ver) != nil || ver == "" {
		return fail(errInvalidParams, "_meta field "+metaProtocolVersion+" must be a version string", nil)
	}
	supported := false
	for _, v := range supportedVersions {
		supported = supported || v == ver
	}
	if !supported {
		return fail(errUnsupportedVersion, "unsupported protocol version: "+ver,
			map[string]any{"supported": supportedVersions, "requested": ver})
	}
	// clientCapabilities must be an object; clientInfo is optional and, when sent, an object
	// too. Refusing a request for a missing clientInfo would hide every tool from a client
	// that leaves it out.
	if caps := bytes.TrimSpace(p.Meta[metaClientCaps]); len(caps) == 0 || caps[0] != '{' {
		return fail(errInvalidParams, "_meta field "+metaClientCaps+" must be an object", nil)
	}
	if info, ok := p.Meta[metaClientInfo]; ok {
		if b := bytes.TrimSpace(info); len(b) == 0 || b[0] != '{' {
			return fail(errInvalidParams, "_meta field "+metaClientInfo+" must be an object", nil)
		}
	}
	return nil, false
}
