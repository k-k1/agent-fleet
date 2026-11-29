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
// books nothing for an archived session and cancels what one still holds: that covers an Agent
// that stopped between the shelf write and the cancel, a cancellation that could neither be
// recorded nor sent, the stopped-TTL sweep (which shelves from the list path and does not cancel
// inline), and sessions archived before archiving cancelled anything. The one shelf it leaves
// alone is a recreate's, until the successor has launched (markShelvedProvisionally).
//
// Restoring books nothing: a window episode is gone, and the next limit opens a new one. A spend
// episode stays (it never books, and it is what shows the stopped row as at its spend limit).

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// archiveCancelKeep keeps a cancelled booking on record beyond the episode, so a fire already in
// flight at the Control Plane is still refused (refuseCancelledResume) by a session restored right
// after it was archived.
const archiveCancelKeep = 6 * time.Hour

// provisionalShelf holds the sessions a recreate has put on the shelf and takes off again when its
// successor fails to launch. In memory only: an Agent that restarts mid-recreate never finishes
// that launch, so the old slot stays on the shelf and its booking is to go.
var provisionalShelf sync.Map

func markShelvedProvisionally(name string)   { provisionalShelf.Store(name, struct{}{}) }
func unmarkShelvedProvisionally(name string) { provisionalShelf.Delete(name) }

func shelvedProvisionally(name string) bool {
	_, ok := provisionalShelf.Load(name)
	return ok
}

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

// settleArchivedEpisode is the sweep's step for an archived session. Called with the episode
// lock held.
func settleArchivedEpisode(name string) {
	for _, id := range dropArchivedEpisode(name) {
		finishRateLimitCancel(id)
	}
}

// dropArchivedEpisode takes every booking off an archived session's episode, returning the ids
// whose delete is still to be sent. Called with the episode lock held. Each id is recorded for
// cancellation first; one that cannot be recorded is deleted at once instead, and when that fails
// too the episode is kept, so the sweep tries again instead of forgetting a live booking.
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
			if derr := dropRateLimitSchedule(id); derr != nil {
				log.Printf("rate-limit: %s is archived, but its booking %s could be neither recorded for cancellation (%v) nor cancelled (%v); the sweep retries", name, id, err, derr)
				return nil
			}
			continue
		}
		ids = append(ids, id)
	}
	if !st.Spend {
		RateLimitStates.Remove(name)
		return ids
	}
	if st.ScheduleID != "" || st.MovedFrom != "" {
		st.ScheduleID, st.MovedFrom = "", ""
		if err := RateLimitStates.Write(name, st); err != nil {
			// The ids are recorded, so the cleanup sweep still deletes them.
			log.Printf("rate-limit: could not clear the bookings off the spend episode of %s: %v", name, err)
		}
	}
	return ids
}

// errBookingBeingCancelled is a booking request the Control Plane answered with a booking this
// Agent has recorded for cancellation. It hands back a live booking of the same session within a
// few minutes of the instant asked for (it takes the request for a resend), so a delete that has
// not gone through yet comes back as the "new" booking, which the cleanup sweep then deletes and
// refuseCancelledResume refuses.
var errBookingBeingCancelled = errors.New("the Control Plane answered with a booking that is being cancelled")

// bookRateLimitSchedule is putRateLimitSchedule that refuses such an answer. The caller books again
// on a later sweep, which retries the pending delete first (rateLimitTick).
func bookRateLimitSchedule(m session.Meta, at time.Time) (string, error) {
	id, err := putRateLimitSchedule(m, at)
	if err == nil && rateLimitCancelRecorded(id) {
		return "", fmt.Errorf("%w (%s)", errBookingBeingCancelled, id)
	}
	return id, err
}
