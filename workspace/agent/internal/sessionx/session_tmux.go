package sessionx

// Session orchestration around tmux: launching, recreating, and deciding which sessions live
// under a directory. Pure tmux probing (existence, pane resolution and capture, the live list,
// pane kind) lives in internal/tmuxx.

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/afdb"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// startSessionTmux launches the detached tmux session for m. For claude it builds
// the resume/new program (the claude-specific buildProgram picks --resume from whether a
// jsonl exists); for shell it runs a login bash.
func startSessionTmux(m session.Meta, ssmForce bool) error {
	defer markLaunching(m.Name)()
	if err := forgetFinishedStop(m.Name, false); err != nil { // a first launch has no meta to clear
		return err
	}
	// Write the MCP registry into this kind's own config before the CLI reads it
	// (docs/log/48 §8.3). Doing it here rather than in BuildLaunch keeps it out of the
	// per-kind agents, and covers every tui launch — create, start, recreate, handoff.
	mcpx.Materialize(m.Kind)
	// Same timing for claude's own settings.json wiring (hooks + statusLine): it is
	// shared state that another build of the agent can leave pointing at a binary that
	// no longer exists.
	EnsureClaudeSettingsWiring(m.Kind)
	// The kind decides the pane program and launch dir; the agent builds both.
	plan, err := AgentOf(m.Kind).BuildLaunch(m, agents.LaunchOpts{SSMForce: ssmForce})
	if err != nil {
		return err
	}
	recordLaunchNotices(m, plan)
	// Session-side MCP tools need a provider-neutral owner identity. Native IDs differ
	// across CLIs, while this slug is stable for every Agent Fleet session.
	plan.Env = append(plan.Env, "AF_SESSION_NAME="+m.Name)
	if ids := projectsOver(m); len(ids) > 0 {
		plan.Env = append(plan.Env, paneProjectsEnv+"="+strings.Join(ids, ","))
	}
	// The session's throwaway directory (docs/log/116), created here so the path is real
	// by the time the CLI reads it; removed when the session is deleted. A failure to create
	// it does not block the launch — the variable is simply not set.
	if wd, err := paths.MakeSessionWorkDir(m.Name); err == nil {
		plan.Env = append(plan.Env, "AF_WORK_DIR="+wd)
	}
	// Inject the database client environment (PG* / MYSQL_* / AF_DB_URL_POSTGRES) for
	// whichever engines are running, so `psql` and `mysql` connect with no arguments.
	// Silent when absent — do not block session launch on db state.
	plan.Env = append(plan.Env, afdb.ShellEnv(m.Dir)...)
	// Inject the current toolchain selection (JAVA_HOME / node / TZ) so a Console
	// change applies to this freshly-launched session without a Stop→Start. tmux
	// runs the pane command via /bin/sh -c, so the export prefix takes effect.
	program := toolchainShellPrefix() + plan.Program
	// Append an exit recorder so we capture WHY a session ends (normal / crash / OOM).
	// The pane's shell outlives the agent CLI, so $? here is the CLI's wait status
	// (128+signal on a kill → OOM SIGKILL shows as 137). A deliberate `tmux
	// kill-session` kills this shell too, so it records nothing — intentional stops are
	// never mislabeled as crashes (see record_exit.go). m.Name is a validated slug, so
	// it needs no shell escaping beyond the single quotes.
	program += "; __af_ec=$?; " + session.ExitRecorder(m.Name) + " \"$__af_ec\""
	args := []string{"new-session", "-d", "-s", session.TmuxName(m.Name), "-c", plan.Cwd}
	// Secrets ride -e (pane process env), never the command string (plan.Env contract).
	for _, kv := range plan.Env {
		args = append(args, "-e", kv)
	}
	args = append(args, program)
	if out, err := tmuxx.Cmd(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	// The pane is up: the root it entered is recorded now, before a link can be re-pointed under it.
	recordProcessStarted(m)
	// The pane is up: the launch is no longer retryable as a first launch. If the bookkeeping
	// cannot be completed the pane is torn down and the launch reported as failed, because a
	// leftover first-launch state would make a later resume override what the user chose in
	// the pane; the retry is then a first launch again, as when the pane never started.
	if plan.OnStarted != nil {
		err := plan.OnStarted()
		if err != nil {
			err = plan.OnStarted() // one retry for a transient fault
		}
		if err != nil {
			if _, kerr := EndPane(session.TmuxName(m.Name), paneRefreshCap); kerr != nil {
				return fmt.Errorf("could not finish the launch bookkeeping and could not stop the pane (%v): %w", kerr, err)
			}
			return fmt.Errorf("could not finish the launch bookkeeping, pane stopped: %w", err)
		}
	}
	// Record pane output even when no browser is attached. The helper owns the
	// size cap; failure here must not prevent the actual session from starting.
	if pane := tmuxx.SessionPaneID(session.TmuxName(m.Name)); pane != "" {
		_ = tmuxx.RecordPane(pane, "workspace-agent record-terminal '"+m.Name+"'")
	}
	// Baseline the container's oom_kill counter so a later crash is attributed to an OOM
	// only when the counter advanced during THIS session. Writing it also clears any
	// prior death record for this name, so a resumed session starts clean.
	base, _ := status.OOMKillCount()
	status.PersistExit(m.Name, status.ExitInfo{OOMBase: base})
	return nil
}

// recordLaunchNotices stores what the launch told the mirror. It runs before the pane is
// created: the restore it reports has already happened, and a failed tmux start must not
// swallow the note, because the next resume finds the log in place and never restores again.
func recordLaunchNotices(m session.Meta, plan agents.LaunchPlan) {
	for _, n := range plan.Notices {
		if n == agents.NoticeTranscriptRestored {
			if err := status.AddRestoreNote(session.UUID(m.Dir, m.Name)); err != nil {
				log.Printf("session %s: recording the transcript-restore note: %v", m.Name, err)
			}
		}
	}
}

// ensureSessionTmux (re)creates the tmux session from its recorded meta when it is
// not currently alive — used on attach so a clicked-but-exited session relaunches
// claude rather than the default shell. nil means the session is now running.
// A managed session (docs/log/27 P2) is "launched" not through tmux but through driver.Resume
// — reattaching the runtime handle, the reconciliation of §6. /start means the same thing on
// both drivers.
//
// Every failure is REPORTED, never swallowed: /start answering {"ok":true} for a
// launch that never happened is worse than a plain error, because the Console then
// waits for a session that is not coming and offers the user no way to retry.
//
// The caller holds the session's lease (ADR 0115 decision 11.1): this starts a process.
func ensureSessionTmux(lease *lifegate.Lease, name string, ssmForce bool) error {
	return ensureSessionTmuxFrom(lease, name, ssmForce, nil)
}

// ensureSessionTmuxFrom is ensureSessionTmux for a caller that read the meta earlier in the
// request (snap): a delete that settled the session since is judged against that read, not
// against the one made here, which may already be the delete's result (reserveLaunch).
func ensureSessionTmuxFrom(lease *lifegate.Lease, name string, ssmForce bool, snap *session.Meta) error {
	return ensureSessionTmuxUnder(lease, name, ssmForce, snap, toStart, nil, false)
}

// ensureSessionTmuxUnder is ensureSessionTmuxFrom with what a pause lets through (reserveFor), and a
// last condition (reserveLaunchIf). judged is a start nobody pressed, which the member's session
// limit can refuse (claimSessionPlace).
func ensureSessionTmuxUnder(lease *lifegate.Lease, name string, ssmForce bool, snap *session.Meta, purpose reserveFor, refuse func() *SpawnRefusal, judged bool) error {
	if err := lease.Check(name); err != nil {
		return err
	}
	m, ok := session.ReadMeta(name)
	src := &m
	if snap != nil {
		src = snap
	}
	if ok && m.DriverKind() == session.DriverManaged {
		if ManagedAlive(m) {
			return nil
		}
		d, dok := driverOf(m)
		if !dok {
			return fmt.Errorf("no driver for session %s (kind %q)", name, m.Kind)
		}
		// Only a start that would launch a process is refused; an already-alive session
		// returned above and stays idempotent.
		if ref := startRefusalOf(m); ref != nil {
			return &StartRefusalError{ref}
		}
		release, ref := reserveFolder(m, src, refuse, purpose)
		if ref != nil {
			return &StartRefusalError{ref}
		}
		defer release()
		// After the folder, whose refusals a caller acts on (a held-back message is queued).
		claim, ref := claimSessionPlace(m.Kind, name, judged)
		if ref != nil {
			return &StartRefusalError{ref}
		}
		defer claim.release()
		if err := forgetFinishedStop(name, true); err != nil {
			return err
		}
		if _, err := mcpx.StartManagedSession(d, m); err != nil {
			log.Printf("managed resume %s: %v", name, err)
			return err
		}
		recordProcessStarted(m) // not alive above, so this start is a new process
		// Resuming clears the stopped marking. The next list poll would clear it too, but a
		// pre-halt StoppedAt surviving right after the /start response is confusing. Cleared on
		// the meta as it is now: the launch above takes seconds, and m written back would roll
		// back a lock set meanwhile (issue #950).
		if _, cleared := UpdateSessionMeta(name, func(cur *session.Meta) bool {
			if cur.StoppedAt == "" {
				return false // a list poll got there first, and recorded the revive itself
			}
			cur.StoppedAt = ""
			return true
		}); cleared {
			fleetgraph.RecordRevive(name) // write site ③: the slot became alive again
		}
		return nil
	}
	if tmuxx.HasSession(session.TmuxName(name)) {
		return nil
	}
	if !ok {
		return fmt.Errorf("no meta for session %s", name)
	}
	if ref := recallAndRefuse(&m); ref != nil {
		return &StartRefusalError{ref}
	}
	release, ref := reserveFolder(m, src, refuse, purpose)
	if ref != nil {
		return &StartRefusalError{ref}
	}
	defer release()
	claim, ref := claimSessionPlace(m.Kind, name, judged)
	if ref != nil {
		return &StartRefusalError{ref}
	}
	defer claim.release()
	if err := startSessionTmux(m, ssmForce); err != nil {
		log.Printf("resume %s: %v", name, err)
		return err
	}
	return nil
}

// recallAndRefuse folds the settings the conversation last ran with into m (recallSettings), then
// runs the start checks (startRefusalOf, the credential policy included) on what will actually be
// launched. In that order: the recalled model can be another provider's (opencode), and a stored
// model the member has since switched away from must neither pass for nor stop the one launched.
func recallAndRefuse(m *session.Meta) *SpawnRefusal {
	recallSettings(m)
	return startRefusalOf(*m)
}

// recallSettings folds what the conversation last ran with (the kind's SettingsRecaller) into
// m before a TUI slot is relaunched, and persists it. Without it the launch flags carry the
// creation-time settings and override any switch made in the terminal (#987).
func recallSettings(m *session.Meta) {
	r, ok := AgentOf(m.Kind).(agents.SettingsRecaller)
	if !ok {
		return
	}
	before := *m
	rec := r.RecallSettings(*m)
	if !rec.Apply(m) {
		return
	}
	log.Printf("resume %s: settings from the conversation: model %q→%q effort %q→%q mode %q→%q",
		m.Name, before.Model, m.Model, before.Effort, m.Effort, before.Mode, m.Mode)
	// Only the recalled fields are written, so a meta write that landed since our read is not
	// undone.
	UpdateSessionMeta(m.Name, rec.Apply)
}

// LiveSessionsInDir returns the display names of running sessions whose cwd is at
// or under dir. Switching branches in dir would swap the working tree beneath
// these processes mid-flight (vanished/rewritten files, stale diffs, edits landing
// on the wrong branch) — the catastrophe this guards against — so callers refuse the
// operation while this is non-empty. Only LIVE sessions count: a stopped session
// has no process to corrupt (branch drift for those is handled elsewhere). Archived
// sessions are ignored. A subdir cwd still counts because checkout rewrites the
// whole working tree, not just the repo root.
//
// Liveness is driver-aware, as in SessionAlive: a Managed session has no tmux session,
// so a tmux-only set lets its working copy be deleted or switched mid-turn.
func LiveSessionsInDir(dir string) []string {
	live := tmuxx.LiveSessionNames()
	return sessionsInDir(session.ListMetas(), func(m session.Meta) bool {
		return live[m.Name] || (m.DriverKind() == session.DriverManaged && managedAlive(m))
	}, dir)
}

// managedAlive is ManagedAlive behind a seam: the kinds keep their runtime handles in
// unexported maps, so a test cannot otherwise stand up a running Managed session.
var managedAlive = ManagedAlive

// sessionsInDir is the core of LiveSessionsInDir (tmux kept out so it is testable): from metas +
// the liveness test, the display names of running, non-archived sessions that may run in dir, by
// the rule a delete's guards refuse a running session on (gitx.LiveIn). alive must be a real
// liveness test: the rule trusts the folder recorded at launch, which is stale once m stopped.
func sessionsInDir(metas []session.Meta, alive func(session.Meta) bool, dir string) []string {
	in := gitx.LiveIn(dir)
	var names []string
	for _, m := range metas {
		if m.Archived || !alive(m) {
			continue
		}
		if in(m) {
			names = append(names, session.Display(m))
		}
	}
	sort.Strings(names)
	return names
}

// countSessionsInDir is how many non-archived sessions, running or stopped, dir may hold
// (gitx.SessionMayRunIn).
func countSessionsInDir(metas []session.Meta, dir string) int {
	in := gitx.MayRunIn(dir)
	n := 0
	for _, m := range metas {
		if !m.Archived && in(m) {
			n++
		}
	}
	return n
}

// LastActivityInDir is the newest moment any session whose cwd is dir or beneath it (stopped
// and archived ones included) was created or stopped; zero when there is none. A running
// session is judged by LiveSessionsInDir, not by this.
func LastActivityInDir(metas []session.Meta, dir string) time.Time {
	in := gitx.MayRunIn(dir)
	var newest time.Time
	for _, m := range metas {
		if !in(m) {
			continue
		}
		for _, s := range []string{m.CreatedAt, m.StoppedAt} {
			if t, err := time.Parse(time.RFC3339, s); err == nil && t.After(newest) {
				newest = t
			}
		}
	}
	return newest
}

// LockedSessionsInDir returns the display names of DELETE-LOCKED sessions (docs/log/45)
// that may run in dir (gitx.SessionMayRunIn) — running or not, archived included. Removing
// the working copy would strand them (their dir vanishes, resume is gone), which is
// exactly what the lock exists to prevent, so a working-copy delete refuses while any
// of these live there (gitx.DirSessions.Locked); the cleanup list counts them here.
func LockedSessionsInDir(metas []session.Meta, dir string) []string {
	in := gitx.MayRunIn(dir)
	var names []string
	for _, m := range metas {
		if !m.Locked {
			continue
		}
		if in(m) {
			names = append(names, session.Display(m))
		}
	}
	sort.Strings(names)
	return names
}
