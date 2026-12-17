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
// So the lock is all there is to ask: no live lock, no refresh to interrupt. (A process that
// takes it in the instant between the last look and the kill dies before its request is out.)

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

// KillAfterRefresh makes cmd, built with exec.CommandContext, outlive its context for as long as a
// token refresh is in flight, and be killed as usual otherwise. Every claude the Agent bounds or
// cancels needs it. The lock is shared by the whole workspace, so another process's refresh delays
// the kill too; a few seconds is cheaper than telling the two apart wrongly.
func KillAfterRefresh(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		start := time.Now()
		dir := ConfigDir()
		locks := []*lockWatch{
			{path: filepath.Join(dir, ".oauth_refresh.lock")},
			{path: legacyLockPath(dir)},
		}
		for held := false; ; time.Sleep(refreshPoll) {
			// Wait has already reaped it: report that, so a run that finished while it was being
			// waited for keeps its own result instead of the context's error.
			if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
				return err
			}
			now := time.Now()
			live := false
			for _, l := range locks {
				live = l.live(now) || live // every lock is looked at every time, to see it move
			}
			if !live || now.Sub(start) >= refreshKillCap {
				return cmd.Process.Kill()
			}
			if !held {
				held = true
				log.Printf("claude run is past its deadline during a token refresh, not killing it yet: %s", RefreshLockSnapshot(now))
			}
		}
	}
}

// lockWatch follows one lock's mtime over the looks taken at it.
type lockWatch struct {
	path  string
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
		if now.Sub(mtime) >= refreshLockStale {
			return false
		}
	}
	if l.moved.IsZero() || !mtime.Equal(l.mtime) {
		l.mtime, l.moved = mtime, now
	}
	return now.Sub(l.moved) < refreshLockStale
}
