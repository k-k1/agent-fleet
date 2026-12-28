// Package ratelimit is the in-memory request budget of the routes a caller reaches without a session
// or before its database work.
package ratelimit

import (
	"net/netip"
	"sync"
	"time"
)

// Limiter is a sliding-window counter per key with a bounded number of keys.
type Limiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	hits    map[string][]time.Time
	// nextSweep is when a full table may next be swept for idle keys: sweeping is a pass over
	// every key under the lock, so a full table pays for it once in a while, not on every call.
	// The price is that keys which expire just after a sweep are only dropped at the next one, so
	// for up to a minute a new key can still be sent to the shared bucket while the table is full.
	nextSweep time.Time
}

// overflowKey is the bucket new keys share while every slot is taken by a busy key.
const overflowKey = "\x00overflow"

// New allows max calls per key within window, and remembers at most maxKeys keys.
func New(max int, window time.Duration, maxKeys int) *Limiter {
	return &Limiter{max: max, window: window, maxKeys: maxKeys, hits: map[string][]time.Time{}}
}

// Allow spends one call of key at now, and reports false when none is left.
func (l *Limiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hits) >= l.maxKeys {
		if !now.Before(l.nextSweep) {
			for k, v := range l.hits { // drop idle keys
				if len(v) == 0 || now.Sub(v[len(v)-1]) > l.window {
					delete(l.hits, k)
				}
			}
			l.nextSweep = now.Add(min(l.window/10, time.Minute))
		}
		if len(l.hits) >= l.maxKeys {
			// Every key is busy: keys that are not known yet share one bucket, instead of the
			// known ones being forgotten (which a flood of new keys could use to reset them).
			if _, known := l.hits[key]; !known {
				key = overflowKey
			}
		}
	}
	recent := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			recent = append(recent, t)
		}
	}
	if len(recent) >= l.max {
		l.hits[key] = recent
		return false
	}
	l.hits[key] = append(recent, now)
	return true
}

// SourceKey is the rate-limit key of one source. An IPv6 subscriber holds a whole /64
// (often more), so keying on the full address would hand one source 2^64 buckets of its own.
func SourceKey(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}
