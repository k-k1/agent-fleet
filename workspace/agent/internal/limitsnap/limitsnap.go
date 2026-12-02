// Package limitsnap builds the limit snapshot the Agent adds to GET /sessions for the CP's
// limit board (ADR 0111 decision 6).
//
// Building it only reads what the kinds' collectors have already captured: a statusLine
// capture, a rollout, an app-server push, a cache the usage chip filled. Nothing here fetches,
// execs or asks a host, because the reaper's sweep is serial and waits on this response.
//
// Coverage is claude, codex and muse windows, copilot credit pools and agy's group windows
// (ADR 0148 decision 5). Every other kind is absent. A kind absent from the snapshot is unknown
// to the CP, never "available".
package limitsnap

import (
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
)

// Version is the snapshot's wire version (limitwire).
const Version = limitwire.Version

// The envelope types live in limitwire, which the usage chips share.
type (
	Snapshot = limitwire.Snapshot
	Kind     = limitwire.Kind
	Unit     = limitwire.Unit
)

// sources is decision 6's P1 coverage. A var so a test can stand in for the collectors.
var sources = map[string]func() limitobs.Reading{
	"claude":  claude.LimitReading,
	"codex":   codex.LimitReading,
	"muse":    muse.LimitReading,
	"copilot": copilot.LimitReading,
	"agy":     agy.LimitReading,
}

// Build reads every covered kind once.
//
// Every kind whose account can be named is reported, with or without units: an epoch-only
// entry is what tells the CP that the account changed (or signed out) before anything of the
// new one was observed. Only a kind that cannot name its account at all is left out, without
// touching its epoch ledger. Units observed before the current account was first seen are
// dropped (limitepoch).
func Build(now time.Time) Snapshot {
	return build(func() time.Time { return now })
}

// build is Build with the clock a login is stamped by. The production caller passes the real
// one, read when each account is recognised: a time taken once before the loop would sit earlier
// than a login recognised while another kind was being read.
func build(clock func() time.Time) Snapshot {
	s := Snapshot{V: Version, Kinds: map[string]Kind{}}
	for kind, read := range sources {
		if c, ok := limitwire.Capture(kind, read, clock); ok {
			s.Kinds[kind] = c.Kind
		}
	}
	return s
}

// cacheTTL bounds how often Build runs. The codex rollout scan reads files, and the reaper is
// not the only caller that might ask; 20 s is well under the reaper's one-minute sweep.
const cacheTTL = 20 * time.Second

var cache struct {
	sync.Mutex
	at   time.Time
	snap Snapshot
}

// Cached is Build at most once per cacheTTL.
func Cached(now time.Time) Snapshot {
	cache.Lock()
	defer cache.Unlock()
	if cache.at.IsZero() || now.Sub(cache.at) >= cacheTTL || now.Before(cache.at) {
		cache.snap, cache.at = build(time.Now), now
	}
	return cache.snap
}
