package claude

// Ending a claude process at its deadline without losing the login.
//
// A refresh token is single use. claude takes the refresh lock, sends the old token, and writes
// the new pair to .credentials.json before it lets the lock go (measured on 2.1.351 with a stub
// token endpoint: lock before the request, removed after the save). A process killed in between
// takes the new pair with it, and the next claude to refresh gets invalid_grant and empties the
// stored login. SIGTERM is no way out: the CLI gives itself about two seconds and then exits with
// the refresh abandoned.
//
// So the kill waits while the lock is live. It is best effort: a process can still take the lock in
// the instant between the last look and the kill, and only claude itself could close that gap.

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Vars so the tests can shrink them.
var (
	refreshPoll = 100 * time.Millisecond

	// refreshLockStale is when claude itself gives a lock up for dead. A live holder touches it
	// every 5 s.
	refreshLockStale = 60 * time.Second

	// refreshKillCap ends the wait whatever the lock says, so a wedged CLI cannot keep its caller
	// forever. claude's own token request gives up after 30 s, far inside it.
	refreshKillCap = 3 * time.Minute
)

// refreshWatchers bounds the goroutines that read the locks. The Agent has three probes, each one
// at a time; a fourth watcher means some are stuck on a config dir that does not answer, and one
// more would only get stuck too.
var refreshWatchers = make(chan struct{}, 3)

// KillAfterRefresh makes cmd, built with exec.CommandContext, outlive its context for as long as a
// token refresh is in flight, and be killed as usual otherwise. The lock is shared by the whole
// workspace, so another process's refresh delays the kill too.
//
// It is for probes, which neither call a model nor run tools. A run that does must stop when it is
// told to (a person's stop, a route the policy just forbade), so it cannot simply be left going.
// The caller must not wait for cmd past its own deadline.
func KillAfterRefresh(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		quit := make(chan struct{})
		defer close(quit)
		clear := make(chan struct{})
		// The config dir can be a network volume that stops answering, so nothing that reads it
		// runs here: the cap has to hold then too.
		await, poll, stale := awaitRefresh, refreshPoll, refreshLockStale
		select {
		case refreshWatchers <- struct{}{}:
			go func() {
				defer func() { <-refreshWatchers; close(clear) }()
				await(quit, poll, stale)
			}()
		default: // nothing can be learned about the locks: the cap decides
		}
		limit := time.NewTimer(refreshKillCap)
		defer limit.Stop()
		tick := time.NewTicker(poll)
		defer tick.Stop()
		for {
			select {
			case <-clear:
				return cmd.Process.Kill()
			case <-limit.C:
				return cmd.Process.Kill()
			case <-tick.C:
				// Wait has already reaped it: report that, so a run that finished while it was
				// being waited for keeps its own result.
				if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
					return err
				}
			}
		}
	}
}

// awaitRefresh returns once no refresh lock is live, or quit closes. A var so a test can stand in
// for a config dir that does not answer.
var awaitRefresh = func(quit <-chan struct{}, poll, stale time.Duration) {
	dir := ConfigDir()
	// The current lock is looked at last, to keep the gap before the kill short.
	locks := []*lockWatch{
		{path: legacyLockPath(dir), stale: stale},
		{path: filepath.Join(dir, ".oauth_refresh.lock"), stale: stale},
	}
	for held := false; ; {
		now := time.Now()
		live := false
		for _, l := range locks {
			live = l.live(now) || live // every lock is looked at every time, to see it move
		}
		if !live {
			return
		}
		if !held {
			held = true
			log.Print("claude probe is past its deadline during a token refresh, not killing it yet")
		}
		select {
		case <-quit:
			return
		case <-time.After(poll):
		}
	}
}

// killedBySignal reports whether cmd was ended by a signal (ours at the deadline, or the OOM
// killer's) rather than exiting with a result of its own.
func killedBySignal(cmd *exec.Cmd) bool {
	if cmd.ProcessState == nil {
		return false
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled()
}

// lockWatch follows one lock's mtime over the looks taken at it.
type lockWatch struct {
	path  string
	stale time.Duration // how long without a touch makes it dead
	mtime time.Time
	moved time.Time // when mtime was last seen to change, on our clock
}

// live reports whether somebody is keeping the lock up. Both tests are needed: the age alone
// would believe a lock dated in the future forever, and watching alone would spend the whole stale
// period on every lock a dead process left behind long ago.
func (l *lockWatch) live(now time.Time) bool {
	st, err := os.Stat(l.path)
	if os.IsNotExist(err) {
		return false
	}
	var mtime time.Time // an unreadable lock counts as one that does not move
	if err == nil {
		mtime = st.ModTime()
		if now.Sub(mtime) >= l.stale {
			return false
		}
	}
	if l.moved.IsZero() || !mtime.Equal(l.mtime) {
		l.mtime, l.moved = mtime, now
	}
	return now.Sub(l.moved) < l.stale
}
