package projectx

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
)

// remoteKey turns a remote address into what the store keeps: a hash, "" for no address or one
// that depends on where the folder is. A remote can carry a credential in more places than can be
// listed (an https password, an argument of an ext:: transport), and the key is only ever compared.
//
// Two spellings of one address get two keys: whether git@host:a/b, ssh://git@host/a/b and
// https://host/a/b are one repository is for that server to say. Only the login of an http(s)
// address is left out, since a token in it changes while the repository stays.
func remoteKey(raw string) string {
	if raw == "" || relativePath(raw) {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
		u.User = nil
		raw = u.String()
	}
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// relativePath reports whether git reads the address as a path from the working copy: neither
// absolute nor with a colon before the first slash, which makes it a URL, host:path or transport.
func relativePath(raw string) bool {
	first, _, _ := strings.Cut(raw, "/")
	return !strings.HasPrefix(raw, "/") && !strings.Contains(first, ":")
}
