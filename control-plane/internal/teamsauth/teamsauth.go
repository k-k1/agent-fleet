// Package teamsauth is the Microsoft Entra half of the Teams sign-in (ADR 0154 decision 4): the
// tenant's app and its scopes, one token request, and the check of the ID token. Nothing here
// stores or logs a code or a token.
package teamsauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
)

const graphScope = "https://graph.microsoft.com/"

// LoginBase is a var so tests can stand in for the directory.
var LoginBase = "https://login.microsoftonline.com"

var httpClient = redirectpolicy.Client(20 * time.Second)

// directoryIDRe is a directory's GUID. Only that is accepted: "common", "organizations" and a
// domain name would leave which directory signs in, and which issuer to expect, undecided.
var directoryIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ReadScopes are always asked for. They reach channels only, never a chat (ADR 0154 decision 2).
var ReadScopes = []string{"Team.ReadBasic.All", "Channel.ReadBasic.All", "ChannelMessage.Read.All"}

const PostScope = "ChannelMessage.Send"

// MentionsScope lets the app read the member's own chats. Microsoft refuses a search of messages
// without it, also when only channels are wanted, so it is asked for only where the tenant chose that.
const MentionsScope = "Chat.Read"

// FilesScope reaches every file the member can open. Microsoft refuses a channel's folder with less,
// so it is asked for only where the tenant chose attachments, and only with posting.
const FilesScope = "Files.ReadWrite.All"

// ChatScopes read the member's chats and send to them.
var ChatScopes = []string{MentionsScope, "ChatMessage.Send"}

// ValidDirectoryID reports whether id is a directory's GUID in lower case.
func ValidDirectoryID(id string) bool { return directoryIDRe.MatchString(id) }

// App is a tenant's Entra app, secret unsealed.
type App struct {
	ClientID, Secret, DirectoryID string
	Post, Mentions, Files, Chats  bool
	// SecretRev names Secret in the store, so that a refusal is recorded against the secret it was
	// about and not one saved meanwhile.
	SecretRev string
	// Unattended lets members permit posts without a confirmation each. It asks for no scope.
	Unattended bool
}

func (a App) Endpoint(path string) string {
	return LoginBase + "/" + a.DirectoryID + path
}

func (a App) Scopes() string {
	names := append([]string{}, ReadScopes...)
	if a.Post {
		names = append(names, PostScope)
	}
	if a.Mentions {
		names = append(names, MentionsScope)
	}
	if a.Post && a.Files {
		names = append(names, FilesScope)
	}
	if a.Chats {
		for _, n := range ChatScopes {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	out := "openid profile offline_access"
	for _, n := range names {
		out += " " + graphScope + n
	}
	return out
}

// Nonce ties the ID token to one sign-in. It is derived from the state, so the bridge can
// check it without keeping anything between the two requests.
func Nonce(state string) string {
	sum := sha256.Sum256([]byte("af-teams-nonce/v1\n" + state))
	return hex.EncodeToString(sum[:])
}

// Account is who signed in, from the checked ID token.
type Account struct {
	ObjectID string `json:"objectId"`
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
}

// Codes of an Error that is not a refusal.
const (
	CodeInternal    = "internal"
	CodeUnreachable = "microsoft_unreachable"
	CodeUnavailable = "microsoft_error"
)

// Error is a token request that gave no token. Refused marks an answer that a retry cannot change;
// Code then says who can fix it.
type Error struct {
	Code    string
	Refused bool
	// AADSTS is Entra's number for a refusal, 0 for none.
	AADSTS int
	// SecretExpired says that Entra refused the app's client secret as expired.
	SecretExpired bool
	Err           error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// aadstsSecretExpired is Entra's number for a client secret past its expiry.
const aadstsSecretExpired = 7000222

// Token is the token endpoint's answer.
type Token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	ErrorCodes   []int  `json:"error_codes"`
}

// RequestToken sends one token request and sorts a refusal by who can fix it: the member
// (invalid_grant), an administrator (app_credentials, admin_consent_required), or time. Entra's own
// text is not passed on, only its error word and number.
func RequestToken(ctx context.Context, app App, form url.Values) (Token, *Error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.Endpoint("/oauth2/v2.0/token"), strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, &Error{Code: CodeInternal, Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return Token{}, &Error{Code: CodeUnreachable, Err: err}
	}
	defer resp.Body.Close()
	var out Token
	derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if resp.StatusCode == http.StatusOK && derr == nil && out.AccessToken != "" {
		if out.ExpiresIn <= 0 {
			out.ExpiresIn = 3600
		}
		return out, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || derr != nil || resp.StatusCode == http.StatusOK {
		return Token{}, &Error{Code: CodeUnavailable, Err: fmt.Errorf("Microsoft's token endpoint answered %d", resp.StatusCode)}
	}
	code := "token_exchange_failed"
	switch out.Error {
	case "invalid_client", "unauthorized_client":
		code = "app_credentials"
	case "invalid_grant", "interaction_required":
		code = "invalid_grant"
	case "consent_required":
		code = "admin_consent_required"
	}
	for _, n := range out.ErrorCodes {
		if n == 65001 || n == 90094 {
			code = "admin_consent_required"
		}
	}
	log.Printf("teams oauth: token endpoint refused: status=%d class=%s codes=%v", resp.StatusCode, code, out.ErrorCodes)
	number := 0
	if len(out.ErrorCodes) > 0 {
		number = out.ErrorCodes[0]
	}
	return Token{}, &Error{Code: code, Refused: true, AADSTS: number,
		SecretExpired: slices.Contains(out.ErrorCodes, aadstsSecretExpired), Err: fmt.Errorf("Microsoft refused the request (codes %v)", out.ErrorCodes)}
}

type idClaims struct {
	TID               string `json:"tid"`
	OID               string `json:"oid"`
	Nonce             string `json:"nonce"`
	AZP               string `json:"azp"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
}

// VerifyIDToken checks signature, issuer, audience, time, nonce and directory, and returns the
// account. The keys are read on each sign-in: it is rare, and a cache would have to follow Entra's
// key rotation.
func VerifyIDToken(ctx context.Context, app App, raw, nonce string, now time.Time) (Account, error) {
	if raw == "" || nonce == "" || app.ClientID == "" {
		return Account{}, errors.New("no id_token, nonce or client id")
	}
	tok, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return Account{}, errors.New("not an RS256 token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, app.Endpoint("/discovery/v2.0/keys"), nil)
	if err != nil {
		return Account{}, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return Account{}, fmt.Errorf("signing keys: %w", err)
	}
	defer resp.Body.Close()
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&keys); err != nil || resp.StatusCode != http.StatusOK {
		return Account{}, fmt.Errorf("signing keys: status %d", resp.StatusCode)
	}
	var std jwt.Claims
	var own idClaims
	if err := tok.Claims(&keys, &std, &own); err != nil {
		return Account{}, errors.New("signature not made by the directory's keys")
	}
	if std.Expiry == nil {
		return Account{}, errors.New("no expiry")
	}
	if err := std.ValidateWithLeeway(jwt.Expected{
		Issuer: app.Endpoint("/v2.0"), AnyAudience: jwt.Audience{app.ClientID}, Time: now,
	}, time.Minute); err != nil {
		return Account{}, err
	}
	// Entra issues an ID token to one application. One that names others too, or another authorized
	// party, was not made for this sign-in.
	if len(std.Audience) != 1 || own.AZP != "" && own.AZP != app.ClientID {
		return Account{}, errors.New("issued to another application")
	}
	if subtle.ConstantTimeCompare([]byte(own.Nonce), []byte(nonce)) != 1 {
		return Account{}, errors.New("nonce mismatch")
	}
	if !strings.EqualFold(own.TID, app.DirectoryID) || own.OID == "" {
		return Account{}, errors.New("not an account of the directory")
	}
	return Account{ObjectID: own.OID, Name: own.Name, Username: own.PreferredUsername}, nil
}
