package tokengrant

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
)

// LogExchangeFailure writes one line for a failed authorization-code exchange. The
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
func LogExchangeFailure(provider, tenantID string, status int, body []byte, err error, known ...string) {
	if err != nil {
		log.Printf("oauth token exchange failed: provider=%s tenant=%s transport error: %q",
			provider, tenantID, scrubProviderText(transportErrText(err), 300, known))
		return
	}
	if len(body) > logMaxBody {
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

// logMaxBody bounds what the log reads of an answer. Real error answers are a few
// hundred bytes; masking searches the description once per value the answer holds, so the
// bound keeps a hostile answer's cost to milliseconds. It sits above the 4 KiB the member's
// page is clipped to, so a long but ordinary answer still yields its error code.
const logMaxBody = 8 << 10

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

// ExchangeError keeps the provider's whole answer next to the error the member's page
// shows, which clips the body: a long but well-formed error answer must still yield its
// error code in the log.
type ExchangeError struct {
	Err    error
	Status int    // 0 for a transport failure
	Body   []byte // the answer as read, unclipped
}

func (e *ExchangeError) Error() string { return e.Err.Error() }
func (e *ExchangeError) Unwrap() error { return e.Err }
