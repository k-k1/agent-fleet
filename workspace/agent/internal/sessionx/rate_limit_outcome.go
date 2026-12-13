package sessionx

// What became of a booked usage-limit resume, as the Control Plane recorded it (#5693, docs/log/47
// §4-16). The sweep used to infer "the booking has fired" from the clock alone (episodeSpent,
// episodeStale), which goes wrong both ways: a row whose instant has passed may still be waiting for
// a scheduler tick (a CP that was down or starting) and must not be deleted, and a resume that fired
// but never reached the session (it was stopped or moving, or the injection was refused) left the
// session at the same stop, so the next sweep booked again every few minutes for as long as nothing
// changed. The CP's answer (GET /internal/schedules/{id}/outcome, ADR 0021 note of 2026-12-03)
// settles the first; the Agent's own records of a turn start and of a delivered input settle
// whether the second landed.

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// bookingOutcome is the CP's answer for one once-schedule. A complete but unrecognized answer
// keeps the clock-based behaviour for older CPs. An unread answer leaves the booking alone.
type bookingOutcome string

const (
	outcomeUnknown bookingOutcome = ""
	outcomeUnread  bookingOutcome = "unread"
	outcomeGone    bookingOutcome = "gone" // a JSON 404 not_found: the row is not there (deleted, or never the caller's)
	outcomePending bookingOutcome = "pending"
	outcomePaused  bookingOutcome = "paused"
	outcomeFired   bookingOutcome = "fired"
	outcomeSkipped bookingOutcome = "skipped"
	outcomeFailed  bookingOutcome = "failed"
)

// rateLimitOutcomeHold bounds how long past its instant a booking the CP still calls pending (or a
// person holds paused) keeps its episode. Without a bound a CP whose scheduler is off, or that never
// ticks, would hold the episode for ever and swallow every later limit of the session. Two hours
// covers a CP restart and the scheduler's retry window many times over; past it the clock decides,
// as it did before the CP could be asked.
const rateLimitOutcomeHold = 2 * time.Hour

// rateLimitOutcomeBudget bounds all outcome reads in a sweep. Time spent probing sessions or
// updating bookings does not consume it.
const rateLimitOutcomeBudget = 5 * time.Second

// rateLimitUnlandedTTL bounds how long an unlanded episode keeps its stop from being booked again.
// It is the backstop for a move off the stop that no record saw: past it the stop books again, and
// if that resume does not land either the episode is retired again, so a stop nothing moves is
// booked every rateLimitUnlandedTTL instead of every few minutes as on main.
const rateLimitUnlandedTTL = rateLimitEpisodeTTL

// deliveredInputsMaxAge prunes deliveredInputs: no episode compares against an input older than its
// own opening, and none stays open this long without being retired or booked again.
const deliveredInputsMaxAge = 8 * 24 * time.Hour

// The CP read is replaceable in tests.
var (
	outcomeGet           = mcpx.CPScheduleGet
	readRateLimitOutcome = fetchRateLimitOutcome
)

// fetchRateLimitOutcome asks the CP how the once-schedule id ended. Only a 200 with this row's
// answer, or a JSON 404 whose code is not_found, is an answer: a CP without the route answers a
// bare 404 (or its Console page), and taking that for "gone" would retire every booking against an
// older CP.
func fetchRateLimitOutcome(id string, timeout time.Duration) bookingOutcome {
	code, body, err := outcomeGet("/internal/schedules/"+url.PathEscape(id)+"/outcome", timeout)
	if err != nil {
		return outcomeUnread
	}
	switch code {
	case http.StatusOK:
		var wire struct {
			ScheduleID string `json:"schedule_id"`
			Outcome    string `json:"outcome"`
		}
		if json.Unmarshal([]byte(body), &wire) != nil || wire.ScheduleID != id {
			return outcomeUnknown
		}
		switch o := bookingOutcome(wire.Outcome); o {
		case outcomePending, outcomePaused, outcomeFired, outcomeSkipped, outcomeFailed:
			return o
		}
	case http.StatusNotFound:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(body), &e) == nil && e.Error.Code == "not_found" {
			return outcomeGone
		}
	}
	return outcomeUnknown
}

func (s *rateLimitSweep) readOutcome(name, id string) bookingOutcome {
	if s.outcomeTimeLeft <= 0 {
		if s.firstSkippedSession == "" {
			s.firstSkippedSession = name
		}
		return outcomeUnread
	}
	start := time.Now()
	o := readRateLimitOutcome(id, s.outcomeTimeLeft)
	s.outcomeTimeLeft -= time.Since(start)
	return o
}

// bookingVerdict is what the sweep does with an episode once the clock says its booking should be
// over (episodeSpent on the recover path, episodeStale on the follow-up path).
type bookingVerdict int

const (
	// bookingOver: the clock's answer stands — delete the row and treat the episode as over. An
	// older CP, a resume that landed (the limit now is a new stop), a pending row past
	// rateLimitOutcomeHold, and a pending row the caller cannot hold all end here.
	bookingOver bookingVerdict = iota
	// bookingHeld: the row may still fire, or a person holds it: keep the episode and the row.
	bookingHeld
	// bookingReleased: a person holds the row paused and the episode lets go of it without deleting
	// it: it is theirs.
	bookingReleased
	// bookingNotLanded: the row ended (or is gone) and nothing moved the session since the episode
	// opened, so it is at the same stop: retire the episode as "resume did not land" and do not book
	// that stop again (retireUnlandedEpisode).
	bookingNotLanded
	// bookingDeferred preserves the episode without claiming the CP held the row.
	bookingDeferred
)

// rateLimitBookingVerdict asks the CP about the episode's booking. Called only when the clock
// already says the booking should be over, so an older CP costs nothing new and a working one is
// asked at most once a sweep while a row is held.
//
// canHold says whether the session is still waiting on the booking: it is at its window limit
// (the recover path), or stopped with nothing moving it since the stop, when the resume is what
// would wake it (the follow-up path). A live session that is no longer at its limit has moved on
// (or holds a spend limit, which books nothing), and a pending row the scheduler reaches later
// would type "the limit has reset, continue" into unrelated work: it goes as main's clock let it
// go, and a person's paused row is released without being deleted.
//
// The CP's fired is not proof that the resume started a turn: it records that the Agent accepted
// the prompt, which for a Managed session may mean it was queued and later dropped. Whether the
// session moved off its stop is read from the Agent's own records instead (movedOffStop), for
// every terminal answer alike. The outcome comes back too: a held paused row is a person's, which
// the caller must not cancel for its own reasons either.
func (s *rateLimitSweep) rateLimitBookingVerdict(m session.Meta, st rateLimitState, now time.Time, canHold bool) (bookingVerdict, bookingOutcome) {
	if st.ScheduleID == "" {
		return bookingOver, outcomeUnknown
	}
	o := s.readOutcome(m.Name, st.ScheduleID)
	held := canHold && withinOutcomeHold(st, now)
	switch o {
	case outcomeUnread:
		return bookingDeferred, o
	case outcomePending:
		if held {
			return bookingHeld, o
		}
		if canHold {
			log.Printf("rate-limit: the auto-resume of %s (schedule=%s) is still pending %s after its time; booking it again",
				m.Name, st.ScheduleID, rateLimitOutcomeHold)
		}
		return bookingOver, o
	case outcomePaused:
		if held {
			return bookingHeld, o
		}
		return bookingReleased, o
	case outcomeFired, outcomeSkipped, outcomeFailed, outcomeGone:
		if movedOffStop(m, st) {
			return bookingOver, o
		}
		return bookingNotLanded, o
	}
	return bookingOver, o
}

// withinOutcomeHold reports whether a held booking is still inside rateLimitOutcomeHold of its
// instant. An unreadable instant is outside it, so the clock decides.
func withinOutcomeHold(st rateLimitState, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, st.ResumeAt)
	return err == nil && now.Before(t.Add(rateLimitOutcomeHold))
}

// markHeld records that the CP answered pending or paused for the episode's current booking, which
// is what lets the chip outlive the clock (currentRateLimitEpisode): the clock alone, against a CP
// that cannot answer, must not keep it.
func markHeld(st rateLimitState) rateLimitState {
	st.Held = st.ScheduleID
	return st
}

// episodeOpened is the instant a later turn start or input is compared with: OpenedAt to the
// nanosecond, or At (cut to the second) plus a second for an episode written before OpenedAt was.
func episodeOpened(st rateLimitState) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, st.OpenedAt); err == nil {
		return t, true
	}
	t, err := time.Parse(time.RFC3339, st.At)
	if err != nil {
		return time.Time{}, false
	}
	return t.Add(time.Second), true
}

// movedOffStop reports whether something moved the session off the stop its episode was opened
// for: a turn started after the episode opened (status.LastTurnStart, written for every driver), a
// Managed driver started a turn for an input (noteDeliveredInput), or the kind's own record grew a
// turn (Claude's main transcript or Agy's user step, for a prompt typed straight into the pane).
// Any of these records makes the limit seen now a new stop: a resume that landed and was refused
// again, or any other input. Reading several sources lets a new stop survive a missed hook or a
// missing driver event. rateLimitUnlandedTTL covers a turn that leaves no record.
//
// A turn started between the episode opening and its booking firing (a person typed, the limit
// refused it) also counts, which costs at most one extra booking: the new episode opens after it.
func movedOffStop(m session.Meta, st rateLimitState) bool {
	opened, ok := episodeOpened(st)
	if !ok {
		return false
	}
	if agentSawTurnStartSince(m, opened) {
		return true
	}
	// Agy's DB can be written by a checkpoint or the previous executor's tail. Compare
	// user steps with the saved index, which is also available after the Agent restarts.
	if t := liveStateTraits(m.Kind); st.OpenedMark != "" && t.InputSeen != nil {
		if seen, known := t.InputSeen(m, st.OpenedMark); seen && known {
			return true
		}
	}
	tr, ok := usageLimitTraits(m)
	return ok && tr.RecordedSince != nil && tr.RecordedSince(m, opened)
}

// agentSawTurnSince reads the evidence used to give up a booking that can still deliver. A
// transcript entry or a user step alone is insufficient: the session can still need the resume.
func agentSawTurnSince(m session.Meta, st rateLimitState) bool {
	opened, ok := episodeOpened(st)
	return ok && (agentSawTurnStartSince(m, opened) || polledTurnEndedSince(m, st))
}

func agentSawTurnStartSince(m session.Meta, opened time.Time) bool {
	if start, err := time.Parse(time.RFC3339Nano, status.LastTurnStart(session.UUID(m.Dir, m.Name))); err == nil && !start.Before(opened) {
		return true
	}
	if v, ok := deliveredInputs.Load(m.Name); ok && !v.(time.Time).Before(opened) {
		return true
	}
	return false
}

// polledTurnEndedSince: a polled kind (agy) has a run that answered an input given after the
// episode opened and ended without a failure. Its start hook may be lost, so no turn start was
// recorded; a checkpoint adds no user step, so it does not count.
func polledTurnEndedSince(m session.Meta, st rateLimitState) bool {
	t := liveStateTraits(m.Kind)
	if st.OpenedMark == "" || t.EndedAfter == nil {
		return false
	}
	if after, known := t.EndedAfter(m, st.OpenedMark); !after || !known {
		return false
	}
	return t.TurnFailure == nil || t.TurnFailure(m, st.OpenedMark) == ""
}

// deliveredInputs holds, by session, when the Agent last confirmed delivering an input to it. In
// memory: it is the second of movedOffStop's two records, and an Agent restart only falls back to
// the first.
var deliveredInputs sync.Map

// noteDeliveredInput records an input a Managed driver started a turn for (its Send accepted, not
// queued behind a running turn, where it may be dropped before it starts), only for a session with
// an open episode, which is all movedOffStop reads it for. A driver may report a turn's end without
// its start, so the turn-start record alone can miss the input. A TUI session is not recorded here:
// its hooks write the turn start, and its transcript answers RecordedSince.
func noteDeliveredInput(name string, now time.Time) {
	if _, ok := RateLimitStates.Read(name); ok {
		deliveredInputs.Store(name, now)
	}
}

// pruneDeliveredInputs drops records older than deliveredInputsMaxAge, so the map does not grow with
// every session the Agent ever delivered to.
func pruneDeliveredInputs(now time.Time) {
	deliveredInputs.Range(func(k, v any) bool {
		if now.Sub(v.(time.Time)) > deliveredInputsMaxAge {
			deliveredInputs.CompareAndDelete(k, v)
		}
		return true
	})
}

// unlandedExpired reports whether an unlanded episode has kept its stop for rateLimitUnlandedTTL.
func unlandedExpired(st rateLimitState, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, st.Unlanded)
	return err != nil || now.After(t.Add(rateLimitUnlandedTTL))
}

// retireUnlandedEpisode keeps an episode whose booking ended without moving the session off its
// stop: the spent row is deleted, the episode stays marked Unlanded with no booking, and the sweep
// books nothing more for it until something moves the session (a new stop), the session is no
// longer at its limit, or rateLimitUnlandedTTL passes. A failed cancellation leaves the episode as
// it was, and the next sweep tries again.
func retireUnlandedEpisode(m session.Meta, st rateLimitState, now time.Time) {
	if err := cancelRateLimitSchedule(m.Name, st.ScheduleID); err != nil {
		return
	}
	log.Printf("rate-limit: the auto-resume of %s (schedule=%s) ended without moving it off its stop; not booking the same stop again",
		m.Name, st.ScheduleID)
	st.ScheduleID, st.FiredDuringMove, st.Held = "", "", ""
	st.Unlanded = now.Format(time.RFC3339)
	_ = RateLimitStates.Write(m.Name, st)
}
