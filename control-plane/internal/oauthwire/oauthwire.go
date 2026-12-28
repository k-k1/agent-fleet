// Package oauthwire is what the OAuth servers and clients of the Control Plane share: random values
// and the hash they are stored under, the PKCE syntax, and the first check of a redirect URI.
package oauthwire

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
)

// Random is n random bytes in unpadded base64url.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("oauthwire: crypto/rand: " + err.Error()) // no sane way to carry on without entropy
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Hash is what a code or a token is stored under.
func Hash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// ValidPKCEChallenge reports whether s can be an S256 code_challenge.
func ValidPKCEChallenge(s string) bool {
	if len(s) != 43 { // base64url of a SHA-256 digest, unpadded
		return false
	}
	for _, c := range []byte(s) {
		if !isPKCEChar(c) || c == '.' || c == '~' {
			return false
		}
	}
	return true
}

func isPKCEChar(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}

// ValidPKCEVerifier reports whether s has the syntax of a code_verifier (RFC 7636 section 4.1).
func ValidPKCEVerifier(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		if !isPKCEChar(c) {
			return false
		}
	}
	return true
}

// ParseCanonicalRedirect is the first cut every redirect_uri ACL makes (the dev IdP's and the
// /mcp authorization server's): backslash, fragment, userinfo, whitespace and opaque forms are
// refused outright. The callers then compare the host as written, never a normalised form.
func ParseCanonicalRedirect(raw string) (*url.URL, bool) {
	if raw == "" || strings.ContainsAny(raw, "\\#\r\n\t ") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

// CallbackHost is what an error page may say about a rejected redirect_uri: its host and nothing
// else (no path, query or userinfo, which can carry a state or a secret). This is a trusted
// screen, so only a plain ASCII host name (letters, digits, '.', '-', an optional port, a bracketed
// IPv6 literal) is shown: a non-ASCII host could read as an instruction, and a truncated one would
// hide the real domain. Anything else, or longer than a DNS name can be, comes back empty.
func CallbackHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || len(u.Host) > 253 {
		return ""
	}
	for _, c := range u.Host {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".-:[]", c)
		if !ok {
			return ""
		}
	}
	return u.Host
}

// NoStore keeps an answer that carries a token or a code out of every cache.
func NoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}
