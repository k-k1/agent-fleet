package sessionx

// What became of a booked usage-limit resume, as the Control Plane recorded it (#5693, docs/log/47
// §4-16). The sweep used to infer "the booking has fired" from the clock alone (episodeSpent,
// episodeStale), which goes wrong both ways: a row whose instant has passed may still be waiting for
// a scheduler tick (a CP that was down or starting) and must not be deleted, and a resume that fired
// but never reached the session (it was stopped or moving, or the injection was refused) left the
// session at the same stop, so the next sweep booked again every few minutes for as long as nothing
// changed. The CP's answer (GET /internal/schedules/{id}/outcome, ADR 0021 note of 2026-12-03)
// settles the first; the Agent's own record of a turn start settles whether the second landed.

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// bookingOutcome is the CP's answer for one once-schedule. outcomeUnknown is everything that is not
// an answer from a CP with the route: a CP from before it (a bare 404, its Console page), an error,
// no answer at all. It keeps the clock-based behaviour, so an older CP sees no change.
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

// readRateLimitOutcome is the CP call, replaceable in tests.
var readRateLimitOutcome = fetchRateLimitOutcome

// fetchRateLimitOutcome asks the CP how the once-schedule id ended. Only a JSON 404 whose code is
// not_found means gone: a CP without the route answers a bare 404 (or its Console page), and taking
// that for "gone" would retire every booking against an older CP.
func fetchRateLimitOutcome(id string) bookingOutcome {
	out, err := scheduleDo(http.MethodGet, "/internal/schedules/"+url.PathEscape(id)+"/outcome", nil)
	if err != nil {
		var cpErr *mcpx.CPScheduleError
		if errors.As(err, &cpErr) && cpErr.Status == http.StatusNotFound {
			var e struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(cpErr.Body), &e) == nil && e.Error.Code == "not_found" {
				return outcomeGone
			}
		}
		return outcomeUnknown
	}
	var wire struct {
		ScheduleID string `json:"schedule_id"`
		Outcome    string `json:"outcome"`
	}
	if json.Unmarshal([]byte(out), &wire) != nil || wire.ScheduleID != id {
		return outcomeUnknown
	}
	switch o := bookingOutcome(wire.Outcome); o {
	case outcomePending, outcomePaused, outcomeFired, outcomeSkipped, outcomeFailed:
		return o
	}
	return outcomeUnknown
}

// bookingVerdict is what the sweep does with an episode once the clock says its booking should be
// over (episodeSpent on the recover path, episodeStale on the follow-up path).
type bookingVerdict int

const (
	// bookingOver: the clock's answer stands — delete the row and treat the episode as over. An
	// older CP, a resume that landed (the limit now is a new stop), and a pending row past
	// rateLimitOutcomeHold all end here.
	bookingOver bookingVerdict = iota
	// bookingHeld: the row may still fire, or a person holds it: keep the episode and the row.
	bookingHeld
	// bookingReleased: a person has held the row paused past rateLimitOutcomeHold. The episode is
	// forgotten but the row is not deleted: it is theirs now.
	bookingReleased
	// bookingNotLanded: the row ended (or is gone) and no turn started since the episode opened, so
	// the session is at the same stop: retire the episode as "resume did not land" and do not book
	// that stop again (retireUnlandedEpisode).
	bookingNotLanded
)

// rateLimitBookingVerdict asks the CP about the episode's booking. Called only when the clock
// already says the booking should be over, so an older CP costs nothing new and a working one is
// asked at most once a sweep while a row is held.
//
// The CP's fired is not proof that the resume started a turn: it records that the Agent accepted
// the prompt, which for a Managed session may mean it was queued and later dropped. Whether the
// session moved off its stop is read from the Agent's own record of a turn start instead
// (turnStartedSince), for every terminal answer alike.
func rateLimitBookingVerdict(m session.Meta, st rateLimitState, now time.Time) bookingVerdict {
	if st.ScheduleID == "" {
		return bookingOver
	}
	o := readRateLimitOutcome(st.ScheduleID)
	held := withinOutcomeHold(st, now)
	switch o {
	case outcomePending:
		if held {
			return bookingHeld
		}
		log.Printf("rate-limit: the auto-resume of %s (schedule=%s) is still pending %s after its time; booking it again",
			m.Name, st.ScheduleID, rateLimitOutcomeHold)
		return bookingOver
	case outcomePaused:
		if held {
			return bookingHeld
		}
		return bookingReleased
	case outcomeFired, outcomeSkipped, outcomeFailed, outcomeGone:
		if turnStartedSince(m, st) {
			return bookingOver
		}
		return bookingNotLanded
	}
	return bookingOver
}

// withinOutcomeHold reports whether a held booking is still inside rateLimitOutcomeHold of its
// instant. An unreadable instant is outside it, so the clock decides.
func withinOutcomeHold(st rateLimitState, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, st.ResumeAt)
	return err == nil && now.Before(t.Add(rateLimitOutcomeHold))
}

// turnStartedSince reports whether the session started a turn after its episode opened, from the
// Agent's own record of turn starts (status.LastTurnStart, written for every driver). That is what
// makes the limit seen now a new stop rather than the one the episode was opened for: a resume that
// landed and was refused again, or any other input. It is the stop identity for every shape (an API
// error, the claude wrap-up, a codex or muse turn error) without a per-kind one.
//
// The second of slack matches claudeTurnAfterLimit: At is cut to the second, so a turn that
// started in the same second as the detection would otherwise read as after it. A turn started
// between the episode opening and its booking firing (a person typed, the limit refused it) also
// counts, which costs at most one extra booking: the new episode's At is later than that start.
func turnStartedSince(m session.Meta, st rateLimitState) bool {
	episode, err := time.Parse(time.RFC3339, st.At)
	if err != nil {
		return false
	}
	start, err := time.Parse(time.RFC3339Nano, status.LastTurnStart(session.UUID(m.Dir, m.Name)))
	return err == nil && !start.Before(episode.Add(time.Second))
}

// retireUnlandedEpisode keeps an episode whose booking ended without moving the session off its
// stop: the spent row is deleted, the episode stays marked Unlanded with no booking, and the sweep
// books nothing more for it until a turn starts (a new stop) or the session is no longer at its
// limit. A failed cancellation leaves the episode as it was, and the next sweep tries again.
func retireUnlandedEpisode(m session.Meta, st rateLimitState) {
	if err := cancelRateLimitSchedule(m.Name, st.ScheduleID); err != nil {
		return
	}
	log.Printf("rate-limit: the auto-resume of %s (schedule=%s) ended without starting a turn; not booking the same stop again",
		m.Name, st.ScheduleID)
	st.ScheduleID, st.FiredDuringMove = "", ""
	st.Unlanded = true
	_ = RateLimitStates.Write(m.Name, st)
}
