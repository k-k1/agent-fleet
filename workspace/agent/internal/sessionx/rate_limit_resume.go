package sessionx

// Dismissing the usage-limit modal, and resuming automatically at the reset instant
// (docs/log/47 §4-4, extended to codex managed in §4-12).
//
// A claude that hit its limit puts up a menu (/rate-limit-options) and stops waiting for a
// keypress. docs/log/47 §4-3 only made that *readable* as blocked; the session stays stuck.
// The two steps that actually move it forward:
//
//	1. Confirm the menu's default (1. Stop and wait for limit to reset) and return the pane
//	   to its waiting prompt. Done regardless of the setting: while the menu is up the
//	   session accepts nothing, and the choice is the one that spends nothing, so this is
//	   not deciding on the user's behalf (tmuxx.DismissRateLimitModal).
//	2. Register a one-shot schedule with the CP that sends "carry on" to this same session
//	   at the instant the limit lifts (claude.ResetAt). Toggled by the "auto-resume after
//	   usage limit reset" setting.
//
// Why the waiting is handed to the CP scheduler: once step 1 clears the menu the session is
// an ordinary idle one, so during the hours until the reset the idle-reaper may stop the
// whole workspace (which is fine - the turn is over). An in-process timer cannot survive
// that, but a CP schedule with wake_policy=wake wakes the workspace before injecting
// (docs/log/38 P6, session_mode=reuse = inject into an existing session).
//
// The order is 2 then 1: a successful dismissal removes the menu and this detection path
// never opens again, so the resume is booked first. Only when booking fails does a later
// tick retry it from the state file (rateLimitFollowUp).
//
// codex managed (§4-12) goes through the same episode machine with step 1 dropped: there is no
// menu to dismiss, so all of it is the booking. Only the two kind-specific questions are
// answered per kind — "is this session at its limit right now" (atUsageLimit) and "when does
// the limit lift" (usageLimitResetAt); everything after that (the episode file, the notices,
// the retries, the retirement) is shared, because none of it is claude-shaped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

const (
	rateLimitNoticeReached = "rate-limit-reached"
	rateLimitNoticeResumed = "rate-limit-resumed"
	// rateLimitWatchInterval is the sweep cadence. A minute is enough - the wait ahead is
	// hours long, and this interval is exactly the worst-case delay between the menu
	// appearing and it being dismissed.
	rateLimitWatchInterval = time.Minute
	// maxRateLimitDismissTries bounds the Enter presses per episode. A dismissal fails only
	// when the selection has moved to 2 (a person is at the keyboard) or the TUI changed
	// shape, and neither is fixed by keeping on hammering the key. At the bound the session
	// is simply left blocked, waiting for a human.
	maxRateLimitDismissTries = 3
	// maxRateLimitScheduleTries bounds the CP registration attempts per episode (a CP that
	// is only briefly unreachable goes through on the next tick).
	maxRateLimitScheduleTries = 5
	// rateLimitResumeLead is the floor on how soon a resume may be scheduled. An immediate
	// resume - the reset instant has already passed because the menu sat there for hours -
	// also goes through this floor: the scheduler ticks once a minute, so anything shorter
	// means nothing.
	rateLimitResumeLead = 2 * time.Minute
	// rateLimitSameReset is how far apart two refusals' resets may be read and still be the same
	// one: a reset counted from the banner's first sighting is late by up to a sweep. It is also the
	// window in which the CP takes a request for a resend of the booking it has.
	rateLimitSameReset = 5 * time.Minute
	// rateLimitCleanupGrace is how long after the scheduled instant the episode is kept
	// before the spent once-schedule is deleted and the state file dropped.
	rateLimitCleanupGrace = 30 * time.Minute
	// rateLimitRebookSettle is how long after a booked resume has fired an episode is given
	// before a session that is STILL at its limit is treated as a new one (episodeSpent).
	// It is not zero because the evidence lags the delivery: the resumed turn has to reach the
	// CLI and write its first record before "at the limit" turns false, and rolling over inside
	// that window would book against the limit the resume was already sent for. Two scheduler
	// ticks plus one watch tick is enough of a margin, and the cost of waiting it out is one
	// sweep (measured 2026-09-14 scpigmc: the refusal came back within a minute of the fire).
	rateLimitRebookSettle = 3 * time.Minute
	// rateLimitEpisodeTTL drops an episode that never got a resume time (auto-resume off, or
	// no instant could be determined) so a stale file can't suppress the next episode.
	rateLimitEpisodeTTL = 12 * time.Hour
)

// rateLimitState is one usage-limit episode for one session: it exists from the moment
// the menu is seen until the scheduled resume has come and gone. It gets its own file for
// the same reason resumeState does: it does not ride along in Meta, which has many writers.
type rateLimitState struct {
	At            string `json:"at"`                      // when the episode was detected (RFC3339)
	Menu          bool   `json:"menu,omitempty"`          // limit came with a menu (= an account window)
	DismissTries  int    `json:"dismissTries,omitempty"`  // Enter presses sent
	Dismissed     bool   `json:"dismissed,omitempty"`     // the menu was confirmed gone
	LastTry       string `json:"lastTry,omitempty"`       // most recent dismissal attempt
	ResumeAt      string `json:"resumeAt,omitempty"`      // scheduled auto-resume instant (RFC3339)
	Source        string `json:"source,omitempty"`        // evidence for the instant (banner / capture ...)
	ScheduleID    string `json:"scheduleId,omitempty"`    // schedule id on the CP side
	ScheduleTries int    `json:"scheduleTries,omitempty"` // registration attempts
	// Spend marks an episode opened by a spend/balance limit (agents.LimitSpend). Unlike a
	// window limit it does not end at an instant, so nothing is booked, ResumeAt stays empty,
	// and the episode is retired only once the transcript tail is no longer at the limit
	// (episodeStale / rateLimitFollowUp).
	Spend bool `json:"spend,omitempty"`
	// FiredDuringMove is ScheduleID when that booking fired while a move held the session's
	// input closed and was refused (ADR 0115 decision 11.2). The once-schedule is then spent,
	// and a move that rolls back books the resume again (repairRateLimitBookingAfterMove).
	FiredDuringMove string `json:"firedDuringMove,omitempty"`
	// MovedFrom is the booking a replacement left behind and has still to cancel. It is written in
	// the SAME file write as the new ScheduleID, so a crash or a failed cancel can never forget
	// the old booking; settleMovedFrom retires it.
	MovedFrom string `json:"movedFrom,omitempty"`
	// OpenedAt is when the episode opened, to the nanosecond: At is cut to the second, and a turn
	// that starts within that second must still count as after it (movedOffStop).
	OpenedAt string `json:"openedAt,omitempty"`
	// OpenedMark is where the kind's polled turn identity stood when the episode opened
	// (LiveStateTraits.TurnMark; agy's newest step), so a turn whose start hook was lost still
	// shows as one that completed after the stop (completedTurnSince).
	OpenedMark string `json:"openedMark,omitempty"`
	// Refusal is the newest refusal the booking was weighed against (UsageLimitTraits.RefusalID).
	// It is written even when that refusal kept the booking: its countdown is only right near its
	// first sighting, so it must not be weighed again after an Agent restart (rateLimitRebookNewer).
	Refusal string `json:"refusal,omitempty"`
	// BookingOp is the op of a booking request the CP has not answered: it may hold a row for it, whose
	// id is not known (rate_limit_lookup.go). It is written before the request.
	BookingOp string `json:"bookingOp,omitempty"`
	// Rebook is the episode that replaces this one once its booking is made: that of a newer refusal,
	// or this one moved to an earlier instant. It is written before the CP is asked and replaces this
	// episode with the write that records the id, so an Agent that stopped in between, or lost the
	// answer, finds the row by its BookingOp (finishRateLimitRebook).
	Rebook *rateLimitState `json:"rebook,omitempty"`
	// Held is the ScheduleID the CP last answered pending or paused for past its instant
	// (rateLimitBookingVerdict). Only that answer lets the chip outlive the clock.
	Held string `json:"held,omitempty"`
	// HeldPaused says that answer was paused: a person holds the row, so nothing says when, or
	// whether, the session resumes (currentRateLimitEpisode).
	HeldPaused bool `json:"heldPaused,omitempty"`
	// Unlanded is when the episode was retired because its booking ended (the CP's terminal answer)
	// while nothing moved the session since it opened: the resume did not land, and the session is at
	// the same stop. Its row is deleted and nothing is booked for that stop again; something moving
	// the session (a new stop), the session leaving its limit, or rateLimitUnlandedTTL ends it
	// (retireUnlandedEpisode, docs/log/47 §4-16).
	Unlanded string `json:"unlanded,omitempty"`
}

var RateLimitStates = fstore.JSON[rateLimitState](paths.AgentStateDir, "session-rate-limit", ".json")

// The side effects stay replaceable: tests have neither tmux nor a CP.
var (
	dismissRateLimitModal = tmuxx.DismissRateLimitModal
	putRateLimitSchedule  = createRateLimitSchedule
	dropRateLimitSchedule = deleteRateLimitSchedule
	// dropUnpausedRateLimitSchedule leaves a row that is paused or no longer the session's resume, and
	// says which.
	dropUnpausedRateLimitSchedule = deleteRateLimitScheduleUnlessPaused
	// dropSessionResume leaves a row that is no longer the session's resume, and says so.
	dropSessionResume = deleteSessionResume
)

// StartRateLimitWatch runs the sweep for the life of the agent.
//
// Why a dedicated loop rather than riding along on the list-polling path: dismissal and
// resume are worth nothing unless they work while nobody is looking. wireSession is a read
// path that runs only when the Console or CP calls it, and a side effect placed there turns
// this into a feature that works only if someone has a screen open.
func StartRateLimitWatch() {
	go func() {
		time.Sleep(45 * time.Second) // let tmux and the CP come up after a start
		var sweep rateLimitSweep
		for {
			sweep.rateLimitTick(time.Now())
			time.Sleep(rateLimitWatchInterval)
		}
	}()
}

type rateLimitSweep struct {
	outcomeTimeLeft     time.Duration
	firstSkippedSession string
}

// rateLimitTick is one sweep: every watched session is classified as "at its usage limit
// now" (recover) or "has an open episode" (follow up / clean up). ListMetas is deliberately
// the only population gate: origin=operator / owner conversation / instruction-ledger
// presence are irrelevant, so a standalone session launched directly from Console is
// recovered exactly like one launched or steered by an assistant.
//
// For claude, detection has two paths because a limit has more than one shape (see the comment
// on claude.UsageLimitAbort): an account window pins the pane on a menu waiting for a human,
// while a per-model limit prints a one-line error and returns to the ordinary input box.
// The latter is indistinguishable from the pane, so it is picked up from the transcript
// tail. The pane is checked first because a visible menu means the session is stuck right
// now, which is the more urgent case — and it is claude-only: no other kind draws a menu, so
// reading a pane for them would only cost a tmux call that can never say yes.
func (s *rateLimitSweep) rateLimitTick(now time.Time) {
	retryRateLimitScheduleCleanups()
	pruneRefusedInMemory(time.Now())
	metas := session.ListMetas()
	refreshEarlyLiftEvidence(metas, now)
	// Start with the first session skipped last time so a slow booking cannot starve others.
	start := max(0, slices.IndexFunc(metas, func(m session.Meta) bool { return m.Name == s.firstSkippedSession }))
	s.firstSkippedSession = ""
	s.outcomeTimeLeft = rateLimitOutcomeBudget
	for i := range metas {
		m := metas[(start+i)%len(metas)]
		if !rateLimitWatched(m) {
			continue
		}
		s.rateLimitTickSession(m, now)
	}
}

// refreshEarlyLiftEvidence runs each kind's RefreshEvidence once, and only while one of its
// sessions holds a booking that could still move (rateLimitMoveEarly's own preconditions). It
// runs before the per-session loop, outside every lifecycle lease and episode lock, because the
// refresh can block on the network.
func refreshEarlyLiftEvidence(metas []session.Meta, now time.Time) {
	done := map[string]bool{}
	for _, m := range metas {
		kind := NormalizeKind(m.Kind)
		if done[kind] || !rateLimitWatched(m) {
			continue
		}
		tr, ok := usageLimitTraits(m)
		if !ok || tr.RefreshEvidence == nil || tr.LiftedEarly == nil {
			continue
		}
		st, has := RateLimitStates.Read(m.Name)
		if !has || st.Spend || st.ScheduleID == "" || st.Source == rateLimitSourceResetEarly ||
			futureInstant(st.ResumeAt, now.Add(rateLimitResumeLead)) == "" {
			continue
		}
		done[kind] = true
		tr.RefreshEvidence()
	}
}

// rateLimitTickSession is one session's step of the sweep, under the session's lifecycle gate.
// m comes from the sweep's ListMetas, which a move may have overtaken since: Enter re-reads the
// meta under the gate and refuses a session that is moving or moved, so nothing is booked for
// it (ADR 0115 decision 11.5). The lease is held for the whole step rather than just around
// putRateLimitSchedule, so the episode file that records the booking is written before a move
// can close input — a move that then commits finds the id there and cancels it.
func (s *rateLimitSweep) rateLimitTickSession(m session.Meta, now time.Time) {
	lease, err := lifegate.Enter(context.Background(), m.Name)
	if err != nil {
		return
	}
	defer lease.Release()
	// m is the sweep's snapshot, which a route switch (or a move) may have overtaken while this
	// step waited for the gate. Every decision below rests on the session as it is now: a stale
	// subscription meta would read the old route's transcript abort as a limit of the new route
	// and book a resume against it.
	cur, ok := session.ReadMeta(m.Name)
	if !ok || !rateLimitWatched(cur) {
		return
	}
	m = cur
	episodeMu := rateLimitEpisodeLock(m.Name)
	episodeMu.Lock()
	defer episodeMu.Unlock()
	// A retired session books nothing. Checked under the episode lock the retire's snapshot also
	// takes, after the mark: either this step holds the lock first (the retire waits and cancels
	// what it books) or it sees the mark.
	if fresh, ok := session.ReadMeta(m.Name); !ok || isRetired(fresh) {
		return
	} else if fresh.Archived {
		// An archived session books nothing either, and a booking it still holds is cancelled
		// (rate_limit_archive.go).
		if !shelvedProvisionally(m.Name) {
			settleArchivedEpisode(m.Name)
		}
		return
	}
	st, has := RateLimitStates.Read(m.Name)
	if has && st.MovedFrom != "" {
		if st = settleMovedFrom(m, st); st.MovedFrom != "" {
			return // neither recorded nor cancelled: an episode that moves on now would forget the row
		}
	}
	if has && bookingUnknown(st) {
		st = s.findUnknownBooking(m, st, now)
		if st.Rebook != nil && bookingUnknown(st) {
			return // finishing the move would forget the row
		}
	}
	if has && st.Rebook != nil {
		// The older booking of work finished by hand goes first: the request below can wait on the CP
		// past that booking's instant. Rebook stays on file until it is finished.
		if _, settled := s.cancelMovedOnBooking(m, st, now, SessionAlive(m)); settled {
			st.ScheduleID, st.ResumeAt = "", ""
			_ = RateLimitStates.Write(m.Name, st)
		}
		var settled bool
		if st, settled = s.finishRateLimitRebook(m, st, now); !settled {
			return
		}
		if st.ScheduleID == "" {
			// The older booking went, in this sweep or an earlier one, and no row was made: nothing
			// is left to wait for, and a later limit needs an episode with its own tries.
			RateLimitStates.Remove(m.Name)
			return
		}
	}
	if has && st.ScheduleID != "" && st.FiredDuringMove == st.ScheduleID {
		// A booking a move refused, recorded on a session that is open again (the lease says so)
		// without the rollback having repaired it: book it again here.
		if cur, ok := session.ReadMeta(m.Name); ok {
			rebookSpentRateLimitBooking(cur, st, now)
		}
		return
	}
	alive := SessionAlive(m)
	if alive {
		if tr, _ := usageLimitTraits(m); tr.PaneMenu != nil && tr.PaneMenu(m.Name) {
			// Only an account window puts up a menu, and that is the kind waiting clears.
			s.rateLimitRecover(m, st, now, true, agents.LimitWindow)
			return
		}
		if kind, atLimit := atUsageLimit(m); atLimit {
			s.rateLimitRecover(m, st, now, false, kind)
			return
		}
	}
	if has {
		s.rateLimitFollowUp(m, st, now, alive)
	}
}

// rateLimitEpisodeLock is the lock every read-modify-write of one session's episode by the sweep,
// a move or a route switch holds (rate_limit_lifecycle.go). The lease alone does not order them: the sweep's is
// shared, and a refused booking that is repaired after a rollback holds none, so without it the
// sweep's write of the episode it read earlier wipes the id the repair just booked. Order: a
// lease, if any, before this lock; nothing takes the gate while holding it.
func rateLimitEpisodeLock(name string) *sync.Mutex {
	v, _ := rateLimitEpisodeLocks.LoadOrStore(name, &sync.Mutex{})
	return v.(*sync.Mutex)
}

var rateLimitEpisodeLocks sync.Map

// rateLimitWatched reports whether a usage limit can be SEEN for this session — which is what
// decides whether waiting it out can be automated at all.
//
// codex is included only under the managed driver because that is where the evidence lives:
// the app-server hands back a typed usageLimitExceeded for the turn it refused. A codex driven
// through its TUI leaves nothing behind that says "this turn died on the limit" (the rollout
// records the account's percentages, which are the same whether or not this session was the
// one that ran into the wall), so there is nothing to key an episode off. muse has only the
// managed driver, and its failed turn carries the 429 (muse/ratelimit.go). opencode and the
// other kinds have neither half yet.
func rateLimitWatched(m session.Meta) bool {
	tr, ok := usageLimitTraits(m)
	return ok && (!tr.ManagedOnly || m.DriverKind() == session.DriverManaged)
}

func claudeLaunchLimitMode(m session.Meta) string {
	const key = "AF_CLAUDE_LIMIT_RESUME_MODE"
	raw, err := tmuxx.Output("show-environment", "-t", "="+session.TmuxName(m.Name), key)
	if err == nil {
		switch mode := strings.TrimSpace(strings.TrimPrefix(string(raw), key+"=")); mode {
		case "af", "native", "off":
			return mode
		}
	}
	return uiprefs.ClaudeLimitResumeMode()
}

func hasNativeLimitResume(m session.Meta) bool {
	tr, ok := usageLimitTraits(m)
	return ok && tr.NativeResume
}

func rateLimitBookingEnabled(m session.Meta) bool {
	if hasNativeLimitResume(m) {
		return claudeLaunchLimitMode(m) == "af"
	}
	return uiprefs.RateLimitAutoResume()
}

func claudeTurnAfterLimit(m session.Meta, st rateLimitState) bool {
	episode, err := time.Parse(time.RFC3339, st.At)
	if err != nil {
		return false
	}
	if tr, ok := usageLimitTraits(m); ok && tr.RanTurnSince != nil && tr.RanTurnSince(m, episode) {
		return true
	}
	sid := session.UUID(m.Dir, m.Name)
	start, err := time.Parse(time.RFC3339Nano, status.LastTurnStart(sid))
	return err == nil && !start.Before(episode.Add(time.Second)) &&
		SessionAlive(m) && status.LiveState(sid) == "working" && !claudeStillAtLimit(m)
}

func claudeStillAtLimit(m session.Meta) bool {
	_, limited := atUsageLimit(m)
	return limited
}

func claudeOwnsLimitWait(m session.Meta) bool {
	if !hasNativeLimitResume(m) {
		return false
	}
	return tmuxx.ClaudeUsageLimitWait(tmuxx.CapturePane(session.TmuxName(m.Name)))
}

// usageLimitTraits is the kind's agents.UsageLimitTraits, resolved by the normalised kind so an
// empty or legacy kind is claude's. ok=false means the kind has no capability: its limit cannot
// be seen, so the sweep never asks it anything.
func usageLimitTraits(m session.Meta) (agents.UsageLimitTraits, bool) {
	a, _ := RegisteredAgent(NormalizeKind(m.Kind))
	if u, ok := a.(agents.UsageLimiter); ok {
		return u.UsageLimitTraits(), true
	}
	return agents.UsageLimitTraits{}, false
}

// atUsageLimit reports whether this session's last turn is sitting at its usage limit right
// now, and which shape of limit it is. It is the first of the two kind-specific questions.
func atUsageLimit(m session.Meta) (agents.LimitKind, bool) {
	if tr, ok := usageLimitTraits(m); ok && tr.AtLimit != nil {
		return tr.AtLimit(m)
	}
	return "", false
}

// usageLimitResetAt is the second kind-specific question: the instant the limit lifts, plus
// the evidence for it. ok=false means no instant can be named and nothing is booked.
func usageLimitResetAt(m session.Meta, st rateLimitState, now time.Time) (time.Time, string, bool) {
	if tr, ok := usageLimitTraits(m); ok && tr.ResetAt != nil {
		return tr.ResetAt(m, st.Menu, now)
	}
	return time.Time{}, "", false
}

// rateLimitRecover handles a session stopped by its usage limit. onMenu says which form it
// is: true = the pane is pinned on the /rate-limit-options menu, false = the transcript tail
// is a turn cut off by the limit (no menu, and the session can accept input).
func (s *rateLimitSweep) rateLimitRecover(m session.Meta, st rateLimitState, now time.Time, onMenu bool, kind agents.LimitKind) {
	heldPaused := false // a person's paused row: not deleted below, whatever the claude side wants
	if st.Unlanded != "" {
		if !movedOffStop(m, st) && !unlandedExpired(st, now) {
			return // the same stop its resume already failed to move: not booked again
		}
		st = rateLimitState{} // something moved the session since, so this limit is a new stop
	} else if !bookingUnknown(st) && (episodeStale(st, now) || episodeSpent(st, now)) {
		// A spend limit opens an episode of its own that books nothing (below), so a window
		// booking cannot be held on it.
		v, o := s.rateLimitBookingVerdict(m, st, now, kind != agents.LimitSpend)
		switch v {
		case bookingDeferred:
			return
		case bookingHeld:
			// The CP may still fire the row, or a person holds it: the episode stays as it is.
			st = markHeld(st, o)
			heldPaused = o == outcomePaused
		case bookingNotLanded:
			retireUnlandedEpisode(m, st, now)
			return
		case bookingReleased:
			st = rateLimitState{}
		default:
			// The previous episode is over - treat this as a new limit. Its once-schedule has
			// already fired (or is past saving); leaving the row behind would pile dead entries
			// up in the Console's scheduled-execution list, and the id is about to be forgotten.
			if st.ScheduleID != "" {
				cancelUnlessPaused(m.Name, st.ScheduleID)
			}
			st = rateLimitState{}
		}
	}
	if st.At == "" {
		st = openRateLimitEpisode(m, st, now)
		switch {
		case onMenu:
			log.Printf("rate-limit: %s is stopped on the usage-limit menu", m.Name)
		case kind == agents.LimitSpend:
			log.Printf("rate-limit: turn on %s was cut off by the spend/balance limit (needs a raised limit)", m.Name)
		default:
			log.Printf("rate-limit: turn on %s was cut off by the usage limit", m.Name)
		}
	}
	// Monotonic, never cleared: if a menu shows up partway through an episode, it counts as a
	// menu episode from then on. A menu that disappears is the sign the dismissal worked, so
	// the flag is not taken back.
	if onMenu {
		st.Menu = true
	}
	if kind == agents.LimitSpend {
		// Spend/balance limit: book nothing and raise no "usage limit reached" notice. Both
		// rest on the assumption that waiting clears it, which is a lie in this shape - waking
		// hits the same 429 and waiting never lifts it. The user already gets the turn-failed
		// notification and report carrying the wording verbatim ("...monthly spend limit ·
		// run /usage-credits..."). All af can add is a state visible in the list: the
		// agents.StateSpendLimit chip.
		st.Spend = true
		_ = RateLimitStates.Write(m.Name, st)
		return
	}
	if hasNativeLimitResume(m) && !heldPaused && (!rateLimitBookingEnabled(m) || claudeOwnsLimitWait(m)) && st.ScheduleID != "" {
		if cancelUnlessPaused(m.Name, st.ScheduleID) == nil {
			st.ScheduleID, st.ResumeAt, st.FiredDuringMove = "", "", ""
			st.ScheduleTries = 0
		}
	}
	st = s.rateLimitRebookNewer(m, st, now)
	st = scheduleRateLimitResume(m, st, now)
	st = s.rateLimitMoveEarly(m, st, now)
	notifyRateLimitReached(m, st)

	if onMenu && claudeLaunchLimitMode(m) != "native" && !st.Dismissed && st.DismissTries < maxRateLimitDismissTries && !triedRecently(st, now) {
		st.DismissTries++
		st.LastTry = now.Format(time.RFC3339)
		// Record before sending: a crash midway must not roll the count back and let the key
		// be pressed forever.
		_ = RateLimitStates.Write(m.Name, st)
		if dismissRateLimitModal(m.Name) {
			st.Dismissed = true
			log.Printf("rate-limit: dismissed the usage-limit menu on %s (1. wait for the reset)", m.Name)
		} else {
			log.Printf("rate-limit: could not dismiss the menu on %s (attempt %d/%d)",
				m.Name, st.DismissTries, maxRateLimitDismissTries)
		}
	}
	_ = RateLimitStates.Write(m.Name, st)
}

// openRateLimitEpisode stamps st as an episode opened now. OpenedAt is this session's own instant,
// not the sweep's: the sweep reaches it after the sessions before it, and a turn that started (and
// stopped) in between is the stop itself.
func openRateLimitEpisode(m session.Meta, st rateLimitState, now time.Time) rateLimitState {
	st.At, st.OpenedAt = now.Format(time.RFC3339), time.Now().Format(time.RFC3339Nano)
	if t := liveStateTraits(m.Kind); t.TurnMark != nil {
		st.OpenedMark, _ = t.TurnMark(m)
	}
	return st
}

// notifyRateLimitReached records the attention event once per episode. PutOnce's marker
// survives the CP draining the outbox, so a menu that remains visible across many watcher
// ticks cannot keep reappearing as unread. This event intentionally says only that the
// limit was reached: scheduling may be disabled or may still succeed on a later retry.
func notifyRateLimitReached(m session.Meta, st rateLimitState) {
	if st.At == "" {
		return
	}
	ev := notice.New(rateLimitNoticeReached, m.Name, m.Kind, session.Display(m))
	if at, err := time.Parse(time.RFC3339, st.At); err == nil {
		ev.CreatedAt = at.UTC().Format(time.RFC3339)
	}
	if err := notice.PutOnce("rate-limit-reached:"+m.Name+":"+st.At, ev); err != nil {
		log.Printf("rate-limit: could not store the usage-limit notice for %s: %v", m.Name, err)
	}
}

// notifyRateLimitResumeDelivered records a resume only after /input's delivery
// confirmation succeeded. A different schedule can carry the same fixed wording, so the
// delivered ID must still match the episode's booking.
func notifyRateLimitResumeDelivered(name, prompt, source, scheduleID string, now time.Time) {
	st, ok := rateLimitDeliveryEpisode(name, prompt, source, scheduleID)
	if !ok {
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok || !rateLimitWatched(m) {
		return
	}
	ev := notice.New(rateLimitNoticeResumed, m.Name, m.Kind, session.Display(m))
	ev.CreatedAt = now.UTC().Format(time.RFC3339)
	ev.Payload["resumeAt"] = st.ResumeAt
	if err := notice.PutOnce("rate-limit-resumed:"+scheduleID, ev); err != nil {
		log.Printf("rate-limit: could not store the auto-resume notice for %s: %v", m.Name, err)
	}
}

func rateLimitDeliveryEpisode(name, prompt, source, scheduleID string) (rateLimitState, bool) {
	if scheduleID == "" || source != TurnSourceSchedule || !isRateLimitResumePrompt(prompt) {
		return rateLimitState{}, false
	}
	st, ok := RateLimitStates.Read(name)
	return st, ok && st.ScheduleID == scheduleID
}

// wrapRateLimitDelivery adds the notice at the Agent, so the CP can send wording an Agent
// restored from before notice prefixes existed still recognises.
func wrapRateLimitDelivery(name, prompt, source, scheduleID string) string {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, rateLimitResumeNotice) {
		if _, ok := rateLimitDeliveryEpisode(name, trimmed, source, scheduleID); ok {
			return rateLimitResumeNotice + trimmed
		}
	}
	return prompt
}

// rateLimitFollowUp runs for a session with an open episode whose menu is already gone:
// retry a registration that failed while the menu was still up, then retire the episode.
func (s *rateLimitSweep) rateLimitFollowUp(m session.Meta, st rateLimitState, now time.Time, alive bool) {
	if bookingUnknown(st) {
		return // whatever the session did, there may be a row to keep or to cancel, and its id is needed
	}
	if st.Spend {
		// A spend limit does not end at an instant, so arriving here is the only termination
		// condition: on a live session the transcript tail is no longer at the limit, meaning
		// the limit was raised or another turn ran. A stopped session is left alone - it may
		// come back still at the same limit, and retiring it would leave the list saying
		// nothing until the next tick. A window booking made before the spend limit goes with it.
		if alive && cancelUnlessPaused(m.Name, st.ScheduleID) == nil {
			RateLimitStates.Remove(m.Name)
		}
		return
	}
	if st.Unlanded != "" {
		// A live session that is no longer at its limit has moved on. A stopped one may come back
		// still at the same stop, which must not be booked again, so the episode is kept.
		if alive {
			RateLimitStates.Remove(m.Name)
		}
		return
	}
	if movedOn, settled := s.cancelMovedOnBooking(m, st, now, alive); settled {
		RateLimitStates.Remove(m.Name)
		return
	} else if movedOn {
		return // the work is finished: its booking must not be moved earlier before it is cancelled
	}
	if next := scheduleRateLimitResume(m, st, now); next != st {
		st = next
		_ = RateLimitStates.Write(m.Name, st)
	}
	st = s.rateLimitMoveEarly(m, st, now)
	if !episodeStale(st, now) {
		return
	}
	// A stopped session still waits on its resume unless it completed work after the stop.
	switch v, o := s.rateLimitBookingVerdict(m, st, now, !alive && !completedTurnSince(m, st)); v {
	case bookingDeferred:
		return
	case bookingHeld:
		// A stopped session's resume may still wake it: the row is not deleted.
		if next := markHeld(st, o); next != st {
			_ = RateLimitStates.Write(m.Name, next)
		}
		return
	case bookingReleased:
		RateLimitStates.Remove(m.Name) // the paused row is the person's: forgotten, not deleted
		return
	case bookingNotLanded:
		if !alive {
			retireUnlandedEpisode(m, st, now)
			return
		}
		// A live session that is not at its limit has nothing left to dedupe: clean up below.
	}
	// Do not leave the spent once-schedule behind: dead rows pile up in the Console's list.
	if st.ScheduleID != "" {
		cancelUnlessPaused(m.Name, st.ScheduleID)
	}
	RateLimitStates.Remove(m.Name)
}

// rateLimitMoveEarly pulls a booked resume forward when the limit lifted before it (a reset
// credit, a plan change): the kind's LiftedEarly says so from the account view, and the booking
// moves to now+rateLimitResumeLead with Source "codex:reset-early". Only an open window episode
// with a ScheduleID and a still-future ResumeAt qualifies, and the kind's evidence is matched on
// the booking's recorded Source, which the move overwrites - so a booking moves at most once.
//
// The new schedule is created BEFORE the old one is cancelled: the CP has no way to change a
// once-schedule's instant that this code relies on, and a failure in between must leave a booking,
// never none. If the early resume is refused, the session is still at its limit when the lead
// has passed and episodeSpent re-books it (docs/log/47 §4-13), so a wrong reading costs one
// refused turn.
//
// A booking a person paused is left as it is and nothing is booked beside it: they stopped the resume
// of this very stop, and the limit lifting early does not change that. Once they resume the row, the
// next sweep moves it. When the CP does not say what state the row is in, nothing moves either: at
// worst the session resumes at the time first booked.
func (s *rateLimitSweep) rateLimitMoveEarly(m session.Meta, st rateLimitState, now time.Time) rateLimitState {
	if st.Spend || st.ScheduleID == "" || st.FiredDuringMove != "" || !rateLimitBookingEnabled(m) {
		return st
	}
	tr, ok := usageLimitTraits(m)
	if !ok || tr.LiftedEarly == nil {
		return st
	}
	booked, err := time.Parse(time.RFC3339, st.ResumeAt)
	if err != nil || !booked.After(now.Add(rateLimitResumeLead)) {
		return st // nothing to gain: due within the lead, or already past
	}
	episode, err := time.Parse(time.RFC3339, st.At)
	if err != nil || !tr.LiftedEarly(st.Source, booked, episode) {
		return st
	}
	if o := s.readOutcome(m.Name, st.ScheduleID); !o.answered() || o == outcomePaused {
		return st
	}
	at := now.Add(rateLimitResumeLead)
	next := st
	next.Source, next.ResumeAt = rateLimitSourceResetEarly, at.Format(time.RFC3339)
	log.Printf("rate-limit: the limit of %s lifted before %s: moving the auto-resume to %s",
		m.Name, booked.Local().Format("01/02 15:04"), at.Local().Format("01/02 15:04"))
	return beginRateLimitRebook(m, st, next, now)
}

// rateLimitRebookNewer moves the booking to the reset of a refusal newer than the one it was made
// for: the user went on by hand (often on another model) and was refused again by a quota that
// resets at another time, so the older booking would wake the session early into the same refusal,
// or hours after the limit it waits on has lifted. A newer refusal with the same reset keeps the
// booking. The caller has just seen the session at its limit.
//
// What the newer refusal is (its id, the opening mark, the reset) is read between two reads of its
// id: a turn that starts in between is left to the next sweep, so its end still counts as after this
// episode. When the CP does not say what state the old row is in (out of reach, or too old to tell)
// nothing is replaced, since a paused row is a person's and must not be deleted.
func (s *rateLimitSweep) rateLimitRebookNewer(m session.Meta, st rateLimitState, now time.Time) rateLimitState {
	tr, _ := usageLimitTraits(m)
	if tr.RefusalID == nil || bookingUnknown(st) {
		return st // the row that may be there is the older refusal's: its id is needed to move it
	}
	refusal, ok := tr.RefusalID(m)
	if !ok || refusal == st.Refusal {
		return st
	}
	if st.ScheduleID == "" || st.Refusal == "" {
		// Nothing booked yet, or a booking from before Refusal was recorded, which cannot be told
		// from this refusal's own.
		st.Refusal = refusal
		return st
	}
	if st.MovedFrom != "" || !rateLimitBookingEnabled(m) {
		return st // the next replacement would forget MovedFrom
	}
	next := openRateLimitEpisode(m, rateLimitState{Refusal: refusal, ScheduleTries: 1}, now)
	at, source, ok := usageLimitResetAt(m, st, now)
	if again, same := tr.RefusalID(m); !ok || !same || again != refusal {
		return st
	}
	if floor := now.Add(rateLimitResumeLead); at.Before(floor) {
		at = floor
	}
	booked, err := time.Parse(time.RFC3339, st.ResumeAt)
	if err == nil && at.Sub(booked).Abs() < rateLimitSameReset {
		st.Refusal = refusal
		return st
	}
	outcome := s.readOutcome(m.Name, st.ScheduleID)
	if !outcome.answered() {
		return st
	}
	next.ResumeAt, next.Source = at.Format(time.RFC3339), source
	log.Printf("rate-limit: %s was refused again with another reset: moving the auto-resume from %s (schedule=%s, %s) to %s",
		m.Name, booked.Local().Format("01/02 15:04"), st.ScheduleID, outcome, at.Local().Format("01/02 15:04"))
	return beginRateLimitRebook(m, st, next, time.Now())
}

// beginRateLimitRebook records the move of st's booking to next, and asks the CP for it. A move that
// cannot be recorded is not made: the row the CP would answer with could not be recorded either.
func beginRateLimitRebook(m session.Meta, st, next rateLimitState, now time.Time) rateLimitState {
	next.Rebook, next.BookingOp = nil, newBookingOp()
	st.Rebook = &next
	if err := RateLimitStates.Write(m.Name, st); err != nil {
		log.Printf("rate-limit: could not record the move of the auto-resume of %s: %v", m.Name, err)
		st.Rebook = nil
		return st
	}
	st, _ = askRateLimitRebook(m, st, now)
	return st
}

// finishRateLimitRebook finishes a move that an earlier sweep, or an earlier Agent, began without
// learning what became of it. settled=false means the CP may still hold a row for it whose id is not
// known: the episode must be kept as it is and the move finished first by the next sweep, whatever the
// session did in between.
//
// The row is looked up before anything is asked for again: it is found when its instant has passed as
// well, where the CP moves no due row, and would let it fire beside the older booking.
func (s *rateLimitSweep) finishRateLimitRebook(m session.Meta, st rateLimitState, now time.Time) (_ rateLimitState, settled bool) {
	next := *st.Rebook
	if next.BookingOp != "" {
		key := bookingOpKey(next.BookingOp)
		id, err := s.takeUpUnknownBooking(m.Name, next.BookingOp)
		switch {
		case err != nil && withinOutcomeHold(next, now):
			return st, false
		case err != nil:
			// As findUnknownBooking: the row goes once the CP answers, the older booking stays.
			if recordCancelUnlessPaused(m.Name, key) != nil {
				return st, false
			}
			return giveUpRateLimitRebook(m, st), true
		case id != "":
			next, err := adoptRateLimitBooking(m, st, next, id)
			if err != nil {
				log.Printf("rate-limit: could not move the auto-resume of %s to the booking found (schedule=%s): %v", m.Name, id, err)
				return st, false
			}
			log.Printf("rate-limit: moved the auto-resume of %s (schedule=%s) to the booking whose id was not known (schedule=%s)", m.Name, st.ScheduleID, id)
			return next, true
		}
	}
	if next.Source == rateLimitSourceResetEarly {
		return giveUpRateLimitRebook(m, st), true // rateLimitMoveEarly weighs it again, for an instant of now
	}
	if next.BookingOp != "" && rateLimitCancelRecorded(bookingOpKey(next.BookingOp)) {
		// A route switch or a move that was rolled back cancelled this request. Under the same op the
		// ledger would cancel the row of the next one as well.
		next.BookingOp = newBookingOp()
		st.Rebook = &next
		if err := RateLimitStates.Write(m.Name, st); err != nil {
			log.Printf("rate-limit: could not record the move of the auto-resume of %s: %v", m.Name, err)
			return st, false
		}
	}
	return askRateLimitRebook(m, st, now)
}

func giveUpRateLimitRebook(m session.Meta, st rateLimitState) rateLimitState {
	st.Rebook = nil
	_ = RateLimitStates.Write(m.Name, st)
	return st
}

// askRateLimitRebook asks the CP for the booking st.Rebook describes; settled as in
// finishRateLimitRebook. Asking again for the very same instant also gets the row of a CP that cannot
// look one up (it takes the request for a resend), where a reset read again after an Agent restart
// counts from a later base and would make a second one.
func askRateLimitRebook(m session.Meta, st rateLimitState, now time.Time) (_ rateLimitState, settled bool) {
	if at, err := time.Parse(time.RFC3339, st.Rebook.ResumeAt); err == nil && at.After(now) {
		next, err := replaceRateLimitBooking(m, st, *st.Rebook, at)
		if err == nil {
			log.Printf("rate-limit: moved the auto-resume of %s (schedule=%s) to %s (%s, schedule=%s)",
				m.Name, st.ScheduleID, at.Local().Format("01/02 15:04"), next.Source, next.ScheduleID)
			return next, true
		}
		log.Printf("rate-limit: could not move the auto-resume of %s: %v", m.Name, err)
		if !refusedByCP(err) {
			return st, false
		}
	}
	// The CP refused it, or its instant has passed: a row it left is due or has fired, at the reset the
	// session waits on, and the CP moves no due row.
	return giveUpRateLimitRebook(m, st), true
}

// refusedByCP: the CP answered that it did not book, as opposed to no answer or a failure after
// which a row may exist.
func refusedByCP(err error) bool {
	var cpErr *mcpx.CPScheduleError
	return errors.As(err, &cpErr) && cpErr.Status >= 400 && cpErr.Status < 500 &&
		cpErr.Status != http.StatusRequestTimeout && cpErr.Status != http.StatusTooManyRequests
}

// replaceRateLimitBooking books a resume at at, next's instant, records next with it as the session's
// episode, and then cancels st's booking. The new row comes first: a failure in between must leave a
// booking, never none. On an error st is still the episode.
func replaceRateLimitBooking(m session.Meta, st, next rateLimitState, at time.Time) (rateLimitState, error) {
	id, err := bookRateLimitSchedule(m, at, next.BookingOp)
	if err != nil {
		return st, err
	}
	return adoptRateLimitBooking(m, st, next, id)
}

// adoptRateLimitBooking is replaceRateLimitBooking from the point where next's row is known.
func adoptRateLimitBooking(m session.Meta, st, next rateLimitState, id string) (rateLimitState, error) {
	// The CP moves a booking that is only minutes away in place and answers with the same id: there
	// is no old row to cancel, and cancelling it would remove the only booking.
	inPlace := id == st.ScheduleID
	if !inPlace {
		next.MovedFrom = st.ScheduleID
	}
	next.ScheduleID, next.BookingOp = id, ""
	if err := RateLimitStates.Write(m.Name, next); err != nil {
		// The new id is not recorded anywhere, so it would be an orphan: drop it and keep the old one.
		if !inPlace {
			cancelUnlessPaused(m.Name, id)
		}
		return st, fmt.Errorf("could not record the new booking: %w", err)
	}
	return settleMovedFrom(m, next), nil
}

// settleMovedFrom cancels the booking a replacement (replaceRateLimitBooking) left behind and
// clears the marker once the cancellation is durably recorded (the cleanup sweep retries the CP
// call itself). A failure leaves MovedFrom set and the next sweep tries again.
func settleMovedFrom(m session.Meta, st rateLimitState) rateLimitState {
	if st.MovedFrom == "" {
		return st
	}
	cancel := cancelReplacedRateLimitSchedule
	if st.Source == rateLimitSourceResetEarly {
		// The row's own limit is over. Against a CP that cannot say whether it is paused it goes: kept,
		// it would wake the session a second time.
		cancel = cancelUnlessPaused
	}
	if err := cancel(m.Name, st.MovedFrom); err != nil {
		return st
	}
	st.MovedFrom = ""
	_ = RateLimitStates.Write(m.Name, st)
	return st
}

// rateLimitSourceResetEarly is the Source of a booking moved forward by rateLimitMoveEarly.
const rateLimitSourceResetEarly = "codex:reset-early"

// cancelMovedOnBooking cancels the booking when the session ran a successful turn after the episode
// opened and the booked instant is still ahead: the "limit has reset, continue" prompt would
// otherwise land on unrelated work (and wake the workspace for it). Being stopped, or idle at the
// limit, is not evidence: only a completed turn is (the kind's RanTurnSince). A stopped session of a
// kind whose RanTurnSince reads the pane is judged by CompletedAfterMark instead: stopped before the
// sweep saw its newer turn, it would otherwise be woken to continue work it already finished.
//
// A paused row is a person's, so it is left alone. movedOn is the decision about the session; settled
// says the row is cancelled, on record to be, or left to the person, so the caller lets go of the id.
func (s *rateLimitSweep) cancelMovedOnBooking(m session.Meta, st rateLimitState, now time.Time, alive bool) (movedOn, settled bool) {
	if st.Spend || st.ScheduleID == "" || futureInstant(st.ResumeAt, now) == "" {
		return false, false
	}
	tr, ok := usageLimitTraits(m)
	if !ok || tr.RanTurnSince == nil {
		return false, false
	}
	episode, err := time.Parse(time.RFC3339, st.At)
	if err != nil {
		return false, false
	}
	ran := tr.RanTurnSince(m, episode)
	if !ran && (alive || tr.CompletedAfterMark == nil || !completedTurnSince(m, st)) {
		return false, false
	}
	if !ran {
		// The weaker evidence asks the CP first: a row it does not account for is left to the clock.
		switch s.readOutcome(m.Name, st.ScheduleID) {
		case outcomePending, outcomeGone:
		case outcomePaused:
			// Settled by this answer: a delete now would take the row if the person resumes it meanwhile.
			leaveToPerson(st.ScheduleID)
			return true, true
		default:
			return true, false
		}
	}
	if err := cancelUnlessPaused(m.Name, st.ScheduleID); err != nil {
		return true, false // keep the episode so the next sweep tries again
	}
	log.Printf("rate-limit: %s ran a turn after its limit episode, so its auto-resume (schedule=%s) was given up", m.Name, st.ScheduleID)
	return true, true
}

// scheduleRateLimitResume registers the one-shot resume when it is wanted and not yet
// in place. It returns the updated state; the caller writes it.
func scheduleRateLimitResume(m session.Meta, st rateLimitState, now time.Time) rateLimitState {
	if st.ScheduleID != "" || bookingUnknown(st) || !rateLimitBookingEnabled(m) || st.ScheduleTries >= maxRateLimitScheduleTries || claudeOwnsLimitWait(m) {
		return st
	}
	at, source, ok := usageLimitResetAt(m, st, now)
	if !ok {
		// No instant can be determined (the banner is unreadable and the capture unusable).
		// Waking on a guess only hits the limit again, so nothing is booked - but the attempt
		// is still counted.
		st.ScheduleTries++
		log.Printf("rate-limit: could not read the reset instant for %s, so no auto-resume is booked", m.Name)
		return st
	}
	if floor := now.Add(rateLimitResumeLead); at.Before(floor) {
		at = floor // already past, or imminent - run as soon as the scheduler's tick allows
	}
	st.ScheduleTries++
	st.ResumeAt, st.Source = at.Format(time.RFC3339), source
	st, err := bookUnderOp(m, st, at)
	if err != nil {
		log.Printf("rate-limit: could not register the auto-resume for %s: %v", m.Name, err)
		if errors.Is(err, errBookingBeingCancelled) {
			st.ScheduleTries-- // the CP answered; the cleanup sweep clears the old row first
			// bookUnderOp wrote the attempt and its op, and a caller that compares sees no change.
			_ = RateLimitStates.Write(m.Name, st)
		}
		return st
	}
	log.Printf("rate-limit: booked the auto-resume for %s at %s (%s, schedule=%s)",
		m.Name, at.Local().Format("01/02 15:04"), source, st.ScheduleID)
	return st
}

// rateLimitWaiting reports whether this claude session is sitting at its usage limit
// *right now*, which state that is, and when the reserved resume is due ("" = nothing
// booked). It is the predicate the display side (wireSession / DriveState) uses to reinterpret
// idle.
//
// There are two states because the user's next move is the opposite in each: a window that
// waiting clears (agents.StateLimited) versus a spend/balance limit that it does not
// (agents.StateSpendLimit, docs/log/47 §4-10). The kind is taken from the transcript afresh
// rather than from the episode file's Spend, so the display follows transitions such as a
// raised limit that then hits a different (window) limit.
//
// Both sources are needed because either one alone lies:
//   - Episode file alone: true for the whole reserved interval, or for the TTL when
//     auto-resume is off. It would keep claiming "waiting for the limit to lift" even after
//     the user switched models and started working normally.
//   - Transcript alone (atUsageLimit): correct, but it would read the transcript
//     tail of every claude session on each pass of this list-polling path. Episodes are rare,
//     so the small state file prunes first and only then is the transcript read.
//
// The transcript side returns to false on its own once the tail becomes a new user/assistant
// record, so no separate path is needed to learn that the limit lifted - the same design as
// StateBlocked. codex managed says the same thing through its own turn error, which is
// likewise cleared by the next turn starting.
func rateLimitWaiting(m session.Meta, now time.Time) (state, resumeAt string, ok bool) {
	st, state := currentRateLimitEpisode(m, now, true)
	if state != agents.StateLimited {
		return state, "", state != ""
	}
	// A past instant is no longer useful even if the episode is within its cleanup grace.
	return state, futureInstant(st.ResumeAt, now), true
}

// limitOverIdle is the usage-limit state that replaces a live session's idle in the list
// (wireSession), and in the chat / mirror chip (DriveState) of a kind with a live state of its own
// (agy), so the two cannot disagree about one session.
func limitOverIdle(m session.Meta, now time.Time) (state, resumeAt string, ok bool) {
	if !rateLimitWatched(m) {
		return "", "", false
	}
	if state, resumeAt, ok = rateLimitWaiting(m, now); ok {
		forgetRefusedRun(m.Name)
		return state, resumeAt, true
	}
	// A queue run that stopped on a quota refusal must read limited before the sweep opened an
	// episode: an idle read is taken for a finished run and closes it (control-plane
	// memoSessionLimit). Same AtLimit the sweep asks, so the list and the sweep cannot disagree.
	if m.QueueDelivery == "" {
		return "", "", false
	}
	tr, _ := usageLimitTraits(m)
	if !tr.ListProbe || tr.AtLimit == nil {
		return "", "", false
	}
	kind, atLimit := tr.AtLimit(m)
	if !atLimit {
		return refusedRunWaits(m, status.LatestTurnEndExact(session.UUID(m.Dir, m.Name)), now)
	}
	forgetRefusedRun(m.Name)
	// The kind decides the state as rateLimitWaiting does: a spend limit is no wait.
	if kind == agents.LimitSpend {
		return agents.StateSpendLimit, "", true
	}
	return agents.StateLimited, "", true
}

// refusedRunGrace is how long a refused queue run must read as having nothing to wait for, without
// one read that says otherwise, before it is told as over. The queue closes a run on a single such
// row, so one failed read (the pane, the conversation, the episode) must never be enough, and the
// sweep needs a few rounds to open an episode and to book its resume. A variable for tests.
var refusedRunGrace = 5 * rateLimitWatchInterval

// refusedRuns holds, per session name, since when the refused run reads so. In memory: an Agent
// restart starts the count again, which only delays the close.
var refusedRuns = struct {
	sync.Mutex
	m map[string]refusedRun
}{m: map[string]refusedRun{}}

type refusedRun struct {
	end   string // the refused turn's end (TurnEndRead.At): another refusal is a count of its own
	since time.Time
}

func forgetRefusedRun(name string) {
	refusedRuns.Lock()
	delete(refusedRuns.m, name)
	refusedRuns.Unlock()
}

// refusedRunOver reports that nothing will wake the queue run whose turn, ended at end, a usage limit
// refused: refusedRunWaits has said so for refusedRunGrace. The queue then closes the run as failed
// (Session.LastTurnEndReason).
func refusedRunOver(m session.Meta, end string, now time.Time) bool {
	refusedRuns.Lock()
	r, ok := refusedRuns.m[m.Name]
	refusedRuns.Unlock()
	return ok && r.end == end && now.Sub(r.since) >= refusedRunGrace && refusalIsNewest(m)
}

// refusedRunWaits is the limit state of a queue run whose newest turn, ended with end, is recorded as
// refused by a usage limit while nothing else names the limit: the pane of a live session does not
// show it (a failed capture, a repaint, a dialog), or a stopped one has no episode that still waits.
// Read idle, the run would be closed. It waits while its resume is booked, and for refusedRunGrace
// without one; held on longer, it would keep its slot, and every other run of the kind, until it is
// overdue. The conversation decides, as for a stopped session, and not an episode whose resume did
// not land or was paused by a person past its reset (currentRateLimitEpisode).
func refusedRunWaits(m session.Meta, end status.TurnEndRead, now time.Time) (state, resumeAt string, ok bool) {
	if !queueTurnFailureCounts(m) || end.Reason != status.TurnEndReasonFailed || !end.Limit || !refusalIsNewest(m) {
		return "", "", false
	}
	if st, state := currentRateLimitEpisode(m, now, false); state != "" && st.ScheduleID != "" {
		forgetRefusedRun(m.Name)
		return state, futureInstant(st.ResumeAt, now), true
	}
	refusedRuns.Lock()
	defer refusedRuns.Unlock()
	r, counting := refusedRuns.m[m.Name]
	if !counting || r.end != end.At {
		r = refusedRun{end: end.At, since: now}
		refusedRuns.m[m.Name] = r
	}
	if now.Sub(r.since) >= refusedRunGrace {
		return "", "", false
	}
	return agents.StateLimited, "", true
}

// refusalIsNewest reports that the session's own record still ends in the refusal: nothing ran
// after it.
func refusalIsNewest(m session.Meta) bool {
	tr, _ := usageLimitTraits(m)
	if tr.StoppedAtLimit == nil {
		return false
	}
	_, refused := tr.StoppedAtLimit(m)
	return refused
}

// currentRateLimitEpisode is the session's open episode and the limit state it is in now, ""
// for none. alive picks the evidence: a stopped session has no pane (StoppedAtLimit).
func currentRateLimitEpisode(m session.Meta, now time.Time, alive bool) (rateLimitState, string) {
	st, has := RateLimitStates.Read(m.Name)
	if !has || (episodeStale(st, now) && !(st.ScheduleID != "" && st.Held == st.ScheduleID && withinOutcomeHold(st, now))) {
		// A booking past its instant that the CP said it still holds (rateLimitBookingVerdict)
		// is still what the session waits on, so the chip stays. The transcript check below is
		// what keeps this from outliving the limit itself.
		return rateLimitState{}, ""
	}
	probe := atUsageLimit
	if tr, _ := usageLimitTraits(m); !alive && tr.StoppedAtLimit != nil {
		if st.Unlanded != "" || (st.HeldPaused && st.Held == st.ScheduleID) {
			// The reset has passed and nothing is on its way: the resume did not land, or a person
			// paused it. The refusal stays the newest step for as long as the session is stopped, so
			// reading it would hold a queue run, and with it the member's other agy runs.
			return rateLimitState{}, ""
		}
		probe = tr.StoppedAtLimit
	}
	kind, atLimit := probe(m)
	if !atLimit {
		return rateLimitState{}, ""
	}
	if kind == agents.LimitSpend {
		return st, agents.StateSpendLimit
	}
	return st, agents.StateLimited
}

// pendingLimitResumeID is the saved booking for the episode, regardless of pane liveness.
// Recovery can still use it just after the reset, when the limit probe may already be clear.
func pendingLimitResumeID(m session.Meta, now time.Time) string {
	if m.Archived || isRetired(m) || m.Moving != "" || m.MovedTo != "" {
		return ""
	}
	st, ok := RateLimitStates.Read(m.Name)
	if !ok || st.ScheduleID == "" || st.Spend || st.Unlanded != "" || st.FiredDuringMove == st.ScheduleID ||
		episodeStale(st, now) || completedTurnSince(m, st) {
		return ""
	}
	return st.ScheduleID
}

// futureInstant passes an RFC3339 instant through only while it is still ahead of now.
func futureInstant(iso string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil || !t.After(now) {
		return ""
	}
	return iso
}

// triedRecently rate-limits the Enter presses inside one episode.
func triedRecently(st rateLimitState, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, st.LastTry)
	return err == nil && now.Sub(t) < rateLimitWatchInterval/2
}

// episodeStale reports whether an episode is finished: its resume time (plus the grace
// for the scheduler to fire) has passed, or it never got one and has aged out.
func episodeStale(st rateLimitState, now time.Time) bool {
	if st.At == "" {
		return true
	}
	if st.Spend || st.Unlanded != "" {
		return false // no instant ends it - retired only when the transcript changes (rateLimitFollowUp)
	}
	if st.ResumeAt != "" {
		t, err := time.Parse(time.RFC3339, st.ResumeAt)
		return err != nil || now.After(t.Add(rateLimitCleanupGrace))
	}
	t, err := time.Parse(time.RFC3339, st.At)
	return err != nil || now.After(t.Add(rateLimitEpisodeTTL))
}

// episodeSpent reports whether this episode's booking has already fired and settled. Only
// rateLimitRecover asks, which means the session is at its usage limit AT THIS MOMENT — so the
// resume that was sent at ResumeAt did not get the session moving, and what is in front of us
// is a new limit that needs its own instant (docs/log/47 §4-13).
//
// Before this existed the episode stayed current for rateLimitCleanupGrace (30 minutes) and
// scheduleRateLimitResume declines outright while a ScheduleID is held, so the limit that
// followed a failed resume was silently swallowed: no second booking, and the row kept showing
// the instant that had already gone by (measured 2026-09-14 on scpigmc).
//
// Deliberately NOT folded into episodeStale: that one also answers "may this file be dropped
// and its schedule deleted" on the follow-up path, where the session is idle and a booking that
// has just fired is exactly what must be left alone until the grace is over.
//
// Both are now only the point at which the CP is asked: rateLimitBookingVerdict has the last word
// (docs/log/47 §4-16), with a clock-based fallback for an older CP's response.
func episodeSpent(st rateLimitState, now time.Time) bool {
	if st.At == "" || st.Spend || st.ResumeAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, st.ResumeAt)
	return err == nil && now.After(t.Add(rateLimitRebookSettle))
}

// createRateLimitSchedule books the resume with the CP scheduler (docs/log/38) through the one
// route whose rows the CP builds itself and does not hold for approval (#5212): the CP makes it a
// once-schedule, injected into this session by name (pinned reuse; never recreated if the session
// is gone; skipped if a person is driving it at that instant; waking a stopped workspace, which is
// the whole reason this is a CP schedule and not an in-process timer), with the fixed resume
// prompt and no operator report. The body names only the pieces the CP cannot know.
func createRateLimitSchedule(m session.Meta, at time.Time, op string) (string, error) {
	body, err := rateLimitScheduleBody(m, at, op)
	if err != nil {
		return "", err
	}
	out, err := scheduleDo(http.MethodPost, "/internal/schedules/limit-resume", body)
	var cpErr *mcpx.CPScheduleError
	if errors.As(err, &cpErr) && (cpErr.Status == http.StatusNotFound || cpErr.Status == http.StatusMethodNotAllowed) {
		// A CP from before the route existed (or one rolled back to it): the answer says the route is
		// absent, so nothing was created. Book the old way, which that CP holds for approval as it
		// always did, rather than losing the booking. Any other failure may have been accepted and is
		// left to the caller's retry, so it cannot create a second row here.
		legacy, lerr := legacyRateLimitScheduleBody(m, at)
		if lerr != nil {
			return "", lerr
		}
		out, err = scheduleDo(http.MethodPost, "/internal/schedules", legacy)
	}
	if err != nil {
		return "", err
	}
	var wire struct {
		ID      string `json:"id"`
		Warning string `json:"warning"`
	}
	if json.Unmarshal([]byte(out), &wire) != nil || wire.ID == "" {
		return "", fmt.Errorf("could not read the schedule id: %s", out)
	}
	if wire.Warning != "" {
		log.Printf("rate-limit: %s", wire.Warning)
	}
	return wire.ID, nil
}

// scheduleDo is the CP call, replaceable in tests.
var scheduleDo = mcpx.CPScheduleDo

// legacyRateLimitScheduleBody is the generic booking an Agent sent before the dedicated route: every
// policy field spelled out, with the wording as that Agent sent it (no notice line, so an older
// Agent still recognises the delivery). A CP that has the route never sees it; one that lacks it holds it.
func legacyRateLimitScheduleBody(m session.Meta, at time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"spec_kind":             "once",
		"spec":                  at.UTC().Format(time.RFC3339),
		"spec_label":            rateLimitScheduleLabel(m.Name),
		"tz":                    scheduleTZName(),
		"session_mode":          "reuse",
		"reuse_target":          m.Name,
		"missing_target_policy": "fail",
		"overlap_policy":        "skip",
		"wake_policy":           "wake",
		"agent_kind":            NormalizeKind(m.Kind),
		"prompt":                rateLimitResumeBodyFor(uiprefs.Locale()),
		"report":                false,
	})
}

// rateLimitScheduleBody is the request itself, kept apart from the call so a test can read
// what would be sent without a CP. agent_kind follows the session rather than being a constant:
// it is the kind the CP would create a session with, and although the CP never recreates a missing
// target here, a schedule row that names the wrong agent is a lie in the Console's scheduled list.
// locale picks which of the CP's two fixed prompts is booked; the prompt text itself is not sent.
// op is what the row is found by when the answer is lost, "" for a request that could not record one.
func rateLimitScheduleBody(m session.Meta, at time.Time, op string) ([]byte, error) {
	body := map[string]any{
		"session":    m.Name,
		"resume_at":  at.UTC().Format(time.RFC3339),
		"agent_kind": NormalizeKind(m.Kind),
		"locale":     uiprefs.Locale(),
		"tz":         scheduleTZName(),
	}
	if op != "" {
		body["op"] = op
	}
	return json.Marshal(body)
}

// scheduleTZName is the zone the CP renders this schedule's instant in. Display only - a
// once-schedule fires at an absolute instant (RFC3339 in UTC) - but a name like "Local" would
// resolve to something else on the CP side, so a zone is sent only when it can be named in
// IANA form.
func scheduleTZName() string {
	if tz := os.Getenv("TZ"); strings.Contains(tz, "/") {
		return tz
	}
	if n := time.Local.String(); strings.Contains(n, "/") {
		return n
	}
	return ""
}

// deleteRateLimitSchedule removes a once-schedule. nil means the CP confirmed it is gone: it
// deleted it, or answered 404 because it no longer has it. Any other answer, or none, may have
// left it in place, and the caller keeps the id (cancelRateLimitSchedule).
func deleteRateLimitSchedule(id string) error {
	_, err := mcpx.CPScheduleDo(http.MethodDelete, "/internal/schedules/"+url.PathEscape(id), nil)
	var cpErr *mcpx.CPScheduleError
	if errors.As(err, &cpErr) && cpErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// errNoConditionalDelete: the CP is from before the conditional delete asked for, so nothing was deleted.
var errNoConditionalDelete = errors.New("the Control Plane has no conditional delete")

// deleteRateLimitScheduleUnlessPaused is deleteRateLimitSchedule that a CP refuses for a row a person
// holds paused, and for one that is not the usage-limit resume of session name any more
// (deleteSessionResume). A CP from before the second condition ignores session and checks the first
// alone.
func deleteRateLimitScheduleUnlessPaused(name, id string) (cancelEnd, error) {
	return deleteScheduleIf(id, "unless-paused?session="+url.QueryEscape(name),
		map[string]cancelEnd{"schedule_paused": cancelPaused, "not_limit_resume": cancelEdited})
}

// deleteSessionResume is deleteRateLimitSchedule that a CP refuses for a row that is not the
// usage-limit resume of session name any more: a person can edit it into another schedule, which
// keeps its id.
func deleteSessionResume(name, id string) (edited bool, err error) {
	end, err := deleteScheduleIf(id, "limit-resume?session="+url.QueryEscape(name),
		map[string]cancelEnd{"not_limit_resume": cancelEdited})
	return end == cancelEdited, err
}

// deleteScheduleIf deletes the row id under the condition of the CP's route cond. refusals names what
// each refusal of that route says of the row, which then stays. The CP decides in the delete itself, so a change right before it is not lost. Only a
// JSON answer counts: a CP without the route answers a bare 404 or 405, or its Console page.
func deleteScheduleIf(id, cond string, refusals map[string]cancelEnd) (cancelEnd, error) {
	body, err := scheduleDo(http.MethodDelete, "/internal/schedules/"+url.PathEscape(id)+"/"+cond, nil)
	var cpErr *mcpx.CPScheduleError
	if err != nil && !errors.As(err, &cpErr) {
		return cancelTried, err
	}
	if cpErr == nil {
		var ok struct {
			Deleted bool `json:"deleted"`
		}
		switch {
		case !json.Valid([]byte(body)):
			return cancelTried, errNoConditionalDelete
		case json.Unmarshal([]byte(body), &ok) != nil || !ok.Deleted:
			return cancelTried, errors.New("the Control Plane did not confirm the delete")
		}
		return cancelTried, nil
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(cpErr.Body), &e)
	refused, known := refusals[e.Error.Code]
	switch {
	case cpErr.Status == http.StatusNotFound && e.Error.Code == "not_found":
		return cancelTried, nil
	case cpErr.Status == http.StatusConflict && known:
		return refused, nil
	case cpErr.Status == http.StatusNotFound || cpErr.Status == http.StatusMethodNotAllowed:
		return cancelTried, errNoConditionalDelete
	}
	return cancelTried, err
}

// rateLimitResumeNotice marks the nudge as an automatic input in the session transcript.
const rateLimitResumeNotice = "[agent-fleet:notice kind=limit-resume reply=none] "

// rateLimitResumeBodyFor is the wording a pre-notice Agent recognises. The "no answer yet"
// clause keeps a request refused before it started from being dropped as unrelated work.
func rateLimitResumeBodyFor(locale string) string {
	if locale == "en" {
		return "The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
			"If the limit refused the latest request before you started it and you have done none of it yet, " +
			"carry it out from the beginning; if you had done part of it, continue from there instead. " +
			"This is an automatic resume — there is no new instruction. " +
			"Otherwise, if you cannot tell where it stopped, say so instead of starting something new."
	}
	return "利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
		"直前の依頼が着手前に上限で断られ、まだ何も実行していない場合は、その依頼を最初から実行してください" +
		"（途中まで実行していた場合は、その続きから再開してください）。" +
		"これは自動再開なので新しい指示はありません。" +
		"それ以外でどこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。"
}

// rateLimitResumeBodies includes the older wording because a booking can span an upgrade.
var rateLimitResumeBodies = []string{
	rateLimitResumeBodyFor("en"),
	rateLimitResumeBodyFor("ja"),
	"The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
		"This is an automatic resume — there is no new instruction. " +
		"If you cannot tell where it stopped, say so instead of starting something new.",
	"利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
		"これは自動再開なので新しい指示はありません。" +
		"どこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。",
}

func isRateLimitResumePrompt(prompt string) bool {
	return slices.Contains(rateLimitResumeBodies, strings.TrimPrefix(strings.TrimSpace(prompt), rateLimitResumeNotice))
}

func rateLimitScheduleLabel(name string) string {
	if uiprefs.Locale() == "en" {
		return "auto-resume after usage limit (" + name + ")"
	}
	return "利用上限リセット後の自動再開（" + name + "）"
}
