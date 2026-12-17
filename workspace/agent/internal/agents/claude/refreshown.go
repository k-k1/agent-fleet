package claude

// Stopping a claude that calls a model or runs tools, without losing the login (refreshkill.go says
// how a kill in the middle of a token refresh loses it).
//
// Such a run cannot be left going the way a probe is. It is held only while it keeps the refresh
// lock itself, which the owner record beside the lock tells: another process's refresh never delays
// a stop. Meanwhile what it has started is ended, and it goes the moment the lock does. claude
// saves the new tokens, then removes the record, then the lock, and only then sends the request
// that was waiting for a token (measured on 2.1.351: 6.5 ms later in a running turn).
//
// A lock without a record, as some older versions leave it where a file has no birth time, cannot
// be attributed, so the stop does not wait for it.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/procx"
)

// Vars so the tests can shrink them.
var (
	// ownRefreshPoll has to be well under the few milliseconds between the lock's release and the
	// next model request.
	ownRefreshPoll = time.Millisecond

	// ownRefreshLook bounds the first look at the lock, which every stop waits for. A config dir
	// that does not answer within it counts as no refresh.
	ownRefreshLook = 250 * time.Millisecond

	// ownRefreshCap ends a chat run's hold. claude's own token request gives up after 30 s.
	ownRefreshCap = 40 * time.Second

	// childSweep is how often the held process's children are looked for, and childGrace how long
	// one may take to end after SIGTERM.
	childSweep = 100 * time.Millisecond
	childGrace = 2 * time.Second
)

// ownRefreshWatchers bounds the goroutines that read the lock for a stop, so that stops do not pile
// up on a config dir that does not answer. With none free the stop does not wait.
var ownRefreshWatchers = make(chan struct{}, 16)

// refreshHolder is the process that claude's refresh lock names, with its start time so that a
// record left by a dead process cannot pass for a later one that got its pid.
type refreshHolder struct {
	pid   int
	start uint64
}

// readRefreshHolder reads who holds the refresh lock. ok is false when nobody does, when the lock
// carries no record, and when the process it names is gone. A var so a test can stand in for a
// config dir that does not answer.
var readRefreshHolder = func() (h refreshHolder, ok bool) {
	lock := ownRefreshLock()
	b, err := os.ReadFile(lock + ".owner")
	if err != nil {
		return h, false
	}
	var rec struct {
		PID       int    `json:"pid"`
		ProcStart string `json:"procStart"`
	}
	if json.Unmarshal(b, &rec) != nil || rec.PID <= 1 {
		return h, false
	}
	start, err := strconv.ParseUint(rec.ProcStart, 10, 64)
	if err != nil {
		return h, false
	}
	h = refreshHolder{pid: rec.PID, start: start}
	if !h.alive() {
		return h, false
	}
	_, err = os.Lstat(lock)
	return h, err == nil
}

func ownRefreshLock() string { return filepath.Join(ConfigDir(), ".oauth_refresh.lock") }

func (h refreshHolder) alive() bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(h.pid) + "/stat")
	if err != nil {
		return false
	}
	pi, ok := procx.Parse(h.pid, string(b))
	return ok && pi.StartTicks == h.start && pi.State != 'Z' && pi.State != 'X'
}

// holding reports whether h, seen to hold the lock before, still does. The record goes first, so a
// lock without one is still h's.
func (h refreshHolder) holding() bool {
	if _, err := os.Lstat(ownRefreshLock()); os.IsNotExist(err) {
		return false
	}
	b, err := os.ReadFile(ownRefreshLock() + ".owner")
	if err != nil {
		return true
	}
	var rec struct {
		PID int `json:"pid"`
	}
	return json.Unmarshal(b, &rec) != nil || rec.PID == h.pid
}

// awaitOwnRefresh returns at once unless the process that mine accepts is refreshing the token.
// Then it calls onHold, ends the holder's children, and returns when the lock is gone, the holder
// is, or limit has passed. released is true only for the first: the login is saved and the process
// is about to go on.
func awaitOwnRefresh(mine func(pid int) bool, limit time.Duration, onHold func()) (released bool) {
	if limit <= 0 {
		return false
	}
	end := time.NewTimer(limit)
	defer end.Stop()
	// Everything that reads the config dir runs aside: it can be a network volume that stops
	// answering, and neither the first look nor the limit may hang on it.
	slots, read, poll := ownRefreshWatchers, readRefreshHolder, ownRefreshPoll
	select {
	case slots <- struct{}{}:
	default:
		return false
	}
	quit := make(chan struct{})
	defer close(quit)
	first, clear := make(chan refreshHolder, 1), make(chan struct{})
	go func() {
		defer func() { <-slots }()
		defer close(clear)
		h, ok := read()
		if !ok {
			return
		}
		first <- h
		for h.holding() {
			select {
			case <-quit:
				return
			case <-time.After(poll):
			}
		}
	}()
	var h refreshHolder
	look := time.NewTimer(min(ownRefreshLook, limit))
	defer look.Stop()
	select {
	case h = <-first:
	case <-look.C:
		return false
	case <-clear:
		select {
		case h = <-first: // held a moment ago and over already: the kill must still be as prompt
		default:
			return false
		}
	}
	if !mine(h.pid) {
		return false
	}
	if onHold != nil {
		onHold()
	}
	// Aside too: a scan of /proc takes longer than the kill may be late.
	sweep, grace := childSweep, childGrace
	go func() {
		for asked := map[int]time.Time{}; ; {
			h.endChildren(asked, grace)
			select {
			case <-quit:
				return
			case <-time.After(sweep):
			}
		}
	}()
	tick := time.NewTicker(sweep)
	defer tick.Stop()
	for {
		select {
		case <-clear:
			return true
		case <-end.C:
			return false
		case <-tick.C:
			if !h.alive() {
				return false
			}
		}
	}
}

// endChildren ends what runs under h, its MCP servers and tools: SIGTERM at first sight, SIGKILL
// when that did not help within grace. asked carries the first sight from one call to the next.
func (h refreshHolder) endChildren(asked map[int]time.Time, grace time.Duration) {
	tab := procx.Fresh()
	if tab[h.pid].StartTicks != h.start {
		return // gone, and the pid may be another process's by now
	}
	kids := procx.Children(tab)
	now := time.Now()
	queue := append([]int(nil), kids[h.pid]...)
	for len(queue) > 0 {
		p := queue[0]
		queue = append(queue[1:], kids[p]...)
		at, seen := asked[p]
		switch {
		case !seen:
			asked[p] = now
			_ = syscall.Kill(p, syscall.SIGTERM)
		case now.Sub(at) >= grace:
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	}
}

// KillAfterOwnRefresh makes cmd, built with exec.CommandContext, be killed when its context ends,
// as usual, unless it is refreshing the token itself right then: the kill waits for that. onHold is
// called when it does, before the wait. The caller must then return without waiting for cmd, drop
// what it still prints, and keep reading its output, because a closed pipe would end it too early.
func KillAfterOwnRefresh(cmd *exec.Cmd, onHold func()) {
	cmd.Cancel = func() error {
		awaitOwnRefresh(func(pid int) bool { return pid == cmd.Process.Pid }, ownRefreshCap, func() {
			cmd.WaitDelay = time.Second // an orphan that keeps the output open must not keep Wait
			if onHold != nil {
				onHold()
			}
		})
		return cmd.Process.Kill()
	}
}

// EndPaneAfterRefresh waits, for limit at most, while the claude running in one of the panes
// refreshes the token, and then kills that pane. It reports whether it did; the caller ends the
// rest of the session, and all of it when this did not. panes returns the panes' root pids and is
// asked only when some process is refreshing.
//
// The kill cannot be left to the hangup that ends a session otherwise: claude takes up to two
// seconds to go on that, and with its new token it sent the request that had been waiting (measured
// on 2.1.351, 0.3 s after the hangup).
//
// A claude that another one started, from a tool for example, is not waited for: the outer one
// would go on working meanwhile.
func EndPaneAfterRefresh(panes func() []int, limit time.Duration) (ended bool) {
	var chain []refreshHolder // each with its start time: the wait is long enough to lose a pid
	mine := func(pid int) bool {
		roots, tab := panes(), procx.Fresh()
		for _, p := range paneChain(pid, roots, tab) {
			chain = append(chain, refreshHolder{pid: p, start: tab[p].StartTicks})
		}
		return len(chain) > 0
	}
	if !awaitOwnRefresh(mine, limit, nil) {
		return false
	}
	// The pane's shell first: it would record the end of its claude as a crash.
	for _, p := range chain {
		if p.alive() {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
	}
	return true
}

// paneChain is the way from a pane's root process down to pid, nil when pid is in none of the panes
// or has another claude above it.
func paneChain(pid int, panes []int, tab map[int]procInfo) []int {
	var chain []int
	for p := pid; p > 1 && len(chain) < 64; p = tab[p].PPID {
		if p != pid && procIsClaude(p, tab[p]) {
			return nil
		}
		chain = append(chain, p)
		if slices.Contains(panes, p) {
			slices.Reverse(chain)
			return chain
		}
	}
	return nil
}
