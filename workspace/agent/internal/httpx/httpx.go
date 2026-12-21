// Package httpx holds the Agent's HTTP helpers: writing and reading JSON, plus the token-gate
// and request-log middlewares.
package httpx

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// RequireToken enforces the CP↔Agent shared token (docs/07 §7.5): the Control
// Plane injects AGENT_TOKEN at container start and presents it as a Bearer on
// every request. /healthz stays open (used for the startup readiness probe).
// If AGENT_TOKEN is unset the gate is disabled — a safety valve for manual
// debugging; the CP always injects one in normal operation.
func RequireToken(next http.Handler) http.Handler {
	token := os.Getenv("AGENT_TOKEN")
	if token == "" {
		log.Printf("WARNING: AGENT_TOKEN unset — CP↔Agent auth disabled (dev only)")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			WriteErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid agent token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func WriteErr(w http.ResponseWriter, status int, code, msg string) {
	WriteJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// DecodeJSON parses the request body into v; on failure it writes the shared
// 400 bad_request response and returns false — the caller just returns.
//
// A body labelled with a non-JSON Content-Type (text/plain, a form type, ...) is refused with 415:
// those are the types a page can send cross-site without a preflight, and the decoder would
// otherwise parse them as JSON. A request with no Content-Type passes: the Control Plane
// enforces application/json on browser writes before relaying (its own gate), and local callers
// of the token-gated Agent API are not browsers.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !jsonContentTypeOK(r) {
		WriteErr(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "request body must be application/json")
		return false
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

// jsonContentTypeOK is false only for a request that declares a Content-Type other than JSON.
func jsonContentTypeOK(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	return ct == "" || isJSONContentType(ct)
}

// StrictJSONError is the stable application error produced by DecodeStrictJSON.
// It is intentionally small so callers can map it through the same WriteErr
// envelope as the rest of the Agent API.
type StrictJSONError struct {
	Status  int
	Code    string
	Message string
}

// DecodeStrictJSON reads one JSON object under a hard wire-size limit. In
// addition to encoding/json's syntax checks it rejects invalid wire UTF-8 and
// lone UTF-16 surrogate escapes before encoding/json can replace them with
// U+FFFD. Unknown fields and a second trailing JSON value are rejected.
func DecodeStrictJSON(r *http.Request, v any, maxBytes int64) *StrictJSONError {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		return &StrictJSONError{
			Status: http.StatusUnsupportedMediaType, Code: "unsupported_media_type",
			Message: "Content-Type must be application/json",
		}
	}
	if r.ContentLength > maxBytes {
		return &StrictJSONError{
			Status: http.StatusRequestEntityTooLarge, Code: "too_large",
			Message: "JSON body exceeds the size limit",
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return &StrictJSONError{Status: http.StatusBadRequest, Code: "bad_request", Message: "cannot read JSON body"}
	}
	if int64(len(body)) > maxBytes {
		return &StrictJSONError{
			Status: http.StatusRequestEntityTooLarge, Code: "too_large",
			Message: "JSON body exceeds the size limit",
		}
	}
	if !utf8.Valid(body) {
		return &StrictJSONError{Status: http.StatusBadRequest, Code: "bad_request", Message: "JSON body is not valid UTF-8"}
	}
	if err := validateJSONSurrogates(body); err != nil {
		return &StrictJSONError{Status: http.StatusBadRequest, Code: "bad_request", Message: err.Error()}
	}

	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &StrictJSONError{Status: http.StatusBadRequest, Code: "bad_request", Message: "invalid JSON body"}
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return &StrictJSONError{Status: http.StatusBadRequest, Code: "bad_request", Message: "JSON body must contain exactly one value"}
	}
	return nil
}

func isJSONContentType(value string) bool {
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil || mediaType != "application/json" {
		return false
	}
	if len(params) == 0 {
		return true
	}
	charset, ok := params["charset"]
	return len(params) == 1 && ok && strings.EqualFold(charset, "utf-8")
}

// validateJSONSurrogates walks JSON string tokens without decoding them. A
// backslash escaped as "\\" is consumed as one escape, so text such as
// "\\ud800" is not mistaken for a Unicode escape.
func validateJSONSurrogates(body []byte) error {
	inString := false
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '"':
			inString = !inString
		case '\\':
			if !inString {
				continue
			}
			i++
			if i >= len(body) {
				return fmt.Errorf("invalid JSON string escape")
			}
			if body[i] != 'u' {
				continue
			}
			code, ok := jsonHex4(body, i+1)
			if !ok {
				return fmt.Errorf("invalid JSON Unicode escape")
			}
			i += 4
			switch {
			case code >= 0xd800 && code <= 0xdbff:
				if i+6 >= len(body) || body[i+1] != '\\' || body[i+2] != 'u' {
					return fmt.Errorf("lone high surrogate in JSON string")
				}
				low, ok := jsonHex4(body, i+3)
				if !ok || low < 0xdc00 || low > 0xdfff {
					return fmt.Errorf("lone high surrogate in JSON string")
				}
				i += 6
			case code >= 0xdc00 && code <= 0xdfff:
				return fmt.Errorf("lone low surrogate in JSON string")
			}
		}
	}
	return nil
}

func jsonHex4(body []byte, start int) (uint16, bool) {
	if start+4 > len(body) {
		return 0, false
	}
	var value uint16
	for _, c := range body[start : start+4] {
		value <<= 4
		switch {
		case c >= '0' && c <= '9':
			value += uint16(c - '0')
		case c >= 'a' && c <= 'f':
			value += uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value += uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

func LogRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, LogURI(r.URL), time.Since(start).Round(time.Millisecond))
	})
}

// LogURI is a request's URI as the access log may show it. A login attempt id (the segment
// after "attempts") is a capability: whoever holds it can read the attempt's sign-in URL
// and, for a Google Cloud login, post its code. Any process that can read the Agent's log
// could otherwise lift it, so it is replaced by its reference (the same SHA-256 prefix the
// login's own log lines and the CP's audit use). The query of a cloud login route is left
// out: nothing there is needed in an access log.
//
// The key after "sessions-idempotency" is replaced the same way: a handoff launch's key
// carries the recipient's take token (issue #2040).
//
// The query of a preview relay request (/proxy/{port}/…) belongs to the app being previewed
// (OAuth callbacks, reset links) and is never logged. Nor is a Teams request's, whose
// message link names the team and the channel. Elsewhere the parameters named in secretQueryKeys are redacted by name.
func LogURI(u *url.URL) string {
	p := u.EscapedPath()
	segs := strings.Split(p, "/")
	// Classify by the decoded path (the mux matches on it: /pr%6fxy/ reaches the preview
	// relay) and print the escaped one.
	dsegs := strings.Split(u.Path, "/")
	login := false
	for _, s := range dsegs {
		if s == "aws-login" || s == "gcp-login" {
			login = true
		}
	}
	for i, s := range segs {
		if (s == "attempts" || s == "sessions-idempotency") && i+1 < len(segs) && segs[i+1] != "" {
			sum := sha256.Sum256([]byte(segs[i+1]))
			segs[i+1] = "ref:" + hex.EncodeToString(sum[:4])
		}
	}
	p = strings.Join(segs, "/")
	if u.RawQuery != "" {
		if login {
			return p + "?…"
		}
		if len(dsegs) > 1 && dsegs[1] == "proxy" {
			return p + "?<redacted>"
		}
		if strings.HasPrefix(u.Path, "/connections/teams/") {
			return p + "?<redacted>"
		}
		return p + "?" + redactQuery(u.RawQuery)
	}
	return p
}

// secretQueryKeys are query parameters that carry a credential wherever they appear.
// The control plane keeps the same list (secretQueryKeys in control-plane/main.go); the
// two modules cannot import each other, so both tests compare their list with
// scripts/fixtures/secret-query-keys.txt.
var secretQueryKeys = map[string]bool{
	"code": true, "state": true, "client_secret": true, "client_assertion": true,
	"access_token": true, "id_token": true, "refresh_token": true, "token": true, "t": true,
	"code_verifier": true, "session_state": true,
}

// redactQuery masks the value of every credential-named parameter. A query that does not
// parse is dropped whole: when in doubt, redact.
func redactQuery(raw string) string {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "<redacted>"
	}
	hit := false
	for k := range q {
		if secretQueryKeys[strings.ToLower(k)] {
			q.Set(k, "<redacted>")
			hit = true
		}
	}
	if !hit {
		return raw
	}
	return q.Encode()
}
