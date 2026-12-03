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

// bookingOutcome is the CP's answer for one once-schedule. outcomeUnknown is everything that is not
// an answer from a CP with the route: a CP from before it (a bare 404, its Console page), any other
// status, an error, no answer at all. It keeps the clock-based behaviour, so an older CP sees no
// change.
type bookingOutcome string

const (
	outcomeUnknown bookingOutcome = ""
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

// rateLimitOutcomeTimeout bounds the CP read. The sweep is serial across sessions and holds each
// session's episode lock while it asks, so a CP that accepts the connection and never answers must
// not cost the 20 s of a booking call for every held episode on every sweep.
const rateLimitOutcomeTimeout = 5 * time.Second

// rateLimitUnlandedTTL bounds how long an unlanded episode keeps its stop from being booked again.
// It is the backstop for a turn start that neither record saw (a hook or a driver notification
// lost): past it the stop books once more, which is what main did every few minutes.
const rateLimitUnlandedTTL = rateLimitEpisodeTTL

// The CP read and the turn check, replaceable in tests.
var (
	outcomeGet           = mcpx.CPScheduleGet
	readRateLimitOutcome = fetchRateLimitOutcome
)

// fetchRateLimitOutcome asks the CP how the once-schedule id ended. Only a 200 with this row's
// answer, or a JSON 404 whose code is not_found, is an answer: a CP without the route answers a
// bare 404 (or its Console page), and taking that for "gone" would retire every booking against an
// older CP.
func fetchRateLimitOutcome(id string) bookingOutcome {
	code, body, err := outcomeGet("/internal/schedules/"+url.PathEscape(id)+"/outcome", rateLimitOutcomeTimeout)
	if err != nil {
		return outcomeUnknown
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

// bookingVerdict is what the sweep does with an episode once the clock says its booking should be
// over (episodeSpent on the recover path, episodeStale on the follow-up path).
type bookingVerdict int

const (
	// bookingOver: the clock's answer stands — delete the row and treat the episode as over. An
	// older CP, a resume that landed (the limit now is a new stop), a pending row past
	// rateLimitOutcomeHold, and a pending row the session has moved on from all end here.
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
)

// rateLimitBookingVerdict asks the CP about the episode's booking. Called only when the clock
// already says the booking should be over, so an older CP costs nothing new and a working one is
// asked at most once a sweep while a row is held. The outcome is returned too: a caller that cannot
// hold (a spend limit opens an episode without a booking) still has to know a paused row is a
// person's.
//
// The CP's fired is not proof that the resume started a turn: it records that the Agent accepted
// the prompt, which for a Managed session may mean it was queued and later dropped. Whether the
// session moved off its stop is read from the Agent's own records instead (movedOffStop), for
// every terminal answer alike.
func rateLimitBookingVerdict(m session.Meta, st rateLimitState, now time.Time) (bookingVerdict, bookingOutcome) {
	if st.ScheduleID == "" {
		return bookingOver, outcomeUnknown
	}
	o := readRateLimitOutcome(st.ScheduleID)
	held := withinOutcomeHold(st, now)
	switch o {
	case outcomePending:
		// A row the scheduler has not reached yet would type "the limit has reset, continue" into
		// whatever the session is doing once it does: a completed turn since the stop means the
		// session has moved on, and the row goes as it did on main. rateLimitMovedOn makes the
		// same call only while the instant is still ahead.
		if ranTurnSince(m, st) {
			log.Printf("rate-limit: %s ran a turn after its limit episode, so the pending auto-resume (schedule=%s) is cancelled",
				m.Name, st.ScheduleID)
			return bookingOver, o
		}
		if held {
			return bookingHeld, o
		}
		log.Printf("rate-limit: the auto-resume of %s (schedule=%s) is still pending %s after its time; booking it again",
			m.Name, st.ScheduleID, rateLimitOutcomeHold)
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

// ranTurnSince is the kind's evidence of a completed turn after the episode opened (RanTurnSince).
func ranTurnSince(m session.Meta, st rateLimitState) bool {
	tr, ok := usageLimitTraits(m)
	if !ok || tr.RanTurnSince == nil {
		return false
	}
	episode, err := time.Parse(time.RFC3339, st.At)
	return err == nil && tr.RanTurnSince(m, episode)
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
// for: a turn started after the episode opened (status.LastTurnStart, written for every driver), or
// an input was delivered to it through the Agent (noteDeliveredInput). Either makes the limit seen
// now a new stop: a resume that landed and was refused again, or any other input. Two records, so
// one lost start (a missed hook, a driver that reported the end without the start) does not hide a
// new stop; one both miss (a prompt typed straight into a claude pane whose hook was lost) is caught
// by rateLimitUnlandedTTL.
//
// A turn started between the episode opening and its booking firing (a person typed, the limit
// refused it) also counts, which costs at most one extra booking: the new episode opens after it.
func movedOffStop(m session.Meta, st rateLimitState) bool {
	opened, ok := episodeOpened(st)
	if !ok {
		return false
	}
	if start, err := time.Parse(time.RFC3339Nano, status.LastTurnStart(session.UUID(m.Dir, m.Name))); err == nil && !start.Before(opened) {
		return true
	}
	if v, ok := deliveredInputs.Load(m.Name); ok && !v.(time.Time).Before(opened) {
		return true
	}
	return false
}

// deliveredInputs holds, by session, when the Agent last confirmed delivering an input to it. In
// memory: it is the second of movedOffStop's two records, and an Agent restart only falls back to
// the first.
var deliveredInputs sync.Map

// noteDeliveredInput records a confirmed delivery (the same points that tell a resume was
// delivered: the TUI's delivery confirmation, the managed driver's accepted Send).
func noteDeliveredInput(name string, now time.Time) {
	deliveredInputs.Store(name, now)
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
