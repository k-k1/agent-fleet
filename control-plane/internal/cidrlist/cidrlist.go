// Package cidrlist reads the network lists an operator types and matches an address against them.
package cidrlist

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
)

// Parse normalizes an operator-entered list into prefixes. A bare address
// becomes a single-host prefix (/32, /128). A prefix whose host bits are still set
// (192.0.2.7/24) is MASKED rather than rejected: it is the most common way to write
// "my office network", and silently keeping a value the matcher would treat
// differently is worse than either rejecting or rounding it — so it is rounded and the
// caller is told, by getting back the normalized text to display.
func Parse(s string) ([]netip.Prefix, []string, error) {
	var prefixes []netip.Prefix
	var text []string
	for _, raw := range envx.SplitCSV(s) {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		var p netip.Prefix
		if ip, err := netip.ParseAddr(entry); err == nil {
			p = netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen())
		} else {
			parsed, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, nil, errors.New("not an IP address or CIDR: " + entry)
			}
			p = parsed.Masked()
		}
		prefixes = append(prefixes, p)
		text = append(text, p.String())
	}
	return prefixes, text, nil
}

// Contains reports whether ip falls in one of the prefixes. An empty list is "no
// restriction" and is handled by the caller, not here.
func Contains(ip netip.Addr, prefixes []netip.Prefix) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
