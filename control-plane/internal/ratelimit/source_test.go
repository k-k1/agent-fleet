package ratelimit

import (
	"net/netip"
	"strconv"
	"testing"
	"time"
)

func TestSourceKeyGroupsIPv6By64(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"2001:db8:1:2::1", "2001:db8:1:2:ffff:ffff:ffff:ffff", true},
		{"2001:db8:1:2::1", "2001:db8:1:3::1", false},
		{"192.0.2.1", "192.0.2.2", false},
		{"::ffff:192.0.2.1", "192.0.2.1", true},
	} {
		got := SourceKey(netip.MustParseAddr(c.a)) == SourceKey(netip.MustParseAddr(c.b))
		if got != c.same {
			t.Errorf("%s vs %s: same=%v, want %v", c.a, c.b, got, c.same)
		}
	}
	// End to end: the limit applies across one /64.
	rl := New(2, time.Hour, 100)
	now := time.Now()
	ok := 0
	for i := 0; i < 6; i++ {
		if rl.Allow(SourceKey(netip.MustParseAddr("2001:db8:9:9::"+strconv.Itoa(i+1))), now) {
			ok++
		}
	}
	if ok != 2 {
		t.Errorf("%d registrations allowed across one /64, want 2", ok)
	}
}
