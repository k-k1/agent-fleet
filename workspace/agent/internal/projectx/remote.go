package projectx

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
)

// remoteKey turns a remote address into what the store keeps: a hash of its canonical form, ""
// for no address. A remote can carry a credential in more places than can be listed (an https
// password, a query, an argument of an ext:: transport), and the key is only ever compared.
func remoteKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(canonicalRemote(raw)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// canonicalRemote gives the ssh and https forms of one address the same text, so that a clone
// made over the other one is recognised. Whatever may name another repository stays apart: the
// case of the path, a port that is not the default one, a login other than git (its home can be
// part of the path), and every form not known here, which is kept as it is written.
func canonicalRemote(raw string) string {
	scheme, user, host, port, path := "", "", "", "", ""
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return raw
		}
		scheme, host, port, path = strings.ToLower(u.Scheme), u.Hostname(), u.Port(), u.EscapedPath()
		if u.RawQuery != "" {
			path += "?" + u.RawQuery
		}
		user = u.User.Username()
	} else {
		// scp-like: [user@]host:path. A slash before the colon makes it a local path, and a
		// second colon a transport (ext::…) or an IPv6 host.
		before, after, ok := strings.Cut(raw, ":")
		if !ok || strings.Contains(before, "/") || strings.HasPrefix(after, ":") || strings.Contains(before, "[") {
			return raw
		}
		scheme, host, path = "ssh", before, after
		if at := strings.LastIndex(before, "@"); at >= 0 {
			user, host = before[:at], before[at+1:]
		}
	}
	defaults := map[string]string{"https": "443", "http": "80", "ssh": "22"}
	def, known := defaults[scheme]
	if !known {
		return raw
	}
	out := strings.ToLower(host)
	if port != "" && port != def {
		out = scheme + "://" + out + ":" + port
	}
	if scheme == "ssh" && user != "" && user != "git" {
		out = user + "@" + out
	}
	return out + "/" + strings.TrimSuffix(strings.Trim(path, "/"), ".git")
}
