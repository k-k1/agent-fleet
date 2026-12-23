package agents

import (
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// LimitKind splits a turn that ended on a limit into the two kinds whose next move is
// opposite. Both arrive as 429 / `error:"rate_limit"`, so code alone cannot tell them apart
// (docs/log/47 §4-10).
type LimitKind string

const (
	// LimitWindow is a window of time (5-hour / weekly / per-model). Waiting clears it, so
	// it is eligible for auto-resume.
	LimitWindow LimitKind = "window"
	// LimitSpend is a spend or balance cap. Waiting never clears it — raising the cap or
	// adding credit is a billing decision — so no auto-resume is armed and it must not call
	// itself "waiting for the limit to lift".
	LimitSpend LimitKind = "spend"
)

// UsageLimiter is an optional Agent capability: the kind's usage limit can be seen for a
// session, so sessionx's rate-limit sweep may book an auto-resume at the instant it lifts. It is
// resolved by the registry key of the NORMALISED kind (an empty or legacy kind is claude); a
// kind without it is never looked at, which is what every kind but claude, codex and muse gets.
type UsageLimiter interface {
	UsageLimitTraits() UsageLimitTraits
}

// UsageLimitTraits is one kind's answers to the sweep's questions. Each field names what breaks
// without it.
type UsageLimitTraits struct {
	// NativeResume identifies the CLI's own in-process wait and continuation.
	NativeResume bool
	// ManagedOnly restricts the watch to Managed sessions: a Terminal session of the kind leaves
	// no evidence that THIS session's turn died on the limit (codex's rollout records the
	// account's percentages whether or not the session ran into the wall). Without it a Terminal
	// session would be booked on another session's limit.
	ManagedOnly bool
	// PaneMenu reports that the session's tmux pane is pinned on the kind's rate-limit menu.
	// Nil for a kind that draws none; the sweep then never spends a tmux call on it. A menu
	// means an account window, the kind of limit waiting clears.
	PaneMenu func(name string) bool
	// AtLimit reports whether the session's last turn is sitting at its usage limit now, and
	// which shape of limit it is. Without it nothing opens an episode.
	AtLimit func(m session.Meta) (LimitKind, bool)
	// StoppedAtLimit is AtLimit for a session that is not running, for a kind whose AtLimit reads
	// the pane a stop takes away; it must answer from what is on disk. Nil = AtLimit answers for
	// a stopped session too. Without it the stopped row names neither the limit nor the reset.
	StoppedAtLimit func(m session.Meta) (LimitKind, bool)
	// ResetAt is the instant the limit lifts plus the evidence for it; ok=false means no
	// instant can be named and nothing is booked. menu says the episode came with a pane
	// menu. Without it nothing can be scheduled.
	ResetAt func(m session.Meta, menu bool, now time.Time) (time.Time, string, bool)
	// RefusalID names the refusal AtLimit reads now, by the request it refused: the same answer for
	// as long as that refusal is the newest turn's outcome, across a restart too, and another one
	// for the refusal of a later request. ok=false when it cannot tell, or when what ResetAt reads may
	// still be an older refusal. Without it a booking cannot
	// follow a newer refusal (another model, another window) and keeps the older one's reset. Nil =
	// the kind cannot tell two refusals apart.
	RefusalID func(m session.Meta) (string, bool)
	// LiftedEarly reports that the limit behind a booking has lifted BEFORE the booked instant
	// (a reset credit, a plan change): source is the evidence the booking recorded, bookedAt
	// the booked instant, episodeAt when the episode opened. It must rest on a reading OBSERVED
	// after episodeAt, and answers false whenever it cannot tell. Nil = the kind cannot see
	// an early lift and its bookings stay at the natural reset.
	// RefreshEvidence refreshes whatever LiftedEarly reads. It may block on the network, so
	// the sweep calls it outside its locks, once per kind per tick, and only while some booking
	// could still move. Nil = LiftedEarly reads nothing that needs a refresh.
	RefreshEvidence func()
	LiftedEarly     func(source string, bookedAt, episodeAt time.Time) bool
	// RanTurnSince reports that the session completed a turn successfully after at, i.e. it
	// moved on by hand and a booked "the limit has reset, continue" prompt would land on
	// unrelated work. false when it cannot tell. Nil = never cancelled for this reason.
	RanTurnSince func(m session.Meta, at time.Time) bool
	// CompletedAfterMark tests a stopped Terminal session's own record for a successful
	// turn answering a user step after the episode's saved LiveStateTraits.TurnMark.
	CompletedAfterMark func(m session.Meta, mark string) bool
	// RecordedSince reports that the session's own record of its turns grew a real turn record
	// after at: something moved it off the stop an episode opened at, even when the Agent saw
	// neither the turn's start nor its input (a prompt typed straight into a TUI pane whose hook was
	// lost). The sweep reads it only for an episode whose resume did not land. Nil = the kind has
	// no such record the Agent does not already see (its input always passes through the Agent).
	RecordedSince func(m session.Meta, at time.Time) bool
	// ListProbe lets the session list call AtLimit for an idle queue-run session that has no
	// episode yet, so the run reads limited (and the queue waits) before the first sweep instead
	// of closing as a normal finish. Only for a kind whose AtLimit is one cheap read: a pane, or
	// claude's transcript tail window.
	ListProbe bool
}
