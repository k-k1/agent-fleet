package sessionx

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionlimit"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The member's limit on sessions that run at the same time (internal/sessionlimit). The Control
// Plane checks it for what the Console creates; a session that starts or resumes another one
// talks to the Agent directly, so the Agent checks it too, and it is the one place that sees both.
//
// Lock order: sessionQuota.mu and spawnInflight.mu (the child slot and the count of starts,
// session_spawn.go) are never held together. A spawn takes its slot first, lets that lock go, then
// takes its place here; a refusal here gives the slot and the start back (claimPlace).
//
// Judging and reserving are one step under sessionQuota.mu. Every launch that adds a running
// session claims a place, a person's included, so that two starts at once cannot both take the
// last one. Only some are judged: a person's Start, and the input a person types into a stopped
// session, go on over the limit.

// errCodeQuotaSessions is the Control Plane's code for the same refusal, so the Console words
// both alike.
const errCodeQuotaSessions = "quota_sessions"

var sessionQuota = struct {
	mu sync.Mutex
	// inflight counts the launches that hold a place, by session name; "" is a create that has
	// not named its session yet.
	inflight map[string]int
}{inflight: map[string]int{}}

var (
	quotaLimit       = sessionlimit.Current
	quotaLatestLimit = sessionlimit.Latest
	quotaRunning     = runningMeteredSessions
)

// runningMeteredSessions names the running sessions that count: what the Control Plane counts on
// GET /sessions, shell and SSM left out.
func runningMeteredSessions() map[string]bool {
	live := tmuxx.LiveSessionNames()
	out := map[string]bool{}
	for _, m := range session.ListMetas() {
		if m.Archived || unmeteredKind(m.Kind) {
			continue
		}
		if live[m.Name] || (m.DriverKind() == session.DriverManaged && managedAlive(m)) {
			out[m.Name] = true
		}
	}
	return out
}

func unmeteredKind(kind string) bool { return kind == session.KindShell || kind == session.KindSSM }

// quotaClaim is one launch's place. A nil claim is a launch that takes none.
type quotaClaim struct {
	name string
	done bool
}

// claimSessionPlace takes a place for a launch of a session of this kind, or refuses it. name is
// "" for a create that has none yet. judged is a start nobody pressed: only that one is refused.
//
// Call it only for a session that is not running, and release it once the session runs (or did
// not start). Never inside the launch gate: it runs tmux.
func claimSessionPlace(kind, name string, judged bool) (*quotaClaim, *SpawnRefusal) {
	if unmeteredKind(kind) {
		return nil, nil
	}
	if !judged {
		return takePlace(name), nil
	}
	limit := quotaLimit()
	c, running := judgeAndTakePlace(name, limit)
	if c == nil {
		limit = quotaLatestLimit()
		c, running = judgeAndTakePlace(name, limit)
	}
	if c != nil {
		return c, nil
	}
	return nil, &SpawnRefusal{Status: http.StatusTooManyRequests, Code: errCodeQuotaSessions,
		Message: fmt.Sprintf("同時に動かせるセッション数の上限に達しているため、開始できません（稼働中 %d 本、上限 %d）。"+
			"自分の子セッションが稼働中なら終わるのを待つか stop_session で止めてください（終わった子は archive_child_session でアーカイブできます）。そうでなければ利用者に伝えてください。"+
			"空きができるまで繰り返し試さないでください", running, limit)}
}

func takePlace(name string) *quotaClaim {
	sessionQuota.mu.Lock()
	defer sessionQuota.mu.Unlock()
	sessionQuota.inflight[name]++
	return &quotaClaim{name: name}
}

// judgeAndTakePlace takes a place under limit (0 is none), or answers nil and how many are taken.
func judgeAndTakePlace(name string, limit int) (*quotaClaim, int) {
	sessionQuota.mu.Lock()
	defer sessionQuota.mu.Unlock()
	if limit > 0 {
		running := quotaRunning()
		delete(running, name)
		n := len(running)
		for other, c := range sessionQuota.inflight {
			switch {
			case other == "":
				n += c
			case other != name && !running[other]:
				n++
			}
		}
		if n >= limit {
			return nil, n
		}
	}
	sessionQuota.inflight[name]++
	return &quotaClaim{name: name}, 0
}

// named gives a create's place its session name, so that the session is not counted twice once it
// runs and still holds the place.
func (c *quotaClaim) named(name string) {
	if c == nil {
		return
	}
	sessionQuota.mu.Lock()
	defer sessionQuota.mu.Unlock()
	if c.done || c.name == name {
		return
	}
	dropPlaceLocked(c.name)
	c.name = name
	sessionQuota.inflight[name]++
}

func (c *quotaClaim) release() {
	if c == nil {
		return
	}
	sessionQuota.mu.Lock()
	defer sessionQuota.mu.Unlock()
	if !c.done {
		c.done = true
		dropPlaceLocked(c.name)
	}
}

func dropPlaceLocked(name string) {
	if sessionQuota.inflight[name] <= 1 {
		delete(sessionQuota.inflight, name)
		return
	}
	sessionQuota.inflight[name]--
}
