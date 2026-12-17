// Package forgehost spells the authority of a connected forge (GitLab, Gitea / Forgejo) one way.
//
// A forge's host[:port] is the key of its connection, git's `host=`, and the first part of a link
// key, a saved query and a watch. One server can be written several ways ("host:08443" and
// "host:8443", "[2001:DB8:0::1]" and "[2001:db8::1]", with or without :443), so every one of those
// readers spells it with Canon before comparing, and looks a connection up with Find. The spelling
// is the one a browser's URL has: the Console compares against that, and cannot be asked.
//
// It imports nothing of this module, so the session, watch and gitx packages can all use it.
package forgehost

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Pattern matches a host Canon has spelled, as a part of a larger regular expression. It has no
// capturing group. What is in the brackets still has to be an address: see Valid.
const Pattern = `(?:[a-z0-9.-]+|\[[0-9a-f:.]+\])(?::[0-9]{1,5})?`

// Canon spells hostport, an https URL's authority without userinfo: lower case, no port when it is
// 443, no leading zeros in a port, and an IPv6 address as RFC 5952 has it, except that an
// IPv4-mapped one is in hexadecimal as a browser writes it. What it cannot read as a host and a port
// (a port out of range, an address with a zone) is returned in lower case and otherwise as given,
// so it equals nothing but itself.
func Canon(hostport string) string {
	raw := strings.ToLower(strings.TrimSpace(hostport))
	host, port, ok := split(raw)
	if !ok {
		return raw
	}
	if strings.HasPrefix(host, "[") {
		a, ok := parseV6(host)
		if !ok {
			return raw
		}
		host = "[" + spellV6(a) + "]"
	}
	if port == 443 {
		return host
	}
	return host + ":" + strconv.Itoa(port)
}

// Same reports whether a and b name one server.
func Same(a, b string) bool { return Canon(a) == Canon(b) }

// Valid reports whether the brackets of host, when it has any, hold an IPv6 address without a zone.
// A zone names an interface of one machine, so it cannot be part of a server's name.
func Valid(host string) bool {
	if !strings.HasPrefix(host, "[") {
		return !strings.ContainsAny(host, "[]")
	}
	h, _, ok := split(host)
	if !ok {
		return false
	}
	_, ok = parseV6(h)
	return ok
}

// Find is the key of m that names the server host does, among the entries ok accepts: host as it is
// written, else its one spelling, else another spelling of it. The written one comes first because a
// store from before the spelling was shared can hold "host:08443", and even both.
func Find[V any](m map[string]V, host string, ok func(V) bool) (key string, found bool) {
	canon := Canon(host)
	for _, k := range []string{host, strings.ToLower(host), canon} {
		if v, has := m[k]; has && ok(v) {
			return k, true
		}
	}
	for k, v := range m {
		if ok(v) && Canon(k) == canon && (!found || k < key) { // the first by name: map order is random
			key, found = k, true
		}
	}
	return key, found
}

// split takes "host", "host:port", "[v6]" or "[v6]:port" apart, brackets kept; an absent or empty
// port is 443. ok is false for anything else.
func split(hostport string) (host string, port int, ok bool) {
	host, rest := hostport, ""
	if strings.HasPrefix(hostport, "[") {
		end := strings.IndexByte(hostport, ']')
		if end < 0 {
			return "", 0, false
		}
		host, rest = hostport[:end+1], hostport[end+1:]
		if rest != "" && rest[0] != ':' {
			return "", 0, false
		}
	} else if i := strings.IndexByte(hostport, ':'); i >= 0 {
		host, rest = hostport[:i], hostport[i:]
	}
	digits := strings.TrimPrefix(rest, ":")
	if host == "" {
		return "", 0, false
	}
	if digits == "" {
		return host, 443, true
	}
	if strings.Trim(digits, "0123456789") != "" {
		return "", 0, false
	}
	port, err := strconv.Atoi(digits)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return host, port, true
}

func parseV6(bracketed string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(strings.Trim(bracketed, "[]"))
	return a, err == nil && a.Is6() && a.Zone() == ""
}

func spellV6(a netip.Addr) string {
	if a.Is4In6() {
		b := a.As16()
		return fmt.Sprintf("::ffff:%x:%x", uint16(b[12])<<8|uint16(b[13]), uint16(b[14])<<8|uint16(b[15]))
	}
	return a.String()
}
