package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/control-plane/internal/workitemsrv"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Bitbucket OAuth (Authorization Code Grant). The Control Plane owns the public
// callback (the Agent is internal-only), so it generates the authorize URL with
// a CSRF state, handles the redirect, exchanges the code for tokens, and hands
// them to the Agent to store + install the refreshing credential helper.
//
// No auth exemption is needed for the callback: it's a browser redirect that
// carries the CP session cookie (the user is signed in to the Console), so
// authGate lets it through like any other authenticated request.

const bbAuthorizeURL = "https://bitbucket.org/site/oauth2/authorize"

// bbTokenURL is a var, not a const, for one reason: the refresh bridge
// (git_oauth_bridge.go) is a real HTTP conversation with retry and status handling, and
// the only honest way to pin that behaviour is to point it at a stub server.
var bbTokenURL = "https://bitbucket.org/site/oauth2/access_token"

// bbHTTPClient bounds the call OUT to bitbucket.org and to Atlassian's token endpoint
// (http.DefaultClient has no timeout — same reasoning as oidcHTTPClient). Those calls carry
// client_secret, Basic client credentials and refresh_token bodies, so redirectpolicy keeps
// them on the endpoint's own origin and refuses to re-send a POST. It is not for the CP→Agent
// leg: that one goes through agentHTTPClient, whose Transport carries the Cloud Map
// fallback (agent_dial.go). Using the default client there made the save fail with
// "no such host" for every workspace created after the CP task started.
var bbHTTPClient = redirectpolicy.Client(20 * time.Second)

// upstreamTokenErr maps a failed token-endpoint call to an apiError. A refused redirect is
// deterministic, so it is answered 500, which the Agent does not retry (it retries 502/503/504
// only); any other transport failure stays a 502 under unreachableCode.
func upstreamTokenErr(unreachableCode, provider string, err error) *apiError {
	if redirectpolicy.IsRefused(err) {
		return &apiError{http.StatusInternalServerError, provider + "_redirect_refused", err.Error()}
	}
	return &apiError{http.StatusBadGateway, unreachableCode, err.Error()}
}

type bbState struct {
	user   string // identity user key
	tenant string // selected tenant (X-AF-Tenant) at start time
	// tenantID is the RESOLVED tenant, and it is what the callback looks the OAuth app
	// up by. It has to be carried rather than re-derived: the callback is a plain
	// browser redirect from bitbucket.org with no X-AF-Tenant header, so re-resolving
	// there would land on whatever tenant happens to come first for this person and
	// exchange the code against another tenant's app (docs/log/71 §71.5).
	tenantID string
	// identityID and membershipID name the member who started the flow. The callback is a
	// browser redirect behind authGate, but the state alone does not say whose browser
	// carries it, so these are what the session is checked against and where the tokens are
	// delivered: a flow finished in another member's session would otherwise store the
	// provider account in that member's workspace.
	identityID, membershipID string
	created                  time.Time
}

// bbFlowRegistry owns the in-flight OAuth CSRF states. They live in process memory, so
// running more than one CP instance needs either sticky routing or the states moved to the
// DB (P3-7).
type bbFlowRegistry struct {
	mu     sync.Mutex
	states map[string]bbState // csrf state -> {user, tenant, created}
}

// put registers a new flow state, reaping entries older than 10 minutes.
func (b *bbFlowRegistry) put(state string, s bbState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, old := range b.states {
		if time.Since(old.created) > 10*time.Minute {
			delete(b.states, k)
		}
	}
	b.states[state] = s
}

// take consumes a flow state (single use — the callback deletes it).
func (b *bbFlowRegistry) take(state string) (bbState, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.states[state]
	delete(b.states, state)
	return s, ok
}

var bbFlows = &bbFlowRegistry{states: map[string]bbState{}}

// bbCallbackBind authorizes a Bitbucket / Jira callback and resolves the destination
// workspace from the membership recorded at start. A non-empty message is the page to show,
// and nothing may have been exchanged or stored by then. An absent, expired or other member's
// session fails closed; so does a membership that is no longer active, or one whose tenant
// rules (sign-in method, network) the current session and address do not meet.
func (c config) bbCallbackBind(r *http.Request, st bbState, t bbStrings) (*resolved, string) {
	ident, ok := c.mcpClientCallbackCaller(r)
	if !ok || st.identityID == "" || ident.ID != st.identityID {
		return nil, t.sessionMismatch
	}
	res, aerr := c.mgr.resolveByMembershipBrowser(r.Context(), st.identityID, st.membershipID)
	if aerr != nil {
		return nil, t.workspaceResolveFailed + aerr.message
	}
	return res, ""
}

func (c config) bbRedirectURI() string {
	return c.mgr.gitOAuthRedirectURI(gitOAuthBitbucket)
}

func (c config) handleBitbucketOAuthStart(w http.ResponseWriter, r *http.Request) {
	// The flow is keyed by the person's real user_key, not by sanitizeUser(email):
	// since docs/log/61 §61.5 an identity keeps its key when the IdP changes the email,
	// so the two can differ, and the callback would otherwise resolve a DIFFERENT
	// workspace and install the token there. The membership comes from the same
	// resolution so the tenant carried into the callback is the one the Console is
	// actually showing.
	id := c.mgr.resolveIdentity(r)
	if id.key == "" {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	ident, mv, aerr := c.mgr.resolveMembership(r.Context(), id.key, id.email, tenantSel(r))
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// docs/log/71: the OAuth app is the TENANT's, registered by its administrator. No env
	// fallback — "not configured" here means this tenant has no app, and the Console
	// says so pointing at the tenant admin rather than at the operator. Only the key is
	// read: the callback re-reads the row for the secret, so the client secret never
	// has to survive in the flow state.
	key, _, ok, err := c.mgr.gitOAuthApp(r.Context(), mv.TenantID, gitOAuthBitbucket)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant has no Bitbucket OAuth app (a tenant administrator registers it in tenant settings)"})
		return
	}
	// ★ A missing PUBLIC_BASE_URL is a DIFFERENT failure and must not be reported as
	// "not configured": the app is registered, and the tenant administrator would go
	// re-enter a setting that is already correct. This one is the operator's — the code
	// grant has nowhere to come back to without a public base.
	redirect := c.bbRedirectURI()
	if redirect == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_public_base_url",
			"the Bitbucket code grant needs a callback URL, but this deployment has no PUBLIC_BASE_URL set — ask the operator"})
		return
	}
	state := randHex(16)
	bbFlows.put(state, bbState{
		user: ident.UserKey, tenant: tenantSel(r), tenantID: mv.TenantID,
		identityID: ident.ID, membershipID: mv.MembershipID, created: time.Now(),
	})

	au := bbAuthorizeURL + "?client_id=" + url.QueryEscape(key) +
		"&response_type=code&state=" + url.QueryEscape(state) +
		"&redirect_uri=" + url.QueryEscape(redirect)
	writeJSON(w, http.StatusOK, map[string]any{"authorize_url": au})
}

func (c config) handleBitbucketOAuthCallback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	t := oauthCallbackText(auth.PreferredUILang(r), "Bitbucket") // ja/en by Accept-Language

	st, ok := bbFlows.take(state)
	if !ok {
		bbCallbackPage(w, t.stateMismatch)
		return
	}
	// Before anything is exchanged or stored: the browser must be the member who started
	// the flow, and the tokens go to the workspace of the membership recorded at start.
	res, msg := c.bbCallbackBind(r, st, t)
	if msg != "" {
		bbCallbackPageLink(w, msg, t.backLink)
		return
	}
	if code == "" {
		bbCallbackPage(w, t.noCode)
		return
	}

	// The app is the one the tenant registered, resolved through the tenant carried in
	// the state (see bbState.tenantID).
	key, secret, ok, err := c.mgr.gitOAuthApp(r.Context(), st.tenantID, gitOAuthBitbucket)
	if err != nil || !ok {
		bbCallbackPage(w, t.notConfigured)
		return
	}

	// Exchange the code for tokens (Basic auth = consumer key:secret).
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.bbRedirectURI()}}
	req, _ := http.NewRequest("POST", bbTokenURL, strings.NewReader(form.Encode()))
	req.SetBasicAuth(key, secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	basic := base64.StdEncoding.EncodeToString([]byte(key + ":" + secret))
	resp, err := bbHTTPClient.Do(req)
	if err != nil {
		logTokenExchangeFailure("bitbucket", st.tenantID, 0, nil, err, code, secret, basic)
		bbCallbackPage(w, t.tokenExchangeFailed+err.Error())
		return
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(resp.Body)
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scopes       string `json:"scopes"` // space-separated; the Agent records it for the work-item comment gate
		Error        string `json:"error"`
		ErrorDesc    string `json:"error_description"`
	}
	// rerr is read only when no token came: a body that parsed to an access_token is a
	// success even if the read failed afterwards. Checking it first would change the success path.
	_ = json.Unmarshal(body, &tok)
	if tok.AccessToken == "" {
		// A reset mid-body is a transport failure, whatever the status line said.
		if rerr != nil {
			logTokenExchangeFailure("bitbucket", st.tenantID, 0, nil, rerr, code, secret, basic)
		} else {
			logTokenExchangeFailure("bitbucket", st.tenantID, resp.StatusCode, body, nil, code, secret, basic)
		}
		bbCallbackPage(w, t.tokenExchangeFailed+tok.Error+" "+tok.ErrorDesc)
		return
	}

	// Hand the tokens to the Agent to store + install the refresh helper.
	//
	// ★ key/secret are deliberately NOT sent (docs/log/71 §71.8). They used to ride along so
	// the Agent could run the refresh grant itself, which put the TENANT's client secret
	// in every member's encrypted store. The Agent now posts its refresh token back to
	// /internal/git-oauth/bitbucket/refresh instead (git_oauth_bridge.go).
	payload, _ := json.Marshal(map[string]any{
		"access_token": tok.AccessToken, "refresh_token": tok.RefreshToken,
		"expires_in": tok.ExpiresIn, "scopes": strings.TrimSpace(tok.Scopes),
	})
	rt := res.rt
	// Withdraw the cached posting capability before and after the Agent stores the new token (#2709).
	workitemsrv.ResetCommentCapability(r.Context(), c.mgr.store, res.mv.MembershipID)
	defer workitemsrv.ResetCommentCapability(r.Context(), c.mgr.store, res.mv.MembershipID)
	areq, _ := http.NewRequest("PUT", rt.Endpoint()+"/connections/git/bitbucket/oauth", strings.NewReader(string(payload)))
	areq.Header.Set("Content-Type", "application/json")
	if rt.Token() != "" {
		areq.Header.Set("Authorization", "Bearer "+rt.Token()) // CP↔Agent auth
	}
	aresp, err := agentHTTPClient.Do(areq)
	if err != nil {
		bbCallbackPage(w, t.saveUnreachable+err.Error())
		return
	}
	defer aresp.Body.Close()
	if aresp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(aresp.Body)
		// ★ One upgrade window is visible here. A workspace container started before
		// docs/log/71 runs an Agent that REQUIRES key+secret in this payload and refuses
		// without them, and the raw refusal ("key, secret are required") reads like a
		// configuration mistake the member should fix — which it is not. Matching the
		// old message is a string contract and would normally be avoided, but it only
		// ever improves the wording: behaviour is identical either way, and the check
		// becomes dead code once no pre-docs/log/71 Agent is running.
		if aresp.StatusCode == http.StatusBadRequest && strings.Contains(string(b), "secret are required") {
			bbCallbackPage(w, t.staleAgent)
			return
		}
		bbCallbackPage(w, t.saveFailed+string(b))
		return
	}
	bbCallbackPage(w, t.success)
}

// oauthCallbackText holds the localized strings for the CP-rendered OAuth callback page
// (docs/log/28 P3). The detail-bearing entries are prefixes; the underlying error detail is
// appended verbatim. ja is the default; en is served when Accept-Language prefers
// English (preferredUILang, defined in oauth_google.go).
//
// Parameterized by provider display name because Bitbucket and Jira run the SAME code
// grant with the same failure modes (docs/log/80 §80.17) — two hand-written copies of nine
// strings would drift, and the only per-provider word is the name itself.
type bbStrings struct {
	stateMismatch, noCode, notConfigured, staleAgent                         string
	tokenExchangeFailed, workspaceResolveFailed, saveUnreachable, saveFailed string
	success                                                                  string
	// codeConsumed / tryAgain / backLink serve the Jira callback: the code is single-use,
	// so a retried exchange that Atlassian already honoured can only be fixed by starting
	// over, and the page has to say where.
	codeConsumed, tryAgain, backLink string
	// sessionMismatch is shown when the browser is not signed in as the member who started
	// the connection.
	sessionMismatch string
}

func oauthCallbackText(lang, provider string) bbStrings {
	if lang == "en" {
		return bbStrings{
			stateMismatch:          "Authentication error: state mismatch. Please retry from the Console.",
			noCode:                 "Authentication error: no code (authorization may have been denied).",
			notConfigured:          "This tenant has no " + provider + " OAuth app. Ask a tenant administrator to register one in tenant settings.",
			staleAgent:             "Could not save: this workspace is still running an older agent. Stop and start the workspace, then connect again. (Nothing is misconfigured.)",
			tokenExchangeFailed:    "Token exchange failed: ",
			workspaceResolveFailed: "Failed to resolve the workspace: ",
			saveUnreachable:        "Save failed (can't reach the Workspace Agent — is the Workspace running?): ",
			saveFailed:             "Save failed: ",
			success:                provider + " connection complete. Close this tab and return to the Console.",
			codeConsumed:           provider + " already used this authorization code, or it has expired. Start the connection again from the Console (Settings > Connections).",
			tryAgain:               "This is often a temporary network problem. Start the connection again from the Console (Settings > Connections).",
			backLink:               "Back to the Console",
			sessionMismatch:        "This connection was started by a different account, or your Console session has expired. Nothing was saved. Sign in to the Console as the member who started it, then connect again (Settings > Connections).",
		}
	}
	return bbStrings{
		stateMismatch:          "認証エラー: state が一致しません。Console からやり直してください。",
		noCode:                 "認証エラー: code がありません（承認が拒否された可能性）。",
		notConfigured:          "このテナントの " + provider + " OAuth アプリが見つかりません。テナント設定で登録し直してください。",
		staleAgent:             "ワークスペースが古いまま動いているため保存できませんでした。ワークスペースを一度停止してから起動し直し、もう一度接続してください（設定の誤りではありません）。",
		tokenExchangeFailed:    "トークン交換に失敗: ",
		workspaceResolveFailed: "Workspace の解決に失敗しました: ",
		saveUnreachable:        "保存に失敗（Workspace Agent に到達できません。Workspace は起動していますか）: ",
		saveFailed:             "保存に失敗: ",
		success:                provider + " 接続が完了しました。このタブを閉じて Console に戻ってください。",
		codeConsumed:           provider + " がこの認可コードをすでに使用したか、期限が切れています。Console（設定 > 接続）から接続をやり直してください。",
		tryAgain:               "一時的なネットワークの問題のことがあります。Console（設定 > 接続）から接続をやり直してください。",
		backLink:               "Console に戻る",
		sessionMismatch:        "この接続は別のアカウントで開始されたか、Console のセッションが切れています。何も保存していません。開始した本人として Console にサインインし、もう一度接続してください（設定 > 接続）。",
	}
}

func bbCallbackPage(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><body style=\"font:16px system-ui;padding:2rem;background:#1e1e1e;color:#ddd\">%s</body>", html.EscapeString(msg))
}

// bbCallbackPageLink is bbCallbackPage plus a way back: a member who lands here from the
// provider's redirect has no other tab to return to.
func bbCallbackPageLink(w http.ResponseWriter, msg, linkText string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><body style=\"font:16px system-ui;padding:2rem;background:#1e1e1e;color:#ddd\"><p>%s</p><p><a href=\"/\" style=\"color:#8ab4f8\">%s</a></p></body>",
		html.EscapeString(msg), html.EscapeString(linkText))
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// logTokenExchangeFailure writes one line for a failed authorization-code exchange. The
// member's page shows only the provider's error and error_description, so without this an
// operator cannot tell a provider outage (a 5xx with "server_error") from a misconfigured
// OAuth client (a 401 with "invalid_client"): the status went nowhere.
//
// status is 0 and err is set for a transport failure; otherwise body is the provider's whole
// answer. Only the error code and a bounded error_description are taken from it, never the
// body as a whole, because a 200 without access_token may still carry a refresh token.
// known holds the credentials the request sent (the code, the client secret, the Basic
// value); they, every other string the answer holds, and any long token-shaped run are
// masked.
func logTokenExchangeFailure(provider, tenantID string, status int, body []byte, err error, known ...string) {
	if err != nil {
		log.Printf("oauth token exchange failed: provider=%s tenant=%s transport error: %q",
			provider, tenantID, scrubProviderText(transportErrText(err), 300, known))
		return
	}
	if len(body) > exchangeLogMaxBody {
		log.Printf("oauth token exchange failed: provider=%s tenant=%s status=%d body too large to read (%d bytes)",
			provider, tenantID, status, len(body))
		return
	}
	code, desc, tokens, others, ok := exchangeErrorFields(body)
	if !ok {
		log.Printf("oauth token exchange failed: provider=%s tenant=%s status=%d body not a JSON object (%d bytes)",
			provider, tenantID, status, len(body))
		return
	}
	// The error code is masked against credentials only: an answer that repeats it in
	// another member (error_code) must not hide the one word this line is for.
	known = slices.Concat(known, tokens)
	log.Printf("oauth token exchange failed: provider=%s tenant=%s status=%d error=%q error_description=%q",
		provider, tenantID, status, scrubProviderText(code, 64, known),
		scrubProviderText(desc, 300, slices.Concat(known, others)))
}

// exchangeLogMaxBody bounds what the log reads of an answer. Real error answers are a few
// hundred bytes; masking searches the description once per value the answer holds, so the
// bound keeps a hostile answer's cost to milliseconds. It sits above the 4 KiB the member's
// page is clipped to, so a long but ordinary answer still yields its error code.
const exchangeLogMaxBody = 8 << 10

// exchangeErrorFields reads the top-level members of a JSON object one by one: error and
// error_description matched without regard to case, the last one winning, as
// encoding/json's struct decoding in the callback does. tokens is every string under a key
// naming a credential (credentialKey), duplicates included, whole and split at whitespace so
// "Bearer <token>" masks the token too. others is every other string without whitespace,
// which may be a credential under a name not foreseen; a sentence is left out, so a message
// repeating the description does not blank it. A member of another type is skipped and keeps the rest. Anything but exactly one object (cut short, or
// followed by more data) is not ok, so nothing is taken from it.
func exchangeErrorFields(body []byte) (code, desc string, tokens, others []string, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", "", nil, nil, false
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return "", "", nil, nil, false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return "", "", nil, nil, false
		}
		var v string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
			continue // null decodes into a string without error, and would blank the code
		}
		switch k, _ := kt.(string); {
		case strings.EqualFold(k, "error"):
			code = v
		case strings.EqualFold(k, "error_description"):
			desc = v
		case errorCodeMember(k, v):
			// A diagnostic repeating the code (error_key: "invalid_grant") masks nothing:
			// counted as a credential, its value would blank the code this line is for.
		case credentialKey(k):
			tokens = append(append(tokens, v), strings.Fields(v)...)
		case !strings.ContainsFunc(v, unicode.IsSpace):
			others = append(others, v)
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return "", "", nil, nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", "", nil, nil, false
	}
	return code, desc, tokens, others, true
}

// credentialKey reports a member name that holds a credential whatever its value looks like:
// access_token, Refresh_Token, accessToken, authorization, client_secret, api_key, ...
func credentialKey(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{"token", "auth", "secret", "password", "passwd", "credential", "cookie", "session", "key"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// errorCodeMember reports a member named like an error ("error_key", "error_token_type")
// whose value is shaped like an OAuth error code: lowercase words joined by underscores.
// A credential almost always has digits or mixed case, so one under such a name stays
// masked; a secret of lowercase words only is taken for a code (a heuristic, accepted).
func errorCodeMember(k, v string) bool {
	return strings.HasPrefix(strings.ToLower(k), "error") && errorCodeShape.MatchString(v)
}

var errorCodeShape = regexp.MustCompile(`^[a-z]+(?:_[a-z]+)*$`)

// transportErrText keeps a transport error's kind and drops what the provider chose. A
// *url.Error's URL is the provider's Location on a refused redirect, query and all, so only
// its Op is kept; net/http quotes peer-supplied text inside its errors (a Location it cannot
// parse, a malformed status line), so every quoted part is elided. An HTTPS proxy's CONNECT
// refusal reason is unquoted plain text and stays: the quoted-part rule cannot see it, and
// the proxy and this log are both the operator's.
func transportErrText(err error) string {
	if redirectpolicy.IsRefused(err) {
		return "redirect refused"
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return quotedPart.ReplaceAllString(err.Error(), `"…"`)
	}
	return ue.Op + ": " + quotedPart.ReplaceAllString(ue.Err.Error(), `"…"`)
}

var quotedPart = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// tokenShapedRun is a run long enough to be a token, client secret or code, in base64 or
// base64url. It catches a credential the request did not send, such as one the provider
// echoes from another field.
var tokenShapedRun = regexp.MustCompile(`[A-Za-z0-9_.~+/=-]{24,}`)

// minKnownSecret keeps masking from eating ordinary words when a value is short; anything
// real is far longer.
const minKnownSecret = 6

// scrubProviderText masks the known values and token-shaped runs in s, then cuts it to max
// runes. Every match is marked on s as given and replaced in one pass: masking one value first
// could split another (a code that is a prefix of the secret) into pieces too short to match.
// The marks are one byte per byte of s, however densely the matches overlap. Masking comes
// before the cut so a cut cannot leave the head of a secret too short to match.
func scrubProviderText(s string, max int, known []string) string {
	masked := make([]bool, len(s))
	mark := func(from, to int) {
		for i := from; i < to; i++ {
			masked[i] = true
		}
	}
	for _, k := range knownForms(known) {
		for off := 0; ; {
			i := strings.Index(s[off:], k)
			if i < 0 {
				break
			}
			mark(off+i, off+i+len(k))
			off += i + 1
		}
	}
	for _, m := range tokenShapedRun.FindAllStringIndex(s, -1) {
		mark(m[0], m[1])
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case !masked[i]:
			b.WriteByte(s[i])
		case i == 0 || !masked[i-1]:
			b.WriteString("[redacted]")
		}
	}
	s = b.String()
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// knownForms lists each known value as sent and as the provider may echo it: form-encoded
// (Bitbucket's request body) and JSON-escaped (Jira's). A value with '/' or '+' differs in
// those forms, and the pieces between escapes can be too short to look token-shaped.
func knownForms(known []string) []string {
	var out []string
	for _, k := range known {
		if len(k) < minKnownSecret {
			continue
		}
		j, _ := json.Marshal(k)
		for _, f := range []string{k, url.QueryEscape(k), string(j[1 : len(j)-1])} {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// tokenExchangeError keeps the provider's whole answer next to the error the member's page
// shows, which clips the body: a long but well-formed error answer must still yield its
// error code in the log.
type tokenExchangeError struct {
	err    error
	status int    // 0 for a transport failure
	body   []byte // the answer as read, unclipped
}

func (e *tokenExchangeError) Error() string { return e.err.Error() }
func (e *tokenExchangeError) Unwrap() error { return e.err }
