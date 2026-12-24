package teamsx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	// freshWindow is how long an access token must still be good for to be handed out.
	freshWindow = 5 * time.Minute
	renewBudget = 40 * time.Second
)

var bridgeClient = redirectpolicy.Client(30 * time.Second)

// ErrNotConnected and ErrSignInAgain are the answers only the member can change.
var (
	ErrNotConnected = errors.New("Microsoft Teams is not connected")
	ErrSignInAgain  = errors.New("the Microsoft Teams sign-in has ended; connect again in Settings")
)

// BridgeError is a refusal by the Control Plane's token bridge.
type BridgeError struct {
	Status int
	Code   string
	Msg    string
	// AADSTS is Entra's number for a refused token request, 0 for none.
	AADSTS int
}

func (e *BridgeError) Error() string {
	return fmt.Sprintf("token bridge: %d %s: %s", e.Status, e.Code, e.Msg)
}

type tokenIn struct {
	GrantType    string `json:"grantType"`
	State        string `json:"state,omitempty"`
	Code         string `json:"code,omitempty"`
	CodeVerifier string `json:"codeVerifier,omitempty"`
	RefreshToken string `json:"refreshToken,omitempty"`
	ClientID     string `json:"clientId,omitempty"`
	DirectoryID  string `json:"directoryId,omitempty"`
}

type tokenOut struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	Scope        string `json:"scope"`
	ClientID     string `json:"clientId"`
	DirectoryID  string `json:"directoryId"`
	Account      *struct {
		ObjectID string `json:"objectId"`
		Name     string `json:"name"`
		Username string `json:"username"`
	} `json:"account"`
}

func bridgeToken(ctx context.Context, in tokenIn) (tokenOut, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return tokenOut{}, err
	}
	var out tokenOut
	if err := callBridge(ctx, http.MethodPost, "/internal/teams/oauth/token", body, &out); err != nil {
		return tokenOut{}, err
	}
	if out.AccessToken == "" {
		return tokenOut{}, errors.New("token bridge: the answer carries no access token")
	}
	return out, nil
}

// callBridge sends one request to the Control Plane as this workspace.
func callBridge(ctx context.Context, method, path string, body []byte, out any) error {
	data, err := secrets.LoadContext(ctx)
	if err != nil {
		return err
	}
	b := data.GitOAuthBridge
	if b == nil || b.BaseURL == "" || b.Token == "" {
		return errors.New("this workspace has no token bridge to the Control Plane; restart it")
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+b.Token)
	resp, err := bridgeClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				AADSTS  int    `json:"aadsts"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &BridgeError{Status: resp.StatusCode, Code: e.Error.Code, Msg: e.Error.Message, AADSTS: e.Error.AADSTS}
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("token bridge: the answer is not valid JSON")
	}
	return nil
}

// Token returns the confirmed grant with an access token good for freshWindow, renewing it first
// when needed. One renewal runs at a time across processes, and the renewed pair is stored before
// this returns it. The caller must not log it.
func Token(ctx context.Context) (secrets.TeamsGrant, error) {
	data, err := secrets.LoadContext(ctx)
	if err != nil {
		return secrets.TeamsGrant{}, err
	}
	if g, done, err := usable(data.Teams); done {
		return g, err
	}
	// The renewal outlives a caller that gives up: an answer already on its way is still stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewBudget)
	defer cancel()
	var out secrets.TeamsGrant
	err = secrets.WithLockContext(ctx, "teams-refresh", func() error {
		data, err := secrets.LoadContext(ctx)
		if err != nil {
			return err
		}
		g, done, err := usable(data.Teams)
		if done {
			out = g
			return err
		}
		tok, err := bridgeToken(ctx, tokenIn{GrantType: "refresh_token", RefreshToken: g.RefreshToken, ClientID: g.ClientID, DirectoryID: g.DirectoryID})
		var be *BridgeError
		ended := errors.As(err, &be) && (be.Code == "invalid_grant" || be.Code == "app_changed")
		if err != nil && !ended {
			return err
		}
		wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer wcancel()
		return secrets.UpdateContext(wctx, func(s *secrets.Data) error {
			// Disconnected or replaced during the request: the answer belongs to a sign-in that is
			// gone, and the caller asks again for the one in use.
			if s.Teams == nil || s.Teams.SignInID != g.SignInID {
				return ErrSignInAgain
			}
			if ended {
				s.Teams.SignInAgain, s.Teams.AccessToken, s.Teams.RefreshToken, s.Teams.ExpiresAt = true, "", "", 0
				s.Teams.EndedAt, s.Teams.EndedBy = time.Now().Unix(), endedBy(be)
				return nil
			}
			s.Teams.AccessToken, s.Teams.ExpiresAt = tok.AccessToken, time.Now().Unix()+tok.ExpiresIn
			if tok.RefreshToken != "" {
				s.Teams.RefreshToken = tok.RefreshToken
			}
			if tok.Scope != "" {
				s.Teams.Scope = tok.Scope
			}
			out = *s.Teams
			return nil
		})
	})
	if err != nil {
		return secrets.TeamsGrant{}, err
	}
	if out.AccessToken == "" {
		return secrets.TeamsGrant{}, ErrSignInAgain
	}
	return out, nil
}

// endedBy names why a renewal was refused for good, "" when the Control Plane did not say.
func endedBy(e *BridgeError) string {
	switch {
	case e.Code == "app_changed":
		return e.Code
	case e.AADSTS > 0:
		return fmt.Sprintf("AADSTS%d", e.AADSTS)
	}
	return ""
}

// usable reports done when no renewal is needed or possible.
func usable(g *secrets.TeamsGrant) (_ secrets.TeamsGrant, done bool, _ error) {
	switch {
	case g == nil:
		return secrets.TeamsGrant{}, true, ErrNotConnected
	case g.SignInAgain || g.RefreshToken == "":
		return secrets.TeamsGrant{}, true, ErrSignInAgain
	case g.AccessToken != "" && g.ExpiresAt > time.Now().Add(freshWindow).Unix():
		return *g, true, nil
	}
	return *g, false, nil
}
