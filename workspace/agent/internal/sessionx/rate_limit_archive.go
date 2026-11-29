package sessionx

// An archived session takes no usage-limit resume. The Control Plane's session list omits
// archived sessions, so a booking left behind fires into nothing, is recorded as
// skipped_target_missing and sends the member a schedule-failed notice for a session they
// shelved on purpose; until then its row sits in the Schedules rail as if it would run.
//
// The cancel comes after the shelf write, never before: a shelf write that fails, or a recreate
// whose successor fails to launch and takes the old slot off the shelf again, leaves a session
// that is still active, and its booking must still be there.
//
// The archived mark itself is the durable note that the episode's bookings are to go. The sweep
// books nothing for an archived session, and cancels what one still holds once it has been on the
// shelf for archivedResumeGrace: that covers an Agent that stopped between the shelf write and
// the cancel, a cancellation that could not be recorded, the stopped-TTL sweep (which shelves from
// the list path and does not cancel inline), and sessions archived before archiving cancelled
// anything.
//
// Restoring books nothing: the episode is gone, and the next limit opens a new one.

import (
	"log"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	// archiveCancelKeep keeps a cancelled booking on record beyond the episode, so a fire already
	// in flight at the Control Plane is still refused (refuseCancelledResume) by a session restored
	// right after it was archived.
	archiveCancelKeep = 6 * time.Hour
	// archivedResumeGrace is how long the sweep leaves the booking of a freshly archived session
	// alone. A recreate archives the old slot before its successor launches and un-archives it when
	// the launch fails; a sweep that cancelled inside that window would leave the restored slot
	// without its resume. The paths that archive for good cancel at once, so the grace only
	// delays the catch-up.
	archivedResumeGrace = 10 * time.Minute
)

// cancelArchivedResume cancels the usage-limit bookings of a session that is on the shelf now.
// Taking the episode lock after the shelf write orders it with the sweep, which reads the mark
// under the same lock: a booking a sweep step was making when the mark was written is in the
// episode read here, and a later step sees the mark and books nothing.
func cancelArchivedResume(name string) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	var ids []string
	if m, ok := session.ReadMeta(name); ok && m.Archived {
		ids = dropArchivedEpisode(name)
	}
	mu.Unlock()
	// Outside the lock: the Control Plane may take its timeout. A delete it does not confirm stays
	// recorded for the cleanup sweep to retry.
	for _, id := range ids {
		finishRateLimitCancel(id)
	}
}

// settleArchivedEpisode is the sweep's step for an archived session: past the grace, whatever its
// episode still holds is cancelled. Called with the episode lock held.
func settleArchivedEpisode(m session.Meta, now time.Time) {
	if t, err := time.Parse(time.RFC3339, m.ArchivedAt); err == nil && now.Sub(t) < archivedResumeGrace {
		return
	}
	for _, id := range dropArchivedEpisode(m.Name) {
		finishRateLimitCancel(id)
	}
}

// dropArchivedEpisode records the cancellation of every booking an archived session's episode
// holds and closes the episode, returning the ids whose delete is still to be sent. Called with
// the episode lock held. A record that cannot be written keeps the episode, so the sweep tries
// again instead of forgetting a live booking.
func dropArchivedEpisode(name string) []string {
	st, has := RateLimitStates.Read(name)
	if !has {
		return nil
	}
	var ids []string
	for _, id := range []string{st.ScheduleID, st.MovedFrom} {
		if id == "" {
			continue
		}
		if err := recordRateLimitCancelKeep(name, id, archiveCancelKeep); err != nil {
			log.Printf("rate-limit: %s is archived, but the cancellation of %s could not be recorded; the sweep retries: %v", name, id, err)
			return nil
		}
		ids = append(ids, id)
	}
	RateLimitStates.Remove(name)
	return ids
}
