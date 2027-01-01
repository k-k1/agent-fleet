package assistsrc

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The scanner behind Problem reads a line of `name = "value"`. In JSON a quote stands between the
// name and the colon, so a password is not seen there: parsed JSON is judged member by member.

var (
	// secretKeys end the name of a member whose value is a credential. "token" alone is matched
	// whole, because page and sync tokens are not secrets.
	secretKeys = []string{"password", "passwd", "passphrase", "secret", "apikey", "secretkey", "privatekey",
		"accesstoken", "authtoken", "refreshtoken", "bearertoken", "sessiontoken"}
	secretExact = map[string]bool{"token": true, "pwd": true, "authorization": true, "cookie": true,
		"credential": true, "credentials": true}

	// quotedSecretRE finds the same members in text that does not parse.
	quotedSecretRE = regexp.MustCompile(`(?i)["'](?:api[_-]?key|(?:client[_-]?)?secret|secret[_-]?key|private[_-]?key|(?:access|refresh|auth)[_-]?token|password|passwd|authorization)["']\s*:\s*["'][^"'\n]{4,}["']`)
)

const minSecretValue = 4

func secretKey(name string) bool {
	n := strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(strings.ToLower(name))
	if secretExact[n] {
		return true
	}
	for _, k := range secretKeys {
		if strings.HasSuffix(n, k) {
			return true
		}
	}
	return false
}

// secret reports whether text holds what looks like a credential.
func (s *Service) secret(text []byte) bool {
	if s.Problem != nil && s.Problem(string(text)) != "" {
		return true
	}
	if quotedSecretRE.Match(text) || signedURL(string(text)) {
		return true
	}
	// A whole-result record is the text followed by the structured form: every value is read.
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	for {
		var v any
		if dec.Decode(&v) != nil {
			return false
		}
		if s.secretValue("", v, 0) {
			return true
		}
	}
}

func (s *Service) secretValue(name string, v any, depth int) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s.secretValue(k, e, depth) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if s.secretValue(name, e, depth) {
				return true
			}
		}
	case json.Number:
		return secretKey(name) && len(x) >= minSecretValue
	case string:
		if secretKey(name) && len(x) >= minSecretValue || signedURL(x) {
			return true
		}
		if s.Problem != nil && (s.Problem(x) != "" || name != "" && s.Problem(name+`="`+x+`"`) != "") {
			return true
		}
		// JSON carried as a string.
		if t := strings.TrimSpace(x); depth < 2 && (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) {
			if inner, err := decode([]byte(t)); err == nil {
				return s.secretValue(name, inner, depth+1)
			}
		}
	}
	return false
}

var (
	urlRE = regexp.MustCompile("(?i)\\bhttps?://[^\\s\"'<>`\\\\]+")
	// credentialParams name the parts of a URL that let whoever holds it in, beside secretKey's:
	// signatures of signed links among them.
	credentialParams = map[string]bool{"sig": true, "signature": true, "key": true, "auth": true, "code": true,
		"jwt": true, "sas": true, "id_token": true}
)

// signedURL reports whether text holds a URL with a credential in its query or fragment.
func signedURL(text string) bool {
	for _, raw := range urlRE.FindAllString(text, -1) {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.User != nil {
			return true
		}
		for _, part := range []string{u.RawQuery, u.EscapedFragment()} {
			// ParseQuery keeps what it can read of a query it cannot read whole.
			values, _ := url.ParseQuery(part)
			for name, v := range values {
				n := strings.ToLower(name)
				if (credentialParams[n] || secretKey(n) || strings.HasPrefix(n, "x-amz-") || strings.HasPrefix(n, "x-goog-")) &&
					slices.ContainsFunc(v, func(s string) bool { return len(s) >= minSecretValue }) {
					return true
				}
			}
		}
	}
	return false
}
