package sessionx

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The root a session's process entered is recorded when it is launched, because a link can be
// re-pointed under a running process and nothing afterwards can tell where that process is. The
// busy guard, a running row's space, the spawn guard and the guards of a delete or a checkout read
// it back (sessionRootKey, spaceFolderOf, gitx.LiveIn).
//
// It is resolved AFTER the process was started, never before: a start takes seconds (a daemon
// Ensure, a thread RPC, a stop and a relaunch), and a root resolved at the start of that window
// is the one a link re-pointed meanwhile no longer leads to. Two writers, split by whether the
// meta is on disk yet:
//   - A start of a session that already has a meta records through recordProcessStarted once the
//     process is up: startSessionTmux for a pane, and each Managed start path for a thread.
//   - A new session publishes its meta from the value its caller holds, so that caller stamps the
//     value (stampLaunchRoot) after the launch succeeded and just before it publishes.
//
// A start that finds the process already running records nothing: that process keeps the root it
// entered.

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

// stampLaunchRoot sets m.LaunchRoot to the root a process just started for m entered, on a meta
// that is not yet on disk.
func stampLaunchRoot(m *session.Meta) {
	if recordsLaunchRoot(*m) {
		m.LaunchRoot = resolveLaunchRoot(*m)
	}
}

// recordProcessStarted records the root of a process that has just been started for the on-disk
// session m (a pane created, a thread resumed). The caller knows the process is a new one: a
// start that found it running does not call this. It is what covers a relaunch of a running
// session too (a switch stops it first, then starts it).
func recordProcessStarted(m session.Meta) {
	if _, ok := registeredCap[agents.NonblockingLiveContextReader](m.Kind); ok {
		invalidateOverviewFacts(m.Name)
	}
	if !recordsLaunchRoot(m) {
		return
	}
	root := resolveLaunchRoot(m)
	// A new session has no meta yet, and its caller stamps the value it publishes. The write
	// happens only while the meta still has the Dir and Subdir the root was resolved from.
	UpdateSessionMeta(m.Name, func(cur *session.Meta) bool {
		if cur.LaunchRoot == root || cur.Dir != m.Dir || cur.Subdir != m.Subdir {
			return false
		}
		cur.LaunchRoot = root
		return true
	})
}
