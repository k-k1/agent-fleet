// Package tokengrant is the Control Plane's side of the token endpoints of Bitbucket and Atlassian:
// the code exchange, the refresh, their retries, and the log line of a failed exchange. It knows no
// tenant and no member; callers bring the app's credentials.
package tokengrant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
)

// BitbucketTokenURL is a var, not a const, for one reason: a refresh is a real HTTP
// conversation with retry and status handling, and the only honest way to pin that behaviour is to
// point it at a stub server.
var BitbucketTokenURL = "https://bitbucket.org/site/oauth2/access_token"

// JiraTokenURL is a var for the same reason BitbucketTokenURL is.
var JiraTokenURL = "https://auth.atlassian.com/oauth/token"

// HTTPClient bounds the call OUT to bitbucket.org and to Atlassian's token endpoint
// (http.DefaultClient has no timeout — same reasoning as oidcHTTPClient). Those calls carry
// client_secret, Basic client credentials and refresh_token bodies, so redirectpolicy keeps
// them on the endpoint's own origin and refuses to re-send a POST. It is not for the CP→Agent
// leg: that one goes through agentHTTPClient, whose Transport carries the Cloud Map
// fallback (agent_dial.go). Using the default client there made the save fail with
// "no such host" for every workspace created after the CP task started.
var HTTPClient = redirectpolicy.Client(20 * time.Second)

// APIError is the CP's API error shape (package main's apiError).
type APIError struct {
	Status  int
	Code    string
	Message string
}

// UpstreamErr maps a failed token-endpoint call to an APIError. A refused redirect is
// deterministic, so it is answered 500, which the Agent does not retry (it retries 502/503/504
// only); any other transport failure stays a 502 under unreachableCode.
func UpstreamErr(unreachableCode, provider string, err error) *APIError {
	if redirectpolicy.IsRefused(err) {
		return &APIError{http.StatusInternalServerError, provider + "_redirect_refused", err.Error()}
	}
	return &APIError{http.StatusBadGateway, unreachableCode, err.Error()}
}

// JiraToken is the answer to a code exchange.
type JiraToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// JiraExchangeCode runs the authorization-code grant. JSON body, not form+Basic.
//
// Transport errors and transient statuses (transientStatus) are retried (JiraExchangeRetry). The code is single-use:
// when Atlassian consumed it and only the response was lost, the retry gets invalid_grant,
// which the callback shows as "start the connection again" (JiraCodeConsumed).
func JiraExchangeCode(ctx context.Context, key, secret, code, redirect string) (JiraToken, error) {
	body, _ := json.Marshal(map[string]string{
		"grant_type": "authorization_code", "client_id": key, "client_secret": secret,
		"code": code, "redirect_uri": redirect,
	})
	status, raw, err := JiraExchangeRetry.post(ctx, body)
	if err != nil {
		return JiraToken{}, &ExchangeError{Err: err}
	}
	var out JiraToken
	_ = json.Unmarshal(raw, &out)
	if out.AccessToken == "" {
		return JiraToken{}, &ExchangeError{Err: &httpStatusError{status, clipBody(raw)}, Status: status, Body: raw}
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	}
	return out, nil
}

// httpStatusError is a refusal by the token endpoint.
type httpStatusError struct {
	code int
	msg  string
}

func (e *httpStatusError) Error() string { return e.msg }

// JiraCodeConsumed reports a permanent refusal of the code itself. The only remedy is a
// fresh authorization, so the page says that instead of echoing the raw body.
func JiraCodeConsumed(err error) bool {
	var se *httpStatusError
	return errors.As(err, &se) && se.code >= 400 && se.code < 500 && strings.Contains(se.msg, "invalid_grant")
}

// JiraRefresh sits in front of every rail refresh once the hour-old access token
// expires, and one blip should not read as "reconnect Jira". Resets come in bursts, so the
// backoff is jittered and grows to seconds (JiraRefreshRetry), bounded by the Agent's
// 20 s call to this bridge.
//
// Retrying with the SAME refresh token is safe for the retry window: Atlassian's rotation
// has a reuse interval (default 10 minutes) during which presenting an already-exchanged
// token does not trip breach detection. If an attempt reached Atlassian and only the
// response was lost, the next one is a reuse inside that interval. A permanent 4xx
// (invalid_grant) returns at once.
func JiraRefresh(ctx context.Context, key, secret, refreshToken string) (RefreshToken, *APIError) {
	payload, _ := json.Marshal(map[string]string{
		"grant_type": "refresh_token", "client_id": key, "client_secret": secret,
		"refresh_token": refreshToken,
	})
	status, b, err := JiraRefreshRetry.post(ctx, payload)
	if err != nil {
		return RefreshToken{}, UpstreamErr("jira_unreachable", "jira", err)
	}
	if status != http.StatusOK {
		if transientStatus(status) {
			return RefreshToken{}, &APIError{http.StatusBadGateway, "jira_error",
				fmt.Sprintf("jira refresh failed: %d", status)}
		}
		return RefreshToken{}, &APIError{http.StatusBadRequest, "invalid_grant",
			fmt.Sprintf("jira refused the refresh (%d): %s", status, clipBody(b))}
	}
	var out RefreshToken
	if derr := json.Unmarshal(b, &out); derr != nil {
		return RefreshToken{}, &APIError{http.StatusBadGateway, "jira_error", derr.Error()}
	}
	if out.AccessToken == "" {
		return RefreshToken{}, &APIError{http.StatusBadGateway, "jira_error", "refresh returned no access_token"}
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	}
	return out, nil
}

// RefreshToken is the wire shape returned to the Agent — deliberately only the fields it
// has to store. The app's key/secret are NOT among them: putting them here would re-create
// the very distribution this bridge removes. Scopes is Bitbucket's own space-separated grant
// ("" when the answer names none, which the Agent reads as "keep what is recorded").
type RefreshToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int64  `json:"expires_in"`
	Scopes       string `json:"scopes,omitempty"`
}

// BitbucketRefresh exchanges a refresh token for a fresh access token.
//
// The retry policy moved here with the grant, and it is the Agent's old one because the
// reason for it is unchanged: this call backs the repo/branch pickers AND the git
// credential helper, so one blip surfaces as an intermittent 401 that a manual retry
// hides. Transient (transport / 429 / 5xx) is retried; a 4xx like invalid_grant is
// permanent — the refresh token was revoked — and returns at once so the caller can
// stop asking and prompt for a reconnect.
func BitbucketRefresh(key, secret, refreshToken string) (RefreshToken, *APIError) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}
	const attempts = 3
	var last *APIError
	for i := 0; i < attempts; i++ {
		if i > 0 {
			time.Sleep(time.Duration(i) * 300 * time.Millisecond)
		}
		req, err := http.NewRequest("POST", BitbucketTokenURL, strings.NewReader(form.Encode()))
		if err != nil {
			return RefreshToken{}, &APIError{http.StatusInternalServerError, "internal", errref.Message(errref.Log(err))}
		}
		req.SetBasicAuth(key, secret)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := HTTPClient.Do(req)
		if err != nil {
			last = UpstreamErr("bitbucket_unreachable", "bitbucket", err)
			if redirectpolicy.IsRefused(err) {
				return RefreshToken{}, last // deterministic, not a blip: do not re-send the secrets
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
				// Reported as invalid_grant so the Agent can tell "reconnect" from
				// "try again later" — it is the difference between prompting the member
				// and silently retrying every git command.
				return RefreshToken{}, &APIError{http.StatusBadRequest, "invalid_grant",
					fmt.Sprintf("bitbucket refused the refresh (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))}
			}
			last = &APIError{http.StatusBadGateway, "bitbucket_error",
				fmt.Sprintf("bitbucket refresh failed: %d", resp.StatusCode)}
			continue
		}
		var out RefreshToken
		derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
		resp.Body.Close()
		if derr != nil {
			return RefreshToken{}, &APIError{http.StatusBadGateway, "bitbucket_error", derr.Error()}
		}
		if out.AccessToken == "" {
			return RefreshToken{}, &APIError{http.StatusBadGateway, "bitbucket_error", "refresh returned no access_token"}
		}
		if out.ExpiresIn <= 0 {
			out.ExpiresIn = 7200
		}
		return out, nil
	}
	return RefreshToken{}, last
}
