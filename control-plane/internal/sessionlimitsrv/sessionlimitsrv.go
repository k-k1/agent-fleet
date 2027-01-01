// Package sessionlimitsrv serves the member's concurrent-session limit to their Agent:
//
//	member's Agent ──(AF_SESSION_LIMIT_TOKEN)──▶ GET /internal/session-limit   (every minute)
//
// A session that starts or resumes another one talks to the Agent directly, so the Control Plane
// cannot check those itself; the Agent judges them with this number.
package sessionlimitsrv

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// EnvToken is the Workspace's variable for the bridge credential.
	EnvToken = "AF_SESSION_LIMIT_TOKEN"
	// BridgePath is the Agent's pull.
	BridgePath = "/internal/session-limit"
)

// CP is what the endpoint needs from the Control Plane.
type CP interface {
	Store() store.Store
	SigningRoot() []byte
	VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool)
	// SessionLimit is the limit that applies to the member, 0 for none.
	SessionLimit(ctx context.Context, membershipID, tenantID string) (int, error)
}

type limitWire struct {
	Limit int `json:"limit"`
}

// Register adds the Agent's route.
func Register(mux *http.ServeMux, cp CP) {
	mux.HandleFunc("GET "+BridgePath, func(w http.ResponseWriter, r *http.Request) { pull(w, r, cp) })
}

// pull answers the token's member. The membership is looked up live, so a removed member stops
// receiving answers. An error is an error and never 0: the Agent keeps its copy on one, and would
// lift the limit on a 0.
func pull(w http.ResponseWriter, r *http.Request, cp CP) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	mid, ok := cp.VerifyBridge(r.Context(), SignKey(cp.SigningRoot()), tok, VerifyToken)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "invalid session limit token")
		return
	}
	mv, ok, err := cp.Store().GetMembershipByID(r.Context(), mid)
	if err != nil {
		internal(w, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "membership not active")
		return
	}
	n, err := cp.SessionLimit(r.Context(), mid, mv.TenantID)
	if err != nil {
		internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, limitWire{Limit: n})
}

// SignKey derives the bridge token's key from the CP's signing root.
func SignKey(master32 []byte) []byte {
	mac := hmac.New(sha256.New, master32)
	mac.Write([]byte("af-session-limit-token-sign/v1"))
	return mac.Sum(nil)
}

// MintToken returns the deterministic bridge token for a membership: "afl_" + b64url(membership
// id) + "." + tag. Its own credential: a leak reads that member's session limit and nothing else.
func MintToken(signKey []byte, membershipID string) string {
	return "afl_" + base64.RawURLEncoding.EncodeToString([]byte(membershipID)) + "." + tokenTag(signKey, membershipID)
}

func tokenTag(signKey []byte, membershipID string) string {
	mac := hmac.New(sha256.New, signKey)
	mac.Write([]byte(membershipID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// VerifyToken checks the tag and returns the membership id.
func VerifyToken(signKey []byte, token string) (string, bool) {
	body, ok := strings.CutPrefix(strings.TrimSpace(token), "afl_")
	if !ok {
		return "", false
	}
	dot := strings.LastIndexByte(body, '.')
	if dot < 0 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body[:dot])
	if err != nil || len(raw) == 0 {
		return "", false
	}
	mid := string(raw)
	if !hmac.Equal([]byte(body[dot+1:]), []byte(tokenTag(signKey, mid))) {
		return "", false
	}
	return mid, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorWire struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorWire{errorBody{code, message}})
}

func internal(w http.ResponseWriter, err error) {
	log.Printf("session limit: %v", err)
	writeErr(w, http.StatusInternalServerError, "internal", "could not read the session limit")
}
