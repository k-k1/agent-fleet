package agentsession

import (
	"testing"
	"time"
)

// This table is the condition table of docs/log/75 §75.5 itself. Add a state, add a row
// here: a state missing from it falls to ActivityUnknown, which is neither folded nor a
// reason to stay awake.
func TestSessionActivityClassification(t *testing.T) {
	cases := []struct {
		name string
		in   Session
		want Activity
	}{
		{"working: a machine is running", Session{Alive: true, State: StateWorking}, ActivityMachineBusy},
		// codex context compaction. Missing from the table it falls to unknown, and the
		// whole workspace can then stop in the middle of the compaction.
		{"compacting: a machine is running too", Session{Alive: true, State: StateCompacting}, ActivityMachineBusy},
		{"idle: foldable", Session{Alive: true, State: StateIdle}, ActivityIdleWait},
		{"limited: waiting on a clock, same as idle", Session{Alive: true, State: StateLimited}, ActivityIdleWait},
		{"question: waiting on a human", Session{Alive: true, State: StateQuestion}, ActivityHumanWait},
		{"plan: waiting on a human", Session{Alive: true, State: StatePlan}, ActivityHumanWait},
		{"permission: waiting on a human", Session{Alive: true, State: StatePermission}, ActivityHumanWait},
		{"blocked: waiting on a human", Session{Alive: true, State: StateBlocked}, ActivityHumanWait},
		{"auth: waiting on a human", Session{Alive: true, State: StateAuth}, ActivityHumanWait},
		{"spend_limit: waiting on a human", Session{Alive: true, State: StateSpendLimit}, ActivityHumanWait},
		// backgroundBusy is orthogonal to state (docs/log/75 D3).
		{"idle with background work is machineBusy", Session{Alive: true, State: StateIdle, BackgroundBusy: true}, ActivityMachineBusy},
		{"question with background work is machineBusy", Session{Alive: true, State: StateQuestion, BackgroundBusy: true}, ActivityMachineBusy},
		// What cannot be known falls on neither side.
		{"shell has an empty state", Session{Alive: true, Kind: "shell", State: ""}, ActivityUnknown},
		{"an unknown state is unknown", Session{Alive: true, State: "teleported"}, ActivityUnknown},
		{"a stopped row is out of scope", Session{Alive: false, State: StateWorking}, ActivityUnknown},
		{"a stopped row is out of scope even with the background flag still set", Session{Alive: false, BackgroundBusy: true}, ActivityUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ActivityOf(c.in, 0); got != c.want {
				t.Errorf("sessionActivity(%+v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// Tier 2 refuses to stop only while a machine is working. That every human wait —
// question included — is false here is the whole point: while question was true, a
// workspace with an open AUQ never stopped and billed straight through
// (docs/log/75 §75.1).
func TestHoldsWorkspace(t *testing.T) {
	cases := []struct {
		state string
		bg    bool
		want  bool
	}{
		{StateWorking, false, true},
		{StateIdle, true, true}, // background work (D3)
		{StateQuestion, true, true},
		{StateQuestion, false, false}, // the case this exists for
		{StateIdle, false, false},
		{StateLimited, false, false},
		{StatePlan, false, false},
		{StatePermission, false, false},
		{StateBlocked, false, false},
		{StateAuth, false, false},
		{StateSpendLimit, false, false},
		{StateCompacting, false, true}, // never stop mid-compaction
		{"", false, false},
	}
	for _, c := range cases {
		s := Session{Alive: true, State: c.state, BackgroundBusy: c.bg}
		if got := HoldsWorkspace(s, 0); got != c.want {
			t.Errorf("holdsWorkspace(state=%q bg=%v) = %v, want %v", c.state, c.bg, got, c.want)
		}
		if dead := (Session{State: c.state, BackgroundBusy: c.bg}); HoldsWorkspace(dead, 0) {
			t.Errorf("holdsWorkspace(dead state=%q) = true, want false", c.state)
		}
	}
}

// Tier 1 takes everything foldable (the idle side plus human waits). A folded interaction
// is moved to carried, so nothing is lost (docs/log/75 §75.6). Only unknown (shell / ssm,
// unrecognised states) is out of scope.
func TestTier1Reapable(t *testing.T) {
	reapable := map[string]bool{
		StateIdle: true, StateLimited: true, StateSpendLimit: true,
		StateQuestion: true, StatePlan: true, StatePermission: true,
		StateBlocked: true, StateAuth: true,
	}
	for _, st := range []string{StateWorking, StateCompacting, StateIdle, StateQuestion, StatePlan,
		StatePermission, StateBlocked, StateAuth, StateLimited, StateSpendLimit, ""} {
		s := Session{Alive: true, State: st}
		if got := Tier1Reapable(s, 0); got != reapable[st] {
			t.Errorf("tier1Reapable(%q) = %v, want %v", st, got, reapable[st])
		}
	}
	// An idle row holding background work is not folded (D3).
	if Tier1Reapable(Session{Alive: true, State: StateIdle, BackgroundBusy: true}, 0) {
		t.Error("tier1Reapable(idle+backgroundBusy) = true, want false: it kills background work that is running")
	}
	if Tier1Reapable(Session{State: StateIdle}, 0) {
		t.Error("tier1Reapable(dead, 0) = true, want false")
	}
}

// The do-not-stop pin (docs/log/75). shell / ssm carry no state, so none of the branches
// further in ever catch them: the pin only means anything if it applies at the outermost
// point of the classification.
func TestKeepAwakePin(t *testing.T) {
	future := time.Now().Add(time.Hour).Format(time.RFC3339)
	past := time.Now().Add(-time.Minute).Format(time.RFC3339)

	// A shell (empty state) is protected too — the reason the pin exists.
	shell := Session{Alive: true, Kind: "shell", KeepAwakeUntil: future}
	if got := ActivityOf(shell, 0); got != ActivityMachineBusy {
		t.Errorf("pinned shell = %v, want machineBusy", got)
	}
	if !HoldsWorkspace(shell, 0) {
		t.Error("a pinned shell is not holding the workspace")
	}
	if Tier1Reapable(shell, 0) {
		t.Error("tier 1 was about to fold a pinned row")
	}
	// An idle claude is protected the same way (a long unattended run one wants left alone).
	if !HoldsWorkspace(Session{Alive: true, Kind: "claude", State: StateIdle, KeepAwakeUntil: future}, 0) {
		t.Error("a pinned idle session is not protected")
	}
	// An expired pin does not hold — this is what keeps a forgotten pin from billing forever.
	if HoldsWorkspace(Session{Alive: true, Kind: "shell", KeepAwakeUntil: past}, 0) {
		t.Error("an expired pin is still in force")
	}
	// A pin on a dead session does not hold the container.
	if HoldsWorkspace(Session{Kind: "shell", KeepAwakeUntil: future}, 0) {
		t.Error("a pin on a stopped session held the workspace")
	}
	// An unreadable value falls to "not pinned" rather than to billing on in silence.
	if HoldsWorkspace(Session{Alive: true, Kind: "shell", KeepAwakeUntil: "いつまでも"}, 0) {
		t.Error("an unreadable deadline took effect as a pin")
	}
	if KeepAwake("", time.Now()) {
		t.Error("an empty value is not a pin")
	}
}

// The tier 1 kind gate (docs/log/75 P5). shell / ssm are the only exception; get it wrong
// and the halt kills a running job af cannot even see.
func TestTier1Foldable(t *testing.T) {
	for _, k := range []string{"claude", "codex", "opencode", "copilot", "cursor", "kiro", "agy", ""} {
		if !Tier1Foldable(k) {
			t.Errorf("tier1Foldable(%q) = false, want true (halt is resumable)", k)
		}
	}
	for _, k := range []string{"shell", "ssm"} {
		if Tier1Foldable(k) {
			t.Errorf("tier1Foldable(%q) = true, want false (it kills a running job)", k)
		}
	}
}
