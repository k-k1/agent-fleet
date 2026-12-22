package memoref

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// A forge page has to survive the Agent's cleanWorkItemRef with its origin check intact.
const maxForgePage = 1024

var (
	forgeHost = regexp.MustCompile(`^(?:[a-z0-9.-]+|\[[0-9a-f:.]+\])(?::[0-9]{1,5})?$`)
	forgeKey  = regexp.MustCompile(`^([^/]+)/([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+)([#!])([1-9][0-9]{0,9})$`)
	forgeBase = regexp.MustCompile(`^(?:/(?:[A-Za-z0-9._~!$&'()*+,;=:@-]|%(?:[01346-9A-Fa-f][0-9A-Fa-f]|2[0-9A-Da-d]|5[0-9ABabD-Fd-f]))+)*$`)
	escape    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
)

// IsForge reports whether a provider's key names the host but its page names the server.
func IsForge(provider string) bool { return provider == "gitlab" || provider == "gitea" }

// Scope adds the server's base to the identity of a forge note. Its path is case sensitive.
// GitHub, Bitbucket and Jira keep their existing identity.
func Scope(provider, key, page string) string {
	if !IsForge(provider) {
		return ""
	}
	_, base, _ := forgeRef(provider, key, page)
	return base
}

// ForgePage is page when it is the https page of key on a forge, "" otherwise.
func ForgePage(provider, key, page string) string {
	r, _, _ := forgeRef(provider, key, page)
	return r.URL
}

func forgeRef(provider, key, page string) (Ref, string, bool) {
	if len(page) > maxForgePage || strings.ContainsAny(page, " \t\r\n\x00") {
		return Ref{}, "", false
	}
	m := forgeKey.FindStringSubmatch(key)
	if m == nil || (provider == "gitea" && (m[3] != "#" || strings.Count(m[2], "/") != 1)) ||
		strings.Count(m[2], "/") > 20 {
		return Ref{}, "", false
	}
	for _, seg := range strings.Split(m[2], "/") {
		if seg == "." || seg == ".." {
			return Ref{}, "", false
		}
	}
	u, err := url.Parse(page)
	host := canonicalForgeHost(m[1])
	if err != nil || u.Scheme != "https" || u.User != nil || host == "" || canonicalForgeHost(u.Host) != host {
		return Ref{}, "", false
	}
	tails := []string{"/issues/"}
	if provider == "gitlab" {
		tails = []string{"/-/issues/"}
		if m[3] == "!" {
			tails[0] = "/-/merge_requests/"
		}
	} else {
		tails = append(tails, "/pulls/")
	}
	origin, path := "https://"+host, u.EscapedPath()
	if len(origin)+len(path) > maxForgePage {
		return Ref{}, "", false
	}
	for _, ending := range tails {
		tail := "/" + m[2] + ending + m[4]
		base, ok := strings.CutSuffix(path, tail)
		if !ok || !forgeBase.MatchString(base) {
			continue
		}
		for _, seg := range strings.Split(base, "/") {
			if seg == "." || seg == ".." {
				return Ref{}, "", false
			}
		}
		return Ref{provider, host + "/" + m[2] + m[3] + m[4], origin + path}, origin + plainEscapes(base), true
	}
	return Ref{}, "", false
}

// Match the Agent's comparison of valid base paths. Reserved characters keep their escapes.
func plainEscapes(path string) string {
	return escape.ReplaceAllStringFunc(path, func(s string) string {
		n, _ := strconv.ParseUint(s[1:], 16, 8)
		c := byte(n)
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", rune(c)) {
			return string(c)
		}
		return strings.ToUpper(s)
	})
}

func canonicalForgeHost(authority string) string {
	authority = strings.ToLower(authority)
	if !forgeHost.MatchString(authority) {
		return ""
	}
	host, port := authority, ""
	if strings.HasPrefix(host, "[") {
		addr, rest, _ := strings.Cut(host[1:], "]")
		ip, err := netip.ParseAddr(addr)
		if err != nil || !ip.Is6() {
			return ""
		}
		host, port = "["+ip.String()+"]", strings.TrimPrefix(rest, ":")
		if ip.Is4In6() {
			a := ip.As16()
			host = "[::ffff:" + strconv.FormatUint(uint64(a[12])*256+uint64(a[13]), 16) +
				":" + strconv.FormatUint(uint64(a[14])*256+uint64(a[15]), 16) + "]"
		}
	} else {
		host, port, _ = strings.Cut(host, ":")
	}
	if port == "" {
		return host
	}
	p, _ := strconv.Atoi(port)
	if p < 1 || p > 65535 {
		return ""
	}
	if p == 443 {
		return host
	}
	return host + ":" + strconv.Itoa(p)
}
