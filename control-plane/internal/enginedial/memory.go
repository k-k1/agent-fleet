package enginedial

import (
	"context"
	"sync"
	"time"
)

// warmTTL and warmTimeout bound the ONE health call an externally managed engine's `warm`
// costs (ADR 0076 decision 8).
//
// 2 seconds rather than the gateway's 5: the admin list handler is synchronous and the Console
// asks on every load, so a LAN box that is switched off would otherwise hold the whole panel
// for 5 seconds per external row. The 10-second cache is what keeps a panel that polls from
// turning into a dial loop.
const (
	warmTTL     = 10 * time.Second
	warmTimeout = 2 * time.Second
)

// WarmCache is the health answer an external engine's panel row is built from.
type WarmCache struct {
	mu   sync.Mutex
	at   time.Time
	warm bool
}

// Get is the row's health answer, asked again once the last one is too old.
//
// The lock is held ACROSS the call on purpose: two panels loading at once then cost one probe
// rather than two, and the 2-second timeout is what makes that safe to wait behind.
func (w *WarmCache) Get(ctx context.Context, t Target) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.at.IsZero() && time.Since(w.at) < warmTTL {
		return w.warm
	}
	c, cancel := context.WithTimeout(ctx, warmTimeout)
	defer cancel()
	w.warm, w.at = Healthy(c, t), time.Now()
	return w.warm
}

// downTTL is how long the generation path trusts "that box is not answering" before paying for
// the probe again (ADR 0082 unresolved 1). Deliberately the same window as warmTTL: both answer
// "how stale may an observation of an external row be", and two numbers would be two knobs for
// one question.
//
// Measured 2026-09-14, against an operator's LAN host that was switched off, from a container on
// the same network: a connect attempt ended in `No route to host` after 3.05-3.11 s (four
// samples). The two shapes the ADR expected bracket it — a refused connection came back in
// 0.15 ms, and an address that drops the SYN silently held for the full 5.00 s cap — so a
// switched-off machine on a LAN costs 3 seconds, not the 5 the cap suggests, because the kernel
// gives up on ARP first. Without this cache EnsureReady pays that on EVERY picture, in front of
// the preferred route: the fallback to the next provider is supposed to be the cheap part.
const downTTL = warmTTL

// DownCache is the generation path's memory of an external row that was not answering.
// Only a NEGATIVE is cached: a box that has come up must be usable on the next request, so a
// healthy probe clears it rather than being remembered for the window.
type DownCache struct {
	mu   sync.Mutex
	at   time.Time
	down bool
}

// Recently reports whether this row was found unreachable inside the window, which is the
// one case where skipping the probe changes nothing: nothing here can start an external row
// (ADR 0076 decision 4), so the probe's only outcome would be the same refusal.
func (d *DownCache) Recently() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.down && !d.at.IsZero() && time.Since(d.at) < downTTL
}

// Note records what the generation path's health call found. Called for external rows only:
// a managed row that answers nothing is being STARTED, and remembering "down" there would make
// EnsureReady refuse the box it is waiting for.
func (d *DownCache) Note(healthy bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down, d.at = !healthy, time.Now()
}
