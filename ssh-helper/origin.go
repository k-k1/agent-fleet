package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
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
		host = strings.ToLower(host)
		for _, r := range host {
			if r > 0x7e || r <= 0x20 {
				return "", errors.New("use the ASCII (punycode) form of the host name")
			}
		}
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

// isLoopbackHost is true for localhost and loopback literals, never for a name that merely
// starts with one.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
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
// known_hosts, whatever host name the OpenSSH alias happens to use.
func hostAlias(origin string) string {
	h := origin[strings.Index(origin, "://")+3:]
	h = strings.NewReplacer(":", "-", "[", "", "]", "").Replace(h)
	return "af-ssh-" + h
}
