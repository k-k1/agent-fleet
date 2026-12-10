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
//
// Covered: the connection test, its metadata lookups, the sign-in's rediscovery, the
// registration, token and revocation requests of a catalog definition, and the relay's calls to
// it.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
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

// catalogAllowLocal lets loopback addresses through the address rule, for the tests, whose
// servers listen on 127.0.0.1; every other blocked range stays blocked. Never set outside tests.
var catalogAllowLocal = false

// catalogRefused counts connections the address rule refused; tests read it.
var catalogRefused atomic.Int64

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

// catalogProxy is the proxy the environment names for a request (nil: none). Read once, as
// net/http's ProxyFromEnvironment is. A test replaces it.
var catalogProxy = sync.OnceValue(func() func(*url.URL) (*url.URL, error) {
	return httpproxy.FromEnvironment().ProxyFunc()
})

// guardedDial resolves addr and connects to the first allowed address it names, refusing the
// whole name when any address it resolves to is blocked (a name that also points inside is not
// a public server's). The resolved address is the one dialled, so the answer checked is the
// answer used.
func guardedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s: no address", host)
	}
	for _, ip := range ips {
		if catalogAddrBlocked(ip) && !(catalogAllowLocal && ip.Unmap().IsLoopback()) {
			catalogRefused.Add(1)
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

// catalogRT sends each request either through the proxy the environment chooses for it, or
// directly under guardedDial. Only a request for which a proxy was actually chosen skips the
// address rule, and its transport dials nothing but that proxy: the allowlist there decides.
type catalogRT struct {
	direct *http.Transport
	mu     sync.Mutex
	viaPx  map[string]*http.Transport // proxy URL -> transport that dials only it
	tune   func(*http.Transport)
}

func (c *catalogRT) RoundTrip(req *http.Request) (*http.Response, error) {
	px, err := catalogProxy()(req.URL)
	if err != nil {
		return nil, err
	}
	if px == nil {
		return c.direct.RoundTrip(req)
	}
	return c.proxied(px).RoundTrip(req)
}

func (c *catalogRT) proxied(px *url.URL) *http.Transport {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.viaPx[px.String()]; ok {
		return t
	}
	port := px.Port()
	if port == "" {
		port = "80"
		if px.Scheme == "https" {
			port = "443"
		}
	}
	only := net.JoinHostPort(px.Hostname(), port)
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = func(*http.Request) (*url.URL, error) { return px, nil }
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != only {
			return guardedDial(ctx, network, addr)
		}
		return (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	}
	if c.tune != nil {
		c.tune(t)
	}
	c.viaPx[px.String()] = t
	return t
}

// catalogTransport is the round tripper with the catalog rules; tune, when set, adjusts each
// underlying transport (keep-alives, compression).
func catalogTransport(tune func(*http.Transport)) http.RoundTripper {
	d := http.DefaultTransport.(*http.Transport).Clone()
	d.Proxy = nil
	d.DialContext = guardedDial
	if tune != nil {
		tune(d)
	}
	return &catalogRT{direct: d, viaPx: map[string]*http.Transport{}, tune: tune}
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

// catalogClient is an http.Client with the catalog rules that follows redirects within the
// origin only.
func catalogClient(tune func(*http.Transport)) *http.Client {
	return &http.Client{Transport: catalogTransport(tune), CheckRedirect: sameOriginRedirects}
}

// oauthClient is oauthHTTP, under the catalog's network rules for a catalog definition's
// requests to its authorization server (registration, token, revocation). Redirects stay
// refused, as for every request to an authorization server.
func oauthClient(ctx context.Context) *http.Client {
	c := oauthHTTP()
	if catalogNet(ctx) {
		c.Transport = catalogTransport(nil)
	}
	return c
}
