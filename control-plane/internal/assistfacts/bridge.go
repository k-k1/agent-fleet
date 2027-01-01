package assistfacts

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// The Agent writes the day's summary by its own clock (ADR 0159 decision 5), when no view is open that
// would hand it the Control Plane's facts. It then asks for them:
//
//	member's Agent ──(AF_ASSISTANT_TOKEN)──▶ GET /internal/assistant-facts

// EnvToken is the environment variable that carries the bridge token into the workspace.
const EnvToken = "AF_ASSISTANT_TOKEN"

// SignKey derives the bridge token's key from the Control Plane's signing root.
func SignKey(master32 []byte) []byte {
	mac := hmac.New(sha256.New, master32)
	mac.Write([]byte("af-assistant-token-sign/v1"))
	return mac.Sum(nil)
}

// MintToken returns the deterministic bridge token for a membership: "afa_" + b64url(membership
// id) + "." + tag, like the other bridge tokens. Its own credential: a leak reads what waits for that
// member in the Control Plane, and can change one thing, the time zone the start for the daily summary is
// booked in (POST /internal/assistant-switches).
func MintToken(signKey []byte, membershipID string) string {
	return "afa_" + base64.RawURLEncoding.EncodeToString([]byte(membershipID)) + "." + tokenTag(signKey, membershipID)
}

func tokenTag(signKey []byte, membershipID string) string {
	mac := hmac.New(sha256.New, signKey)
	mac.Write([]byte(membershipID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// VerifyToken checks the tag and returns the membership id. Whether the membership is still active is
// looked up by the caller.
func VerifyToken(signKey []byte, token string) (string, bool) {
	body, ok := strings.CutPrefix(strings.TrimSpace(token), "afa_")
	if !ok {
		return "", false
	}
	id, tag, ok := strings.Cut(body, ".")
	if !ok {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || len(raw) == 0 || !hmac.Equal([]byte(tag), []byte(tokenTag(signKey, string(raw)))) {
		return "", false
	}
	return string(raw), true
}
