package main

// Git OAuth refresh bridge — the internal (per-membership token) face of the tenant's
// git provider OAuth app (docs/log/71 §71.8 + ADR0052 decision 7).
//
// Why this exists at all. Bitbucket access tokens expire in ~2h, so something has to
// run the refresh grant, and that grant is Basic-authenticated with the OAuth app's
// key:secret. Until now the CP handed key AND secret to the workspace at connect time
// and the Agent refreshed on its own — which meant the TENANT's client secret was
// copied into every one of its members' encrypted stores, readable by anyone with a
// shell in their own container. That was tolerable while the app belonged to the
// deployment operator; once it belongs to a tenant administrator (docs/log/71) it is their
// credential sitting on other people's disks.
//
// So the refresh moves here: the Agent posts the REFRESH TOKEN, the CP adds the app's
// secret and talks to bitbucket.org.
//
// Note what did NOT move. The refresh token itself stays in the workspace — the CP
// does not store it, and this endpoint does not remember it. That keeps the standing
// rule that the CP passes credentials through without holding them (docs/build/08), and
// it is the reason the split is "the tenant's secret here, the member's token there"
// rather than "all of it here".
//
// The Agent authenticates with AF_GIT_OAUTH_TOKEN, a per-membership deterministic HMAC
// token injected at container start — the same shape as the memo / schedule / MCP /
// docs bridges, and a SEPARATE credential from all of them so a leak is scoped to
// "refresh this member's git token".

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
)

func gitOAuthSignKey(master32 []byte) []byte {
	mac := hmac.New(sha256.New, master32)
	mac.Write([]byte("af-git-oauth-token-sign/v1"))
	return mac.Sum(nil)
}

// mintGitOAuthToken returns the deterministic refresh-bridge token for a membership.
// Format: "afo_" + b64url(membershipID) + "." + tag. Deterministic, so re-injecting it
// on every container start is idempotent (same as the other bridges).
func mintGitOAuthToken(signKey []byte, membershipID string) string {
	return "afo_" + base64.RawURLEncoding.EncodeToString([]byte(membershipID)) + "." + gitOAuthTokenTag(signKey, membershipID)
}

func gitOAuthTokenTag(signKey []byte, membershipID string) string {
	mac := hmac.New(sha256.New, signKey)
	mac.Write([]byte(membershipID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// verifyGitOAuthToken checks the tag and returns the embedded membership id. It does
// NOT resolve tenant/role — that is a live store lookup by the caller, so a revoked
// membership stops refreshing immediately rather than when the token rotates.
func verifyGitOAuthToken(signKey []byte, token string) (membershipID string, ok bool) {
	body, hasPrefix := strings.CutPrefix(strings.TrimSpace(token), "afo_")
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
	if !hmac.Equal([]byte(body[dot+1:]), []byte(gitOAuthTokenTag(signKey, mid))) {
		return "", false
	}
	return mid, true
}

type gitOAuthBridgeAPI struct{ mgr *manager }

func newGitOAuthBridgeAPI(m *manager) gitOAuthBridgeAPI { return gitOAuthBridgeAPI{m} }

// withGitOAuthToken adapts a membership-scoped handler to the internal token face.
func (a gitOAuthBridgeAPI) withGitOAuthToken(h func(http.ResponseWriter, *http.Request, store.MembershipView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mid, ok := a.mgr.verifyBridge(r.Context(), gitOAuthSignKey(a.mgr.tokenSigningRoot()), tok, verifyGitOAuthToken)
		if !ok {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid git oauth token"})
			return
		}
		mv, ok, err := a.mgr.store.GetMembershipByID(r.Context(), mid)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if !ok {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "membership not active"})
			return
		}
		h(w, r, mv)
	}
}

// refreshBitbucket (POST /internal/git-oauth/bitbucket/refresh) runs the refresh grant
// with the caller's OWN tenant's app.
//
// The tenant comes from the token → membership → store, never from the request. A
// client-chosen tenant would be a cross-tenant use of somebody else's OAuth app.
func (a gitOAuthBridgeAPI) refreshBitbucket(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	body.RefreshToken = strings.TrimSpace(body.RefreshToken)
	if body.RefreshToken == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "refresh_token is required"})
		return
	}
	key, secret, ok, err := a.mgr.gitOAuthApp(r.Context(), mv.TenantID, gitOAuthBitbucket)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		// The tenant removed the app after this member connected. Their existing token
		// keeps working until it expires and then stops — say which, because "clone
		// suddenly asks for a password" is otherwise unattributable.
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant no longer has a Bitbucket OAuth app, so the token cannot be refreshed"})
		return
	}
	tok, aerr := tokengrant.BitbucketRefresh(key, secret, body.RefreshToken)
	if aerr != nil {
		writeAPIErr(w, grantErr(aerr))
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

// refreshJira (POST /internal/git-oauth/jira/refresh) is the same grant for Jira's 3LO
// app. It exists separately from refreshBitbucket for one reason only: the request shape
// differs (JSON body with client_id/client_secret vs form + Basic auth).
//
// Atlassian ROTATES the refresh token — every refresh returns a new one and retires
// the old. The Agent must persist what comes back; dropping it strands the connection at
// the next expiry with no way to renew. (Bitbucket may or may not rotate, so the Agent's
// store-what-you-get behaviour already covers both.)
func (a gitOAuthBridgeAPI) refreshJira(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	body.RefreshToken = strings.TrimSpace(body.RefreshToken)
	if body.RefreshToken == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "refresh_token is required"})
		return
	}
	key, secret, ok, err := a.mgr.gitOAuthApp(r.Context(), mv.TenantID, gitOAuthJira)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant no longer has a Jira OAuth app, so the token cannot be refreshed"})
		return
	}
	tok, aerr := tokengrant.JiraRefresh(r.Context(), key, secret, body.RefreshToken)
	if aerr != nil {
		writeAPIErr(w, grantErr(aerr))
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

// grantErr is e in this package's error type. A nil e has to come out as nil.
func grantErr(e *tokengrant.APIError) *apiError {
	if e == nil {
		return nil
	}
	return &apiError{e.Status, e.Code, e.Message}
}
