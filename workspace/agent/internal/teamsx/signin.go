// Package teamsx is the member's Microsoft Teams connection (ADR 0154): the sign-in, the grant and
// its renewal. The Control Plane holds the app's secret and the callback; this process holds the
// tokens and sends both token requests through the Control Plane's bridge.
package teamsx

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	// loginTTL matches the lifetime of the Control Plane's state.
	loginTTL  = 10 * time.Minute
	maxLogins = 16
	// pendingTTL is how long a sign-in waits for the member's confirmation.
	pendingTTL = time.Hour
	postScope  = "ChannelMessage.Send"
	// searchScope is what Microsoft requires for a search of messages, besides the one for channels.
	searchScope = "Chat.Read"
	// ConfirmMaxRequest bounds the confirmation's body.
	ConfirmMaxRequest = 1024
)

// logins are the sign-ins under way: the PKCE verifier by state. They are in memory only, so a
// restart of the Agent ends them.
var (
	loginMu sync.Mutex
	logins  = map[string]login{}
	// disconnects counts the disconnects. A code exchange under way when it moves must not store
	// its grant.
	disconnects int
)

type login struct {
	verifier string
	expires  time.Time
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on a supported platform
	}
	return b
}

func putLogin(state string, now time.Time) (challenge string) {
	verifier := base64.RawURLEncoding.EncodeToString(randBytes(32))
	loginMu.Lock()
	defer loginMu.Unlock()
	oldest := ""
	for k, l := range logins {
		if now.After(l.expires) {
			delete(logins, k)
		} else if oldest == "" || l.expires.Before(logins[oldest].expires) {
			oldest = k
		}
	}
	if len(logins) >= maxLogins {
		delete(logins, oldest)
	}
	logins[state] = login{verifier, now.Add(loginTTL)}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// takeLogin also returns the count of disconnects to compare before the grant is stored.
func takeLogin(state string, now time.Time) (string, int, bool) {
	loginMu.Lock()
	defer loginMu.Unlock()
	l, ok := logins[state]
	delete(logins, state)
	return l.verifier, disconnects, ok && !now.After(l.expires)
}

// dropLogins ends every sign-in under way.
func dropLogins() {
	loginMu.Lock()
	defer loginMu.Unlock()
	clear(logins)
	disconnects++
}

func disconnectedSince(n int) bool {
	loginMu.Lock()
	defer loginMu.Unlock()
	return disconnects != n
}

type startIn struct {
	State string `json:"state"`
}

type startOut struct {
	CodeChallenge string `json:"codeChallenge"`
}

// HandleOAuthStart — POST /connections/teams/oauth/start, called by the Control Plane.
func HandleOAuthStart(w http.ResponseWriter, r *http.Request) {
	var in startIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil || in.State == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "state is required")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, startOut{CodeChallenge: putLogin(in.State, time.Now())})
}

type callbackIn struct {
	State string `json:"state"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// HandleOAuthCallback — POST /connections/teams/oauth/callback, called by the Control Plane after
// it checked the browser. The grant it stores waits for a signed confirmation: this route accepts
// the Agent's token, which every session holds, so it must not put an account to use.
func HandleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	var in callbackIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	verifier, seen, ok := takeLogin(in.State, time.Now())
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "state_unknown", "this sign-in is not under way; start it again")
		return
	}
	if in.Error != "" || in.Code == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "authorization_denied", "the sign-in ended without a code")
		return
	}
	tok, err := bridgeToken(r.Context(), tokenIn{GrantType: "authorization_code", State: in.State, Code: in.Code, CodeVerifier: verifier})
	if err == nil && (tok.Account == nil || tok.Account.ObjectID == "" || tok.RefreshToken == "") {
		err = &BridgeError{Code: "failed", Msg: "the answer carries no account or no refresh token"}
	}
	if err != nil {
		code := "failed"
		var be *BridgeError
		if errors.As(err, &be) {
			switch code = be.Code; code {
			case "invalid_grant":
				code = "token_exchange_failed"
			case "not_configured":
				code = "app_changed"
			}
		}
		log.Printf("teams sign-in: code exchange: %v", err)
		httpx.WriteErr(w, http.StatusBadGateway, code, "Microsoft's sign-in could not be completed")
		return
	}
	now := time.Now().Unix()
	g := &secrets.TeamsGrant{
		SignInID: hex.EncodeToString(randBytes(16)), ClientID: tok.ClientID, DirectoryID: tok.DirectoryID,
		ObjectID: tok.Account.ObjectID, Name: tok.Account.Name, Username: tok.Account.Username, Scope: tok.Scope,
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresAt: now + tok.ExpiresIn, ConnectedAt: now,
	}
	var st Status
	err = secrets.Update(func(s *secrets.Data) error {
		if disconnectedSince(seen) {
			return errNoPending
		}
		s.TeamsPending = g
		st = StatusOf(s)
		return nil
	})
	if errors.Is(err, errNoPending) {
		httpx.WriteErr(w, http.StatusConflict, "state_unknown", "Microsoft Teams was disconnected during the sign-in; start it again")
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}

type confirmIn struct {
	SignInID string `json:"signInId"`
}

// HandleConfirm — POST /connections/teams/confirm {signInId}: the grant replaces the one in use. The
// route takes only a request the Control Plane signed for the member (memberorigin.Require): the
// member's own, or the Control Plane's after a sign-in whose Pending is ready.
func HandleConfirm(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in confirmIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.SignInID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "signInId is required")
		return
	}
	var st Status
	err := secrets.Update(func(s *secrets.Data) error {
		p := livePending(s)
		if p == nil || p.SignInID != in.SignInID {
			return errNoPending
		}
		s.Teams, s.TeamsPending = p, nil
		st = StatusOf(s)
		return nil
	})
	switch {
	case errors.Is(err, errNoPending):
		httpx.WriteErr(w, http.StatusConflict, "teams_signin_gone", err.Error())
	case err != nil:
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
	default:
		// A card shows the account it posts as, and that one was just replaced.
		mcpreg.CloseHeld(mcpreg.BuiltinTeams)
		httpx.WriteJSON(w, http.StatusOK, st)
	}
}

var errNoPending = errors.New("this sign-in is no longer waiting for a confirmation; connect again")

// HandleDiscard — DELETE /connections/teams/pending?signInId=: the account shown was the wrong one.
// The grant in use stays, and so does a sign-in newer than the one named.
func HandleDiscard(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("signInId")
	if id == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "signInId is required")
		return
	}
	remove(w, func(s *secrets.Data) {
		if s.TeamsPending != nil && s.TeamsPending.SignInID == id {
			s.TeamsPending = nil
		}
	})
}

// HandleDisconnect — DELETE /connections/teams. Entra has no way for an app to revoke one
// sign-in, so this only deletes the tokens. A sign-in still open in a browser tab ends too; it is
// ended first, so one that stores its grant just before is deleted below.
func HandleDisconnect(w http.ResponseWriter, r *http.Request) {
	dropLogins()
	remove(w, func(s *secrets.Data) { s.Teams, s.TeamsPending = nil, nil })
	mcpreg.CloseHeld(mcpreg.BuiltinTeams)
}

func remove(w http.ResponseWriter, fn func(*secrets.Data)) {
	var st Status
	if err := secrets.Update(func(s *secrets.Data) error { fn(s); st = StatusOf(s); return nil }); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}

// Account is who signed in, for display.
type Account struct {
	Name     string `json:"name"`
	Username string `json:"username"`
}

// Pending is a sign-in that waits for the member's confirmation.
type Pending struct {
	SignInID string  `json:"signInId"`
	Account  Account `json:"account"`
	// Ready says that no other account is in use, so that there is nothing to ask the member.
	Ready bool `json:"ready,omitempty"`
}

// Status is the connection as GET /connections shows it: no token and no expiry.
type Status struct {
	Connected   bool `json:"connected"`
	SignInAgain bool `json:"signInAgain,omitempty"`
	// EndedAt and EndedBy say when and why the sign-in ended (secrets.TeamsGrant).
	EndedAt int64    `json:"endedAt,omitempty"`
	EndedBy string   `json:"endedBy,omitempty"`
	Account *Account `json:"account,omitempty"`
	// CanPost says the grant includes the posting scope, not that the tenant allows posting.
	CanPost     bool     `json:"canPost,omitempty"`
	ConnectedAt int64    `json:"connectedAt,omitempty"`
	Pending     *Pending `json:"pending,omitempty"`
}

func StatusOf(s *secrets.Data) Status {
	var st Status
	if g := s.Teams; g != nil {
		st = Status{Connected: true, SignInAgain: g.SignInAgain, EndedAt: g.EndedAt, EndedBy: g.EndedBy, Account: accountOf(g),
			CanPost: hasScope(g.Scope, postScope), ConnectedAt: g.ConnectedAt}
	}
	if p := livePending(s); p != nil {
		g := s.Teams
		st.Pending = &Pending{p.SignInID, *accountOf(p),
			g == nil || g.ObjectID == p.ObjectID && g.DirectoryID == p.DirectoryID}
	}
	return st
}

// accountOf never answers an empty account: the member is asked to confirm it, and the names are
// optional in Entra's answer.
func accountOf(g *secrets.TeamsGrant) *Account {
	a := &Account{g.Name, g.Username}
	if a.Name == "" && a.Username == "" {
		a.Username = g.ObjectID
	}
	return a
}

func accountLabel(g *secrets.TeamsGrant) string {
	a := accountOf(g)
	if a.Name != "" && a.Username != "" {
		return a.Name + " (" + a.Username + ")"
	}
	return a.Name + a.Username
}

func livePending(s *secrets.Data) *secrets.TeamsGrant {
	if p := s.TeamsPending; p != nil && time.Now().Before(time.Unix(p.ConnectedAt, 0).Add(pendingTTL)) {
		return p
	}
	return nil
}

// DropExpiredPending deletes the tokens of a sign-in nobody confirmed in time.
func DropExpiredPending(s *secrets.Data) {
	if s.TeamsPending == nil || livePending(s) != nil {
		return
	}
	if err := secrets.Update(func(cur *secrets.Data) error {
		cur.TeamsPending = livePending(cur)
		return nil
	}); err != nil {
		log.Printf("teams sign-in: drop an unconfirmed sign-in: %v", err)
	}
}

// hasScope looks in the scopes Entra answered with, which it spells with or without Graph's URL.
func hasScope(granted, name string) bool {
	return slices.ContainsFunc(strings.Fields(granted), func(s string) bool {
		return strings.EqualFold(s[strings.LastIndexByte(s, '/')+1:], name)
	})
}
