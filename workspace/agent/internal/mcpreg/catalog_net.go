package mcpreg

// The network rules for addresses a public catalog supplies (ADR 0150 decision 5): the remote,
// its protected-resource metadata and the authorization server's metadata. The catalog is
// outside input, so two things the URL syntax cannot show are checked when the connection is
// made:
//
//   - A redirect never leaves the origin the request was sent to. The test vouches for the URL
//     it was given; a server that answers from elsewhere would make the stored definition and
//     the egress hosts name another party than the one tested.
//   - A connection that does not go through the workspace's explicit proxy never reaches a
//     loopback, private, link-local, CGNAT, multicast or unspecified address. Through the proxy,
//     the egress allowlist decides (ADR 0122); NO_PROXY destinations and a workspace without a
//     proxy have nothing else in the way.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"golang.org/x/net/http/httpproxy"
)

type catalogNetKey struct{}

// withCatalogNet marks ctx as working on addresses a catalog supplied: the probe, the metadata
// lookups and the sign-in's rediscovery then use catalogClient's rules.
func withCatalogNet(ctx context.Context) context.Context {
	return context.WithValue(ctx, catalogNetKey{}, true)
}

func catalogNet(ctx context.Context) bool {
	v, _ := ctx.Value(catalogNetKey{}).(bool)
	return v
}

// errCatalogAddress refuses a connection to an address a catalog definition must not reach.
var errCatalogAddress = errors.New("the address is local or private, which a server added from the MCP catalog may not use")

// catalogAllowLocal lets the tests, whose servers listen on 127.0.0.1, through the address rule.
// Never set outside tests.
var catalogAllowLocal = false

// SetCatalogAllowLocal sets catalogAllowLocal and returns the old value. Tests only: another
// package's fake servers listen on 127.0.0.1 too.
func SetCatalogAllowLocal(on bool) bool {
	old := catalogAllowLocal
	catalogAllowLocal = on
	return old
}

// blockedPrefixes are the ranges a catalog address must not reach besides what netip's
// predicates name: CGNAT (RFC 6598), the IPv4 "this network" block, and NAT64's local-use prefix.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

func catalogAddrBlocked(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// proxyAddrs are the host:port of the proxies the environment names. A dial to one of them is a
// proxied request, which the proxy's allowlist governs, and may be to a private address.
func proxyAddrs() map[string]bool {
	cfg := httpproxy.FromEnvironment()
	out := map[string]bool{}
	for _, raw := range []string{cfg.HTTPProxy, cfg.HTTPSProxy} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			if u, err = url.Parse("http://" + raw); err != nil || u.Host == "" {
				continue
			}
		}
		port := u.Port()
		if port == "" {
			port = "80"
			if u.Scheme == "https" {
				port = "443"
			}
		}
		out[net.JoinHostPort(u.Hostname(), port)] = true
	}
	return out
}

// catalogDial resolves addr and connects to the first allowed address it names, refusing the
// whole name when any address it resolves to is blocked (a name that also points inside is not
// a public server's). The resolved address is the one dialled, so the answer checked is the
// answer used.
func catalogDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if catalogAllowLocal || proxyAddrs()[addr] {
		return d.DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else {
		if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s: no address", host)
	}
	for _, ip := range ips {
		if catalogAddrBlocked(ip) {
			return nil, fmt.Errorf("%w: %s", errCatalogAddress, host)
		}
	}
	var last error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// catalogTransport is the default transport with catalogDial.
func catalogTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = catalogDial
	return t
}

// sameOriginRedirects follows a redirect only within the origin of the request that started the
// chain, at most maxMetadataHops times.
func sameOriginRedirects(r *http.Request, via []*http.Request) error {
	start := via[0].URL
	if len(via) > maxMetadataHops || r.URL.Scheme != start.Scheme || r.URL.Host != start.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

// catalogClient is an http.Client with the catalog rules; base, when not nil, is the transport
// to start from (its dialer is replaced).
func catalogClient(base *http.Transport) *http.Client {
	t := catalogTransport()
	if base != nil {
		t = base.Clone()
		t.DialContext = catalogDial
	}
	return &http.Client{Transport: t, CheckRedirect: sameOriginRedirects}
}
