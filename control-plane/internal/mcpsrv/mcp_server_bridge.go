package mcpsrv

// MCP registry bridge — the internal (per-membership token) face of tenant-distributed
// MCP servers (docs/log/48 P4 + ADR0031). It mirrors the memo / schedule bridges
// (internal/memosrv/bridge.go / internal/schedsrv/bridge.go): the Workspace agent has no user session, so it
// authenticates to /internal/mcp-servers with an MCP TOKEN injected into its container
// (AF_MCP_TOKEN). The token carries the membership id plus a truncated HMAC tag and is a
// SEPARATE credential from the memo / schedule / git tokens, so a leak is scoped to
// reading this tenant's distributed MCP definitions.
//
// CP maps token -> membership -> tenant (never client-supplied), so a member can only
// ever pull their OWN tenant's set. That matters more here than for memo/schedule: the
// response can carry tenant credentials (the headers of a user_secret=0 server), so a
// client-chosen tenant id would be a cross-tenant secret read.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func MCPSignKey(master32 []byte) []byte {
	mac := hmac.New(sha256.New, master32)
	mac.Write([]byte("af-mcp-token-sign/v1"))
	return mac.Sum(nil)
}

// MintMCPToken returns the deterministic MCP registry token for a membership. Format:
// "afm_" + b64url(membershipID) + "." + tag. Deterministic, so re-injecting it on every
// container start is idempotent (same as the memo / schedule / internal-git tokens).
func MintMCPToken(signKey []byte, membershipID string) string {
	return "afm_" + base64.RawURLEncoding.EncodeToString([]byte(membershipID)) + "." + mcpTokenTag(signKey, membershipID)
}

func mcpTokenTag(signKey []byte, membershipID string) string {
	mac := hmac.New(sha256.New, signKey)
	mac.Write([]byte(membershipID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// VerifyMCPToken checks the tag and returns the embedded membership id. It does NOT
// resolve tenant/role — that is a live store lookup by the caller, so a revoked
// membership stops working immediately rather than until the token rotates.
func VerifyMCPToken(signKey []byte, token string) (membershipID string, ok bool) {
	body, hasPrefix := strings.CutPrefix(strings.TrimSpace(token), "afm_")
	if !hasPrefix {
		return "", false
	}
	dot := strings.LastIndexByte(body, '.')
	if dot < 0 {
		return "", false
	}
	idRaw, err := base64.RawURLEncoding.DecodeString(body[:dot])
	if err != nil || len(idRaw) == 0 {
		return "", false
	}
	mid := string(idRaw)
	if !hmac.Equal([]byte(body[dot+1:]), []byte(mcpTokenTag(signKey, mid))) {
		return "", false
	}
	return mid, true
}

// mcpTokenMembership authenticates a /internal/mcp-servers request by its Bearer MCP
// token and resolves the live membership (a revoked membership -> 401). Tenant comes
// from the live store, never from the request.
func (a ServerAPI) mcpTokenMembership(r *http.Request) (store.MembershipView, *APIError) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	key, ok := a.cp.BridgeKeyFor(r.Context(), MCPSignKey(a.cp.TokenSignMaster()), tok)
	if !ok {
		return store.MembershipView{}, &APIError{http.StatusUnauthorized, "unauthenticated", "invalid mcp token"}
	}
	mid, ok := VerifyMCPToken(key, tok)
	if !ok {
		return store.MembershipView{}, &APIError{http.StatusUnauthorized, "unauthenticated", "invalid mcp token"}
	}
	mv, ok, err := a.cp.Store().GetMembershipByID(r.Context(), mid)
	if err != nil {
		return store.MembershipView{}, internalErr(err)
	}
	if !ok {
		return store.MembershipView{}, &APIError{http.StatusUnauthorized, "unauthenticated", "membership not active"}
	}
	return mv, nil
}

// WithMCPToken adapts a membership-scoped handler to the internal token face.
func (a ServerAPI) WithMCPToken(h func(http.ResponseWriter, *http.Request, store.MembershipView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mv, aerr := a.mcpTokenMembership(r)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		h(w, r, mv)
	}
}
