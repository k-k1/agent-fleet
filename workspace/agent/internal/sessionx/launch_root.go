package sessionx

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The root a session's process entered is recorded when it is launched, because a link can be
// re-pointed under a running process and nothing afterwards can tell where that process is. The
// busy guard and a running row's space read it back (sessionRootKey, spaceFolderOf).
//
// Two writers, split by whether the meta is on disk yet:
//   - A launch of a session that already has a meta records through reserveLaunch, which every
//     start path (create, start, resume, recreate, fork, a Managed reconcile) takes before it
//     starts a process (recordLaunchRoot).
//   - A launch of a new session publishes its meta only after the process started, from the value
//     its caller holds, so that caller stamps the value before launching (stampLaunchRoot).

// recordsLaunchRoot is whether a session of kind keeps a LaunchRoot. A terminal in a folder is no
// second writer (spaceBusySession ignores it), so its meta stays as it was.
func recordsLaunchRoot(m session.Meta) bool {
	if m.Dir == "" {
		return false
	}
	switch NormalizeKind(m.Kind) {
	case session.KindShell, session.KindSSM:
		return false
	}
	return true
}

// stampLaunchRoot sets m.LaunchRoot to the root the launch about to start enters, on a meta that
// is not yet on disk.
func stampLaunchRoot(m *session.Meta) {
	if recordsLaunchRoot(*m) {
		m.LaunchRoot = resolveLaunchRoot(*m)
	}
}

// recordLaunchRoot records the root the next launch of the on-disk session m enters, unless the
// session is running now: a process that is already up keeps the root it entered, and any start
// that follows is a no-op for it. Writing it for a launch that then fails is harmless, since only a
// live session is judged by the field and the next launch records it again.
func recordLaunchRoot(m session.Meta) {
	if !recordsLaunchRoot(m) || runningNow(m) {
		return
	}
	writeLaunchRoot(m)
}

// recordProcessStarted records the root of a process that has just been started for the on-disk
// session m (a pane created, a driver resumed). Unlike recordLaunchRoot it does not ask whether the
// session is running: the caller knows it is, and the process is the one that entered the root.
// This is what covers a relaunch of a running session (a switch stops it first, then starts it),
// which no reservation sees as a stopped one.
func recordProcessStarted(m session.Meta) {
	if recordsLaunchRoot(m) {
		writeLaunchRoot(m)
	}
}

// writeLaunchRoot stores the root m resolves to onto the meta as it is on disk, only when that meta
// still has the Dir and Subdir the root was resolved from. A new session has no meta yet, and its
// caller stamped the value it publishes (stampLaunchRoot).
func writeLaunchRoot(m session.Meta) {
	root := resolveLaunchRoot(m)
	UpdateSessionMeta(m.Name, func(cur *session.Meta) bool {
		if cur.LaunchRoot == root || cur.Dir != m.Dir || cur.Subdir != m.Subdir {
			return false
		}
		cur.LaunchRoot = root
		return true
	})
}

// runningNow is whether m has a process up, asked through both liveness seams a start path already
// consults. It is asked before the meta lock is taken: every input to a Managed runtime reserves
// its folder, and one to a live runtime must not wait for a lock a delete holds across tmux calls
// (TestManagedInputToALiveRuntimeDoesNotWaitForTheMetaLock).
func runningNow(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged && managedAlive(m) {
		return true
	}
	return sessionAliveFn(m)
}
