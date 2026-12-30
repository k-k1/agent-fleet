package sessionx

// What the lifecycle of a session asks of its usage-limit resume: retiring it, moving it to another
// kind and switching its route. Each entry point takes the episode lock and keeps the order of the
// writes itself. No other file reads the episode's record or takes its lock for these (#7443).

import (
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// retireCancelKeep is how long a cancelled resume's booking stays recorded as dead after the
// Control Plane confirmed the delete, so a fire already in flight is still refused
// (refuseCancelledResume).
const retireCancelKeep = 6 * time.Hour

// cancelBookedResume cancels the usage-limit bookings of the session at the Control Plane and
// closes the episode that held them, so the row reports no rateLimitResumeAt and the sweep books
// nothing for a stopped session. Called under the retire gate with the mark set, and under the
// episode lock the booking path also takes (it refuses a marked session there): whatever the
// episode holds was booked before the mark, and a sweep that was still booking has finished.
// An id whose delete the Control Plane has not confirmed stays recorded for the sweep to retry
// (rate_limit_cleanup.go), and a fire of it that comes first is refused
// (refuseCancelledResume); it is reported as not ended.
func cancelBookedResume(name string) (cancelled bool, unended []string) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	st, has := RateLimitStates.Read(name)
	for _, id := range slices.Concat([]string{st.ScheduleID, st.MovedFrom}, unknownBookings(st), cancelsLeavingPaused(name)) {
		if id == "" {
			continue
		}
		// An edited row is neither cancelled nor left to end: it is no resume of this session any more,
		// whether or not the ledger could be told so.
		if err := recordRateLimitCancelKeep(name, id, retireCancelKeep); err != nil {
			if end, _ := cancelBooking(name, id, false); end != cancelEdited {
				unended = append(unended, fmt.Sprintf("usage-limit resume %s: cancellation could not be recorded: %v", id, err))
			}
			continue
		}
		if finishRateLimitCancel(id) == cancelEdited {
			continue
		}
		if bookingCancelPending(id) {
			unended = append(unended, "usage-limit resume "+id+": the Control Plane did not confirm the cancel; it is retried")
		} else {
			cancelled = true
		}
	}
	if has && len(unended) == 0 {
		RateLimitStates.Remove(name)
		forgetRefusedRun(name)
	}
	return cancelled, unended
}

// bookingCancelPending reports that the Control Plane has not confirmed the cancellation of key yet.
func bookingCancelPending(key string) bool {
	_, pending := pendingRateLimitCleanups()[key]
	return pending
}

// closeEpisodeWith closes name's episode together with a change of the session: commit runs between
// the record of the cancellations and the end of the episode, all under the episode lock.
//
// A booking's id is recorded for cancellation before anything else changes, and the episode
// lets go of it only after that: an Agent that stops at any point leaves the id in one store
// or the other. An error of check, of the record or of commit leaves the episode as it was.
func closeEpisodeWith(name string, check, commit func() error) error {
	ids, err := closeEpisodeLocked(name, check, commit)
	if err != nil {
		return err
	}
	// Outside the lock: the CP may take its timeout. A failure stays recorded for the sweep, and a
	// booking that fires before then is refused by the gate.
	finishRateLimitCancels(ids)
	return nil
}

func closeEpisodeLocked(name string, check, commit func() error) (ids []string, err error) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	if err := check(); err != nil {
		return nil, err
	}
	st, has := RateLimitStates.Read(name)
	booked := unknownBookings(st)
	if st.ScheduleID != "" {
		booked = append(booked, st.ScheduleID)
	}
	for _, id := range booked {
		if err := recordRateLimitCancel(name, id); err != nil {
			return nil, fmt.Errorf("recording the cancellation of the usage-limit resume: %w", err)
		}
	}
	if err := commit(); err != nil {
		return nil, err
	}
	if has {
		RateLimitStates.Remove(name) // nothing shows the session as waiting for a reset
	}
	pending := cancelsLeavingPaused(name)
	for _, id := range pending {
		// Recorded only now: a commit that failed above keeps the session, and with it a paused row.
		if err := recordRateLimitCancel(name, id); err != nil {
			log.Printf("rate-limit: could not record that %s of %s goes paused or not: %v", id, name, err)
		}
	}
	return append(pending, booked...), nil
}

// endEpisode closes name's episode and settles the recorded cancellation of booking ("" for none).
func endEpisode(name, booking string) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	if _, has := RateLimitStates.Read(name); has {
		RateLimitStates.Remove(name)
	}
	mu.Unlock()
	if booking != "" {
		finishRateLimitCancel(booking) // outside the lock: the CP may take its timeout
	}
}

// heldBooking is what an episode holds at the Control Plane, as the cancellation ledger names it.
type heldBooking struct {
	has     bool   // there is an episode
	key     string // its booking, "" for none
	unknown []string
}

func readHeldBooking(name string) heldBooking {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	st, has := RateLimitStates.Read(name)
	mu.Unlock()
	h := heldBooking{has: has, key: st.ScheduleID, unknown: unknownBookings(st)}
	if bookingUnknown(st) {
		h.key = bookingOpKey(st.BookingOp)
	}
	return h
}

// cancelHeldBooking records the cancellation of what h holds, of booking and of what the session
// leaves paused, and deletes them at the CP. An error leaves every booking as it was. The episode
// stays, for endEpisode or a repair.
func cancelHeldBooking(name string, h heldBooking, booking string) error {
	ids := append(cancelsLeavingPaused(name), h.unknown...)
	if booking != "" && !slices.Contains(ids, booking) {
		ids = append(ids, booking)
	}
	if len(ids) == 0 {
		return nil
	}
	// One write for all, before the first delete: a failure here leaves every booking as it was.
	if err := recordRateLimitCancelsKeep(name, ids, routeSwitchCancelKeep); err != nil {
		return err
	}
	finishRateLimitCancels(ids)
	return nil
}

// routeSwitchCancelKeep is how long a cancelled booking stays refusable after its episode let
// it go: a rolled-back switch rebooks under a new id, and a fire of the old one may still be
// waiting on the gate. Far longer than any in-flight request.
const routeSwitchCancelKeep = 24 * time.Hour

// repairBookingThen books the resume of name again if a move or a switch that is being undone spent
// it, then runs reopen. The episode lock makes the two and a refusal's record
// (noteBookingRefusedDuringMove) one step against each other: a refusal sees the move either still
// running or fully settled.
func repairBookingThen(name string, now time.Time, reopen func() error) error {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	repairRateLimitBookingAfterMove(name, now)
	return reopen()
}

// repairRateLimitBookingAfterMove books the resume again when the source's booking is spent:
// it fired during the move and the gate refused it, or it was recorded for cancellation (a
// commit that recorded it and then stopped or failed; the sweep may have cancelled it since).
// The watch would never replace it: scheduleRateLimitResume declines while the episode holds an
// id. Called with the episode lock held.
func repairRateLimitBookingAfterMove(name string, now time.Time) {
	st, ok := RateLimitStates.Read(name)
	if !ok {
		return
	}
	id := st.ScheduleID
	if bookingUnknown(st) {
		id = bookingOpKey(st.BookingOp)
	}
	if id == "" || st.FiredDuringMove != id && !rateLimitCancelRecorded(id) {
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	rebookSpentRateLimitBooking(m, st, now)
}

// rebookSpentRateLimitBooking cancels the spent row (or it stays in the Console's list) and books
// the resume again, at the original instant or as soon as the scheduler allows when that has
// passed. Called with the episode lock held.
func rebookSpentRateLimitBooking(m session.Meta, st rateLimitState, now time.Time) {
	name := m.Name
	_ = cancelRateLimitSchedule(name, st.ScheduleID)
	st.ScheduleID, st.BookingOp, st.FiredDuringMove = "", "", ""
	if !rateLimitBookingEnabled(m) || claudeOwnsLimitWait(m) {
		st.ResumeAt = ""
		_ = RateLimitStates.Write(name, st)
		return
	}
	at := now.Add(rateLimitResumeLead)
	if t, err := time.Parse(time.RFC3339, st.ResumeAt); err == nil && t.After(at) {
		at = t
	}
	st.ResumeAt = at.Format(time.RFC3339)
	st.ScheduleTries = 1 // this attempt; a failure leaves the sweep its usual retries
	st, err := bookUnderOp(m, st, at)
	if err != nil {
		// Left without an id, so the sweep finds the row or books it as it does any failed booking.
		log.Printf("move: %s: could not book the usage-limit resume again: %v", name, err)
	} else {
		log.Printf("move: %s: booked the usage-limit resume again at %s (schedule=%s)", name, st.ResumeAt, st.ScheduleID)
	}
	_ = RateLimitStates.Write(name, st)
}

// noteBookingRefusedDuringMove handles a scheduled send the gate refused because a move closed
// input, when it was the session's own usage-limit booking: that once-schedule is spent, and the
// watch never replaces an id the episode still holds. While the move runs, the refusal is
// recorded for its rollback to repair; if the move has rolled back by the time this runs (the
// request stalled between its refusal and here), nobody else will repair it, so it is repaired
// here. A committed move cancelled the booking and closed the episode, and needs nothing.
func noteBookingRefusedDuringMove(name, source, scheduleID string, now time.Time) {
	if scheduleID == "" || injectionSource(source) != TurnSourceSchedule {
		return
	}
	if beforeNoteRefusal != nil {
		beforeNoteRefusal()
	}
	episodeMu := rateLimitEpisodeLock(name)
	episodeMu.Lock()
	defer episodeMu.Unlock()
	st, ok := RateLimitStates.Read(name)
	if !ok || st.ScheduleID != scheduleID {
		return
	}
	// Under the meta lock, so a rewrite by an ordinary writer is never read half-done. A meta
	// that still cannot be read is taken as moving: the gate did refuse this booking, so it is
	// spent either way, and if the move has in fact rolled back, the sweep repairs the record
	// (rateLimitTickSession) — dropping it would leave the dead id in place for good.
	var m session.Meta
	ok = false
	WithSessionMetaLock(func() { m, ok = session.ReadMeta(name) })
	switch {
	case ok && m.MovedTo != "":
		return
	case !ok || m.Moving != "":
		if st.FiredDuringMove != scheduleID {
			st.FiredDuringMove = scheduleID
			_ = RateLimitStates.Write(name, st)
			log.Printf("move: %s: its usage-limit resume %s fired while its input was closed", name, scheduleID)
		}
	default:
		log.Printf("move: %s: its usage-limit resume %s was refused by a move that has rolled back since", name, scheduleID)
		rebookSpentRateLimitBooking(m, st, now)
	}
}

// beforeNoteRefusal is a test seam: it runs between a refusal and its record.
var beforeNoteRefusal func()

// refuseScheduledResume is refuseCancelledResume for a delivery that says whether its row was a
// usage-limit resume when the CP took it up to fire (booking, nil from a CP that does not say). The id
// and the text cannot tell: an edit keeps the id and may keep the text, so both a fire of the booking
// from before the edit and one of the schedule a person made of it can arrive (#6993).
func refuseScheduledResume(name, source, prompt, scheduleID string, booking *bool) bool {
	if booking != nil && !*booking {
		return false
	}
	return refuseCancelledResume(name, source, prompt, scheduleID)
}

// refuseCancelledResume reports that a scheduled usage-limit resume must not be delivered
// because its booking was cancelled: the Control Plane's delete may not have reached the
// scheduler before it fired. Two things make a booking dead: its id is recorded for cancellation,
// or the session has switched route and its episode no longer names the id. Without this a
// "the limit has reset, carry on" that was in flight when a switch started would be typed into
// the session on the metered route.
func refuseCancelledResume(name, source, prompt, scheduleID string) bool {
	if injectionSource(source) != TurnSourceSchedule || !isRateLimitResumePrompt(prompt) {
		return false
	}
	// A retired, stopped session takes no resume at all, whatever became of its booking's
	// cancel: that is what retire promised (ADR 0137 §6).
	m, ok := session.ReadMeta(name)
	st, has := RateLimitStates.Read(name)
	booked := has && scheduleID != "" && st.ScheduleID == scheduleID
	if ok && booked && hasNativeLimitResume(m) && claudeTurnAfterLimit(m, st) {
		return true
	}
	if ok && (isRetired(m) || (hasNativeLimitResume(m) &&
		(claudeOwnsLimitWait(m) || (!booked && !rateLimitBookingEnabled(m))))) {
		return true
	}
	if scheduleID == "" {
		return false
	}
	if rateLimitCancelRecorded(scheduleID) || (has && st.MovedFrom == scheduleID && !isLeftPaused(scheduleID)) {
		return true
	}
	if !ok || len(m.RouteSwitches) == 0 {
		return false
	}
	return !booked
}
