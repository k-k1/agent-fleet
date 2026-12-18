package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// normalizeOrigin turns what the member typed into the one origin string the Control Plane signs
// and verifies: https, lower-case ASCII host, no default port, no path, query or user part. Plain
// http is accepted only for a host on this machine, because every request that follows carries a
// signature (or a code) that must not cross a network in clear.
func normalizeOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%q is not an Agent Fleet address (expected https://host)", raw)
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("the address must be just the origin, such as https://af.example.com")
	}
	host := u.Hostname()
	if host == "" {
		return "", errors.New("the address has no host")
	}
	loopback := isLoopbackHost(host)
	switch u.Scheme {
	case "https":
	case "http":
		if !loopback {
			return "", errors.New("http:// is only allowed to this machine; use https://")
		}
	default:
		return "", fmt.Errorf("unsupported scheme %q; use https://", u.Scheme)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", errors.New("an address with a zone is not supported")
		}
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		// The Control Plane normalises its public address the same way (IDNA Lookup), so a host
		// typed as Unicode signs the same origin string. Only letters, digits and hyphens
		// survive: net/url also accepts shell metacharacters in a host, and the origin ends up
		// in an ssh config.
		ascii, err := idna.Lookup.ToASCII(strings.ToLower(host))
		if err != nil || !validHostname(ascii) {
			return "", fmt.Errorf("%q is not a valid host name", host)
		}
		host = ascii
	}
	defPort := "443"
	if u.Scheme == "http" {
		defPort = "80"
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("bad port %q", p)
		}
		if p = strconv.Itoa(n); p != defPort {
			host += ":" + p
		}
	}
	return u.Scheme + "://" + host, nil
}

// validHostname accepts dot-separated labels of ASCII letters, digits and inner hyphens.
func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, r := range l {
			if r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
				return false
			}
		}
	}
	return true
}

// isLoopbackHost is true for loopback IP literals only. A name such as "localhost" is resolved at
// dial time, by a hosts file or resolver this program does not control, so it could send a signed
// cleartext request to another machine.
func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkOrigin re-validates an origin read back from disk or built by code. It is the single gate
// every outgoing request passes before a header is signed: a stored origin that was edited to
// plain http must not send a signature across the network.
func checkOrigin(origin string) error {
	n, err := normalizeOrigin(origin)
	if err != nil {
		return err
	}
	if n != origin {
		return fmt.Errorf("origin %q is not in its canonical form", origin)
	}
	return nil
}

// streamURL is the WebSocket URL of /ssh/stream for an origin.
func streamURL(origin string) string {
	if rest, ok := strings.CutPrefix(origin, "https://"); ok {
		return "wss://" + rest + "/ssh/stream"
	}
	return "ws://" + strings.TrimPrefix(origin, "http://") + "/ssh/stream"
}

// hostAlias is the HostKeyAlias for an origin: it names one pinned key in the helper's own
// known_hosts. The origin's hash keeps two origins that differ only in scheme or port apart.
func hostAlias(origin string) string {
	sum := sha256.Sum256([]byte(origin))
	h := origin[strings.Index(origin, "://")+3:]
	h = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, h)
	return "af-ssh-" + truncate(h, 40) + "-" + hex.EncodeToString(sum[:4])
}
