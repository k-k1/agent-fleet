// Package publicip tells whether an address is on the public internet.
package publicip

import "net/netip"

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Is reports whether ip is a public unicast address. The carrier-grade NAT range is not.
func Is(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !ip.IsMulticast() && !ip.IsUnspecified() && !cgnat.Contains(ip)
}
