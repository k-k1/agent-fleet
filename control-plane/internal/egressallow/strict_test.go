package egressallow

import (
	"errors"
	"net/netip"
	"testing"
	"time"
)

// TestStrictAddrRefused: the special-use ranges AddrRefused lets through as global unicast are
// refused by the strict check, IPv4-mapped spellings included; real public addresses pass both,
// and AddrRefused itself is unchanged for them (a DNS64 network still reaches NAT64 through it).
func TestStrictAddrRefused(t *testing.T) {
	special := []string{
		"192.0.2.1", "198.51.100.7", "203.0.113.9", "192.88.99.1", "::ffff:192.0.2.1",
		"64:ff9b::7f00:1", "64:ff9b::a00:1", "64:ff9b:1::1", "100::1", "100:0:0:1::1",
		"2001::1", "2001:0:4136:e378::1", "2001:db8::1", "2002:7f00:1::1", "2002:a00:1::1",
		"3fff::1", "5f00::1", "fec0::1",
	}
	for _, s := range special {
		a := netip.MustParseAddr(s)
		if !StrictAddrRefused(a) {
			t.Errorf("StrictAddrRefused(%s) = false", s)
		}
	}
	// Control: these pass AddrRefused, so the strict set is what refuses them.
	for _, s := range []string{"192.0.2.1", "64:ff9b::a00:1", "2002:a00:1::1", "2001:db8::1"} {
		if AddrRefused(netip.MustParseAddr(s)) {
			t.Errorf("AddrRefused(%s) = true: the scoped guard changed the shared one", s)
		}
	}
	for _, s := range []string{"10.0.0.1", "127.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "fe80::1"} {
		if !StrictAddrRefused(netip.MustParseAddr(s)) {
			t.Errorf("StrictAddrRefused(%s) = false: it must refuse what AddrRefused refuses", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111", "2a00:1450:4001:80b::200e", "::ffff:1.1.1.1"} {
		if StrictAddrRefused(netip.MustParseAddr(s)) {
			t.Errorf("StrictAddrRefused(%s) = true for a public address", s)
		}
	}
}

// TestStrictClientRefusesAtDial: the strict client refuses a special-use address at the dial,
// before any connection; the shared client would try to connect.
func TestStrictClientRefusesAtDial(t *testing.T) {
	_, err := NewStrictPublicOnlyClient(2 * time.Second).Get("http://192.0.2.1:9/")
	if err == nil || !errors.Is(err, ErrRefusedAddr) {
		t.Fatalf("strict client: %v", err)
	}
}
