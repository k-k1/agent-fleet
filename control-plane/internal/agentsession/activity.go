package agentsession

import "time"

// Classification of a single session row into "is this a reason to keep the container
// awake" and "may it be folded away" (docs/log/75 §75.5). The reaper's two tiers look
// only at this.
//
// It is one function because the decision used to be two inline boolean expressions in
// reaper.go (tier 2's busy test, and the re-test after taking the fence) with no test at
// all, and the two drifted apart twice — each time matched up again by hand. States keep
// being added (see agents.State*), so "the new state was forgotten in one of the two
// places" is closed structurally.
type Activity int

const (
	// ActivityUnknown: what is happening cannot be known — shell / ssm (a running job is
	// invisible) and any state this CP does not know. Falls on NEITHER side: not a reason
	// to stay awake (otherwise every new state warms the workspace forever), and not
	// foldable either (do not kill what you do not understand).
	ActivityUnknown Activity = iota
	// ActivityIdleWait: the turn is over and the next move belongs to a human or to the
	// clock. Foldable, and folding loses nothing.
	ActivityIdleWait
	// ActivityHumanWait: stopped waiting for a human decision. Foldable, but the pending
	// interaction must be carried over before folding (docs/log/75 §75.6). Not a reason to
	// keep the container awake — a human wait can last days.
	ActivityHumanWait
	// ActivityMachineBusy: a machine is working. Must not be touched.
	ActivityMachineBusy
)

// State names. The Agent side (internal/agents/notify.go, internal/status) is
// authoritative; these are copies of the strings that arrive over the wire.
const (
	StateWorking = "working"
	// StateCompacting is codex running a context compaction (WireLive in agents/codex).
	// Without a classification it falls to unknown and the whole workspace stops in the
	// middle of the compaction, because a working machine is then not counted as a reason
	// to stay awake. Per decision 9 what is not understood falls on neither side, but this
	// one is understood: it is machineBusy.
	StateCompacting = "compacting"
	StateIdle       = "idle"
	StateQuestion   = "question"
	StatePlan       = "plan"
	StatePermission = "permission"
	StateBlocked    = "blocked"
	StateAuth       = "auth"
	StateLimited    = "limited"
	StateSpendLimit = "spend_limit"
)

// BusyState reports whether the state alone means "a machine is working".
//
// The list lives here only; idle_forecast.go's holdersOf reads it rather than keeping a
// copy. Written in two places, a newly added state gets forgotten in one of them:
// StateCompacting was added to ActivityOf alone while holdersOf still looked at
// working, so the reaper correctly refused to stop while the screen said "stopping soon"
// — a repeat of the docs/log/75 decision 11 violation (the screen publishes the reaper's
// decision as it is).
func BusyState(state string) bool {
	switch state {
	case StateWorking, StateCompacting:
		return true
	}
	return false
}

// BusyProgressLapse is how long a working / compacting row may show no sign of progress
// before it stops holding the Workspace awake (#1818).
//
// The Agent's progress age already counts a pane repaint and a live tool process as progress,
// so a legitimate long run (a build, a long answer being drawn) keeps it fresh; only a row
// frozen on every axis — a dead turn whose source never records an end — lapses. Generous on
// purpose: wrongly folding a working turn costs more than holding an idle Workspace for an
// extra hour.
const BusyProgressLapse = time.Hour

// ProgressLapsed reports whether a busy row's progress is older than BusyProgressLapse.
//
// The decision reads ProgressAgeSec, the age the Agent computed on its own clock: comparing
// ProgressAt with this process's clock would lapse every row of a Workspace whose clock runs an
// hour behind, live tool or not. Absent means "no evidence" (an older Agent, or a row whose
// live signals the Agent could not observe) and holds, today's behaviour. The pin and
// BackgroundBusy are decided before this and are never subject to it.
//
// The reaper (ActivityOf) and the forecast (holdersOf) both go through here, so the
// screen and the decision cannot disagree (docs/log/75 decision 11).
func ProgressLapsed(s Session) bool {
	return time.Duration(s.ProgressAgeSec)*time.Second > BusyProgressLapse
}

// BackgroundLapsed reports whether a BackgroundBusy row has been busy longer than bgMax.
//
// A process-tree detector cannot tell a dev server's wrapper shell from a job, and neither
// does CPU time, so the only bound on "background work holds the Workspace" is how long the
// period has lasted (#2338). Like ProgressLapsed it reads the age the Agent computed on its own
// clock. Absent age (an older Agent) holds, and bgMax <= 0 disables the bound. The keep-awake
// pin is decided before this and is never subject to it.
//
// The reaper (ActivityAt) and the forecast (holdersOf) both go through here.
func BackgroundLapsed(s Session, bgMax time.Duration) bool {
	if bgMax <= 0 || s.BackgroundAgeSec <= 0 {
		return false
	}
	return time.Duration(s.BackgroundAgeSec)*time.Second > bgMax
}

// ActivityOf classifies one live session row. bgMax is the tenant's effective
// background_hold_max (<= 0 = unbounded).
//
// A row that is not alive is ActivityUnknown: neither foldable, nor a reason to stay awake.
func ActivityOf(s Session, bgMax time.Duration) Activity {
	return ActivityAt(s, time.Now(), bgMax)
}

// ActivityAt is ActivityOf at a given instant, so the progress bound is testable.
func ActivityAt(s Session, now time.Time, bgMax time.Duration) Activity {
	if !s.Alive {
		return ActivityUnknown
	}
	// The user's "do not stop" pin (docs/log/75). It sits outermost because for shell /
	// ssm — the only escape hatch those have — state is empty, i.e. unknown, so none of
	// the branches below would ever catch it. It applies to live rows only (the !Alive
	// check above), so a pin on a dead session cannot hold the container.
	if KeepAwake(s.KeepAwakeUntil, now) {
		return ActivityMachineBusy
	}
	// BackgroundBusy is orthogonal to state: with state idle there can still be a
	// run_in_background job, an in-process subagent / Workflow, or a background shell in
	// state S (the Agent's WireLive sets it). Checked first on the machineBusy side — the
	// reaper never looked at it and halted / stopped running background work with it.
	if s.BackgroundBusy {
		if BackgroundLapsed(s, bgMax) {
			// Same treatment as a lapsed working row: not holding, not foldable (#2338).
			return ActivityUnknown
		}
		return ActivityMachineBusy
	}
	if BusyState(s.State) {
		if ProgressLapsed(s) {
			// Not holding, and not foldable either: what the row is doing is not known any
			// more, and a halt of something that may still be running is not ours to decide.
			return ActivityUnknown
		}
		return ActivityMachineBusy
	}
	switch s.State {
	case StateIdle, StateLimited:
		// limited is a wait on the clock: CP's scheduled run wakes it at the reset time
		// (docs/log/47 §4-9), so folding loses nothing — the same treatment as idle.
		return ActivityIdleWait
	case StateQuestion, StatePlan, StatePermission, StateBlocked, StateAuth, StateSpendLimit:
		// blocked (the limit menu), auth (re-authentication) and spend_limit (a quota
		// raise) are all "a human acts now", a human wait like question / plan /
		// permission. Waiting does not resolve them by itself.
		return ActivityHumanWait
	}
	return ActivityUnknown
}

// HoldsWorkspace reports whether tier 2 must leave the workspace running while this row
// exists.
//
// Only while a machine is working. A human wait (question / plan / permission / blocked /
// auth / spend_limit) is not a reason — it can last days, and keeping the container awake
// for it bills the user straight through (docs/log/75 §75.1; question surviving as the one
// exception was exactly the cause of "an open AUQ means the workspace never stops").
//
// That folding loses nothing is guaranteed by carry-over (docs/log/75 §75.6): a pending
// question/plan/permission is moved to carried just before the halt, and answering it from
// the Console resumes the session and delivers it.
func HoldsWorkspace(s Session, bgMax time.Duration) bool {
	return ActivityOf(s, bgMax) == ActivityMachineBusy
}

// Tier1Reapable reports whether tier 1 (session halt) may take this row: foldable, i.e.
// neither machineBusy nor unknown. Which timeout applies is decided by the caller from the
// classification (idleWait: session_idle_timeout, humanWait: interaction_idle_timeout).
func Tier1Reapable(s Session, bgMax time.Duration) bool {
	a := ActivityOf(s, bgMax)
	return a == ActivityIdleWait || a == ActivityHumanWait
}

// KeepAwake reports whether a user pin is still in force.
//
// An unreadable value means "not pinned": the string is written by af's own Agent, so a
// broken one is a bug, and the worst way for that bug to surface is "the workspace never
// stops" — billing silently forever. Erring the other way (failing to protect) costs one
// job, which the user can start again.
func KeepAwake(until string, now time.Time) bool {
	if until == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return false
	}
	return now.Before(t)
}

// Tier1Foldable splits kinds by "is halting this safe" (docs/log/75 P5).
//
// A halt is a resumable stop (claude via --resume, managed by reconnecting the runtime
// handle), so an agent session of any kind may be folded. shell / ssm are the exception:
// halting one means killing the job it is running, and af cannot see what that job is (a
// foreground command name does not tell an abandoned less from a build, and ssm always
// shows aws). Anything worth protecting is declared with the "do not auto-stop" pin.
//
// An empty string is an old session carrying no kind, i.e. claude (the same default as
// normalizeKind).
func Tier1Foldable(kind string) bool {
	switch kind {
	case "shell", "ssm":
		return false
	}
	return true
}
