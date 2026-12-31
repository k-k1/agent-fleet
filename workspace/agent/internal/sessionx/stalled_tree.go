package sessionx

// The stalled-tree watch (#2397): a parent session and all its live children can sit idle,
// each waiting on another, and nothing in Fleet notices. Idle-stop eventually folds them, hours
// later. This watch injects ONE notice into the parent after the whole tree has been quiet for
// stalledTreeAfter, naming the idle children so the parent can find whoever holds the ball.
//
// A tree is a root (a live session with a live child, whose own parent is not live) and every
// live descendant it started with create_session (stalledTreeParent). It is quiet when ALL of these hold: the root and
// every live descendant read idle (the state wireSession computes for the session list, the same
// one fleetgraph.ObserveState records, so there is no second classifier; a question, plan,
// permission or limit wait is not idle), none holds background work, and no held or pending peer
// message is addressed to or sent by a member.
//
// It runs on its own loop for the reason rate_limit_resume.go does: a check that fires only while
// someone polls the session list is worthless at 3 a.m. The loop re-reads each tree every tick,
// and a tree's signature (membership, state and last turn end of every member) tells it whether
// anything happened in between, which is also what absorbs the ~20 s lag of a polled state: the
// notice needs stalledTreeAfter of unchanged signature, not one lucky idle reading.
//
// Once per quiet episode. After the nudge only a child that joins or changes re-arms it: the
// root's own turn (the one the notice caused) always changes the root's state, and counting that
// would nudge a parent that answered "all done" every stalledTreeAfter, one whole turn each time.
// A child that leaves does not re-arm either, for the same reason: it is the parent tidying up.
// A parent that does act on the notice moves a child, which re-arms.
//
// Managed (codex / opencode) parents are reached through their live handle only
// (injectLiveSessionPrompt): the notice never starts a session again.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

const (
	// stalledTreeDefaultMinutes must stay well below the idle-stop timeouts, or the tree is
	// folded before it is nudged.
	stalledTreeDefaultMinutes = 15
	// stalledTreeEnv overrides it, in minutes; 0 turns the watch off. A constant plus an env
	// switch rather than a setting: the idle-stop timeouts live on the Control Plane, there is
	// no Agent-side knob next to them to join.
	stalledTreeEnv = "AF_STALLED_TREE_MINUTES"
	// stalledTreeRetry spaces delivery retries when the root cannot take the notice right now.
	stalledTreeRetry = 5 * time.Minute
)

// stalledTreeInterval is the loop's tick; a variable so a test could shorten it.
var stalledTreeInterval = 30 * time.Second

// stalledTreeAfter reads the quiet period. 0 means disabled.
func stalledTreeAfter() time.Duration {
	v := strings.TrimSpace(os.Getenv(stalledTreeEnv))
	if v == "" {
		return stalledTreeDefaultMinutes * time.Minute
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return stalledTreeDefaultMinutes * time.Minute
	}
	return time.Duration(n) * time.Minute
}

// Side effects, replaceable by tests (no tmux, no driver).
var (
	stalledTreeAlive  = SessionAlive
	stalledTreeWire   = wireSession
	stalledTreeBusy   = managedBusy
	stalledTreeReady  = func(m session.Meta) bool { ready, _ := peerDeliveryReady(m); return ready }
	stalledTreeInject = injectLiveSessionPrompt // a root stopped since the last look stays stopped
)

// stalledMember is one live session of a tree as observed this tick.
type stalledMember struct {
	Name string
	Idle bool
	// Busy: background work (the list's BackgroundBusy) or a Managed turn running or queued.
	Busy bool
	sig  string
}

// stalledTree is one root's observation.
type stalledTree struct {
	Root     string
	Members  []stalledMember // Members[0] is the root
	Children []string        // the live descendants, for the notice text
}

func (t stalledTree) names() map[string]bool {
	out := make(map[string]bool, len(t.Members))
	for _, m := range t.Members {
		out[m.Name] = true
	}
	return out
}

func (t stalledTree) signature(skipRoot bool) string {
	return strings.Join(t.sigParts(skipRoot), ";")
}

func (t stalledTree) sigParts(skipRoot bool) []string {
	var parts []string
	for i, m := range t.Members {
		if skipRoot && i == 0 {
			continue
		}
		parts = append(parts, m.sig)
	}
	sort.Strings(parts)
	return parts
}

// childMoved reports whether a child of t joined or changed since the nudge, whose child
// signatures were fired. A child that only left (stopped, deleted, archived) is not movement:
// the parent tidying up its finished children after an "all done" would otherwise re-arm the
// notice and get it again stalledTreeAfter later, about the same idle children.
func (t stalledTree) childMoved(fired map[string]bool) bool {
	for _, p := range t.sigParts(true) {
		if !fired[p] {
			return true
		}
	}
	return false
}

// quiet reports whether every member is idle with no background work and no peer message is
// held or queued around any of them.
func (t stalledTree) quiet() bool {
	for _, m := range t.Members {
		if !m.Idle || m.Busy {
			return false
		}
	}
	return len(t.Members) > 1 && !peersInFlight(t.names())
}

// peersInFlight reports a peer message held or queued on disk, or claimed from the pending spool
// and still being delivered, to or from a member.
func peersInFlight(members map[string]bool) bool {
	return agents.QueuedPeerTouches(members) || pendingInflightTouches(members)
}

type stalledEpisode struct {
	sig string
	// childParts are the children's signatures, the set a fired episode compares against.
	childParts map[string]bool
	since      time.Time // when the current signature was first seen
	fired      bool
	retryAt    time.Time // a failed delivery waits for this instant
}

var (
	stalledMu       sync.Mutex
	stalledEpisodes = map[string]*stalledEpisode{}
)

// stalledTreeStep advances the episode of one tree and reports whether to nudge its root now.
func stalledTreeStep(t stalledTree, now time.Time, after time.Duration) bool {
	stalledMu.Lock()
	defer stalledMu.Unlock()
	sig := t.signature(false)
	childParts := map[string]bool{}
	for _, p := range t.sigParts(true) {
		childParts[p] = true
	}
	ep := stalledEpisodes[t.Root]
	switch {
	case ep == nil:
		ep = &stalledEpisode{sig: sig, childParts: childParts, since: now}
		stalledEpisodes[t.Root] = ep
	case ep.fired:
		if t.childMoved(ep.childParts) {
			*ep = stalledEpisode{sig: sig, childParts: childParts, since: now}
		} else {
			// Narrowed to the children still there, so one that leaves and comes back re-arms.
			ep.sig, ep.childParts = sig, childParts
		}
	case sig != ep.sig:
		*ep = stalledEpisode{sig: sig, childParts: childParts, since: now}
	}
	if ep.fired {
		return false
	}
	if !t.quiet() {
		ep.since = now
		return false
	}
	return now.Sub(ep.since) >= after && !now.Before(ep.retryAt)
}

func stalledTreeFired(root string) {
	stalledMu.Lock()
	defer stalledMu.Unlock()
	if ep := stalledEpisodes[root]; ep != nil {
		ep.fired = true
	}
}

func stalledTreeRetryLater(root string, now time.Time) {
	stalledMu.Lock()
	defer stalledMu.Unlock()
	if ep := stalledEpisodes[root]; ep != nil {
		ep.retryAt = now.Add(stalledTreeRetry)
	}
}

// stalledTreePrune forgets episodes of roots that are no longer roots.
func stalledTreePrune(roots map[string]bool) {
	stalledMu.Lock()
	defer stalledMu.Unlock()
	for r := range stalledEpisodes {
		if !roots[r] {
			delete(stalledEpisodes, r)
		}
	}
}

// StartStalledTreeWatch runs the watch for the life of the agent.
func StartStalledTreeWatch() {
	go func() {
		time.Sleep(50 * time.Second) // let tmux and the drivers come up after a start
		for {
			stalledTreeTick(time.Now())
			time.Sleep(stalledTreeInterval)
		}
	}()
}

// stalledTreeTick is one sweep over every tree.
func stalledTreeTick(now time.Time) {
	after := stalledTreeAfter()
	if after <= 0 {
		return
	}
	trees := collectStalledTrees()
	roots := map[string]bool{}
	for _, t := range trees {
		roots[t.Root] = true
		if !stalledTreeStep(t, now, after) {
			continue
		}
		stalledTreeNudge(t, now, after)
	}
	stalledTreePrune(roots)
}

// collectStalledTrees groups the live sessions into trees. Only members of a tree are read
// through wireSession; a session with no parent and no child costs one liveness check.
func collectStalledTrees() []stalledTree {
	metas := map[string]session.Meta{}
	kids := map[string][]string{}
	for _, m := range session.ListMetas() {
		if m.Archived {
			continue
		}
		metas[m.Name] = m
		if p := stalledTreeParent(m); p != "" {
			kids[p] = append(kids[p], m.Name)
		}
	}
	alive := map[string]bool{}
	isLive := func(name string) bool {
		v, seen := alive[name]
		if !seen {
			m, ok := metas[name]
			v = ok && stalledTreeAlive(m)
			alive[name] = v
		}
		return v
	}
	var names []string
	for name := range kids {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []stalledTree
	for _, root := range names {
		m, ok := metas[root]
		if p := stalledTreeParent(m); !ok || !isLive(root) || (p != "" && isLive(p)) {
			continue // not a live root, or a part of its live parent's tree
		}
		t := stalledTree{Root: root}
		seen := map[string]bool{root: true}
		queue := []string{root}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			t.Members = append(t.Members, observeStalledMember(metas[cur], cur != root, &t))
			sort.Strings(kids[cur])
			for _, k := range kids[cur] {
				if !seen[k] && isLive(k) {
					seen[k] = true
					queue = append(queue, k)
				}
			}
		}
		if len(t.Members) > 1 {
			out = append(out, t)
		}
	}
	return out
}

// stalledTreeParent names the session that started m with create_session, or "". OriginSession
// alone is not that: a Console launch from a handoff proposal carries the proposer there too
// (origin=user), and counting it nudges the proposer about a session it neither started nor can
// steer, again after every turn that session ends.
func stalledTreeParent(m session.Meta) string {
	if session.OriginOf(m) != session.OriginSession || m.OriginSession == m.Name {
		return ""
	}
	return m.OriginSession
}

func observeStalledMember(m session.Meta, child bool, t *stalledTree) stalledMember {
	s := stalledTreeWire(m, true)
	state, _ := fleetgraph.NormalizeState(s.State)
	if child {
		t.Children = append(t.Children, m.Name)
	}
	return stalledMember{
		Name: m.Name,
		Idle: state == fleetgraph.StateIdle,
		Busy: s.BackgroundBusy || stalledTreeBusy(m),
		// LastTurnEndAt catches a whole turn that began and ended between two ticks.
		sig: m.Name + "|" + string(state) + "|" + s.LastTurnEndAt,
	}
}

// stalledTreeNotice is the text injected into the parent.
func stalledTreeNotice(children []string, quiet time.Duration) string {
	mins := int(quiet / time.Minute)
	return fmt.Sprintf("[agent-fleet:notice kind=stalled-tree reply=none] This session and its live children (%s) "+
		"have all been idle for %d min, with no peer message queued or in flight. This is an automated check, "+
		"sent once. If you are waiting for a report, check whether someone is waiting on someone else: "+
		"read each child with peek_session_output / get_session_output, then move the one holding the ball. "+
		"If the work is finished, ignore this.", strings.Join(children, ", "), mins)
}

func stalledTreeNudge(t stalledTree, now time.Time, after time.Duration) {
	// The tick's reading can be stale by the time it reaches the deadline: a state is polled, and
	// a child may have taken an input or started a Managed turn since. Everything is read again,
	// from the metas and the live handles, immediately before sending; any change restarts the
	// quiet period instead of being retried.
	if !stalledTreeStillQuiet(t) {
		stalledTreeRestart(t.Root, now)
		return
	}
	root, _ := session.ReadMeta(t.Root)
	prompt := stalledTreeNotice(t.Children, after)
	// Recorded before the send so the mirror badges the turn from its first poll (see
	// recordInjection).
	recordNotice(t.Root, prompt, &transcript.Notice{
		Kind: transcript.NoticeStalledTree, Sessions: t.Children, Minutes: int(after / time.Minute),
	})
	if err := stalledTreeInject(root.Name, prompt, agents.Origin{Kind: agents.OriginNotice}); err != nil {
		if errors.Is(err, errInjectPaused) {
			stalledTreeFired(t.Root) // not kept for the end of the pause, which starts no turn
		} else {
			stalledTreeRetryLater(t.Root, now)
		}
		log.Printf("stalled-tree: could not deliver the notice to %s: %v", t.Root, err)
		return
	}
	stalledTreeFired(t.Root)
	recordFleetGraphInstruct(t.Root, TurnSourceNotice, "", "", prompt)
	fleetgraph.RecordStall(t.Root, fmt.Sprintf("%s idle %d min", strings.Join(t.Children, ", "), int(after/time.Minute)))
	log.Printf("stalled-tree: nudged %s (children %s idle for %s)", t.Root, strings.Join(t.Children, ", "), after)
}

// stalledTreeStillQuiet is the last look before a send: every member is still alive and not
// archived, can take input right now (idle, no pending question, no initial prompt still being
// delivered), runs nothing in the background, and no peer message is in flight around the tree.
func stalledTreeStillQuiet(t stalledTree) bool {
	for _, mem := range t.Members {
		m, ok := session.ReadMeta(mem.Name)
		if !ok || m.Archived || !stalledTreeAlive(m) {
			return false
		}
		if m.InitialPromptState == session.InitialPromptPending || stalledTreeBusy(m) || !stalledTreeReady(m) {
			return false
		}
	}
	// The same reading the tick takes, again: membership, every state and last turn end must be
	// what the quiet period was counted on. A short turn that began and ended since the tick
	// leaves the member ready and idle again, and only its turn end shows it.
	for _, fresh := range collectStalledTrees() {
		if fresh.Root == t.Root {
			return fresh.quiet() && fresh.signature(false) == t.signature(false)
		}
	}
	return false
}

func stalledTreeRestart(root string, now time.Time) {
	stalledMu.Lock()
	defer stalledMu.Unlock()
	if ep := stalledEpisodes[root]; ep != nil {
		ep.since = now
	}
}
