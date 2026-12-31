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
// recorded nor sent, and sessions archived before archiving cancelled anything. The one shelf it
// leaves alone is a recreate's, until the successor has launched (markShelvedProvisionally).
//
// The stopped-TTL archive is nobody's decision about this session, so it is the one that gives way:
// it waits until the booking is gone (archiveExpiredStopped).
//
// Restoring books nothing: a window episode is gone, and the next limit opens a new one. A spend
// episode stays (it never books, and it is what shows the stopped row as at its spend limit).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// archiveCancelKeep keeps a cancelled booking on record beyond the episode, so a fire already in
// flight at the Control Plane is still refused (refuseCancelledResume) by a session restored right
// after it was archived.
const archiveCancelKeep = 6 * time.Hour

// provisionalShelf holds the sessions a recreate has put on the shelf and takes off again when its
// successor fails to launch, each with the token of the recreate that owns the mark. In memory
// only: an Agent that restarts mid-recreate never finishes that launch, so the old slot stays on
// the shelf and its booking is to go.
//
// It changes only under the episode lock, in the same step as the shelf write and the rollback,
// so the sweep, which reads the archived mark and this under that lock, never sees a rolled-back
// slot as archived for good. A recreate changes only its own mark: two recreates of one slot can
// overlap (the first one's slot restored while it launched), and the first one's exit must not
// clear the second one's mark.
var provisionalShelf sync.Map

// shelfToken names one recreate's mark.
type shelfToken uint64

var shelfTokens atomic.Uint64

func shelvedProvisionally(name string) bool {
	_, ok := provisionalShelf.Load(name)
	return ok
}

// shelveProvisionally is a recreate's shelf write of its old slot. The token it returns is the
// recreate's hold on the mark; wrote false holds nothing. The mark is taken only once the write is
// on disk (the sweep reads both under this lock, so the order is not visible to it): a write that
// fails leaves the mark of a recreate already holding the shelf where it was.
func shelveProvisionally(name string, shelve func(cur *session.Meta) bool) (session.Meta, shelfToken, bool, error) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	tok := shelfToken(shelfTokens.Add(1))
	m, wrote, err := updateSessionMetaChecked(name, shelve)
	if wrote {
		provisionalShelf.Store(name, tok)
	}
	return m, tok, wrote, err
}

// unmarkShelvedProvisionally drops the recreate's mark, if it still holds it, for an exit that
// neither confirms nor rolls back.
func unmarkShelvedProvisionally(name string, tok shelfToken) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	provisionalShelf.CompareAndDelete(name, tok)
}

// unshelveProvisionally takes the old slot off the shelf when the successor failed to launch, as
// long as the recreate still holds the mark. A shelf another recreate has taken over (the slot was
// restored and recreated again meanwhile) is that one's to confirm or roll back.
func unshelveProvisionally(name string, tok shelfToken) error {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	defer mu.Unlock()
	if !provisionalShelf.CompareAndDelete(name, tok) {
		return nil
	}
	return unarchiveAfterFailedRecreate(name)
}

// confirmProvisionalShelf keeps the old slot on the shelf once the successor launched, and cancels
// its booking. A recreate whose mark another one has taken over cancels nothing: the slot was
// restored meanwhile, and the shelf is now the other recreate's to confirm or roll back.
func confirmProvisionalShelf(name string, tok shelfToken) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	var ids []string
	if provisionalShelf.CompareAndDelete(name, tok) {
		ids = dropIfArchived(name)
	}
	mu.Unlock()
	finishRateLimitCancels(ids)
}

// cancelArchivedResume cancels the usage-limit bookings of a session that is on the shelf now.
// Taking the episode lock after the shelf write orders it with the sweep, which reads the mark
// under the same lock: a booking a sweep step was making when the mark was written is in the
// episode read here, and a later step sees the mark and books nothing.
//
// A provisional shelf is left to its recreate: an archive that lands while the successor launches
// would otherwise cancel the booking of a slot the failed launch then puts back on the active list.
func cancelArchivedResume(name string) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	var ids []string
	if !shelvedProvisionally(name) {
		ids = dropIfArchived(name)
	}
	mu.Unlock()
	finishRateLimitCancels(ids)
}

// bookedResumeWait bounds how long past its instant a booking still holds the stopped-TTL archive
// back. The sweep normally takes a booking that is over off the episode within minutes, and that is
// what ends the wait. The bound is for a booking no sweep settles (a move that never finished, a
// spend limit that followed a booked window limit, a kind or driver no longer watched, a Control
// Plane that cannot be asked), which would otherwise keep the session listed for good. It is a day
// because the Control Plane fires a booking late after its own downtime, and the list that fire
// makes can reach the Agent before the first sweep does.
const bookedResumeWait = 24 * time.Hour

// archiveExpiredStopped is the stopped-TTL archive of a session, judged on its meta as it is now:
// it shelves nothing that is locked, archived already, started since the list read stoppedAt, or
// still waiting on a booked usage-limit resume. The Control Plane lists the sessions to deliver
// that resume, and a session shelved by that very list is gone from the answer: the fire would be
// recorded as missing its target. The stop time is left as it is, so once the booking is gone the
// next list archives a session that is still stopped.
//
// The episode lock makes the check and the shelf write one step for the sweep, which books under
// it. A sweep can hold the lock across a Control Plane call, and the list must not wait for that:
// a lock that is taken leaves the session listed, and the next list tries again.
func archiveExpiredStopped(name, stoppedAt string, now time.Time) (session.Meta, bool) {
	mu := rateLimitEpisodeLock(name)
	if !mu.TryLock() {
		m, _ := session.ReadMeta(name)
		return m, false
	}
	defer mu.Unlock()
	return UpdateSessionMeta(name, func(cur *session.Meta) bool {
		if cur.Locked || cur.Archived || cur.StoppedAt != stoppedAt || awaitsBookedResume(*cur, now) || mayBeCoordinator(*cur) {
			return false
		}
		markArchived(cur)
		return true
	})
}

// awaitsBookedResume reports whether a stopped session's episode names a resume that may still
// fire. An episode that is there but cannot be read counts as one: the read may work on the next
// list, while a resume lost to the shelf does not come back. A damaged one holds no booking.
func awaitsBookedResume(m session.Meta, now time.Time) bool {
	if isRetired(m) || m.MovedTo != "" {
		return false // it takes no resume: a fire would be refused
	}
	st, has, err := RateLimitStates.Load(m.Name)
	if err != nil {
		return !errors.Is(err, fstore.ErrDamaged)
	}
	if !has || (st.ScheduleID == "" && !bookingUnknown(st)) {
		return false
	}
	at, err := time.Parse(time.RFC3339, st.ResumeAt)
	return err == nil && !now.After(at.Add(bookedResumeWait))
}

// cancelShelvedBookings is cancelArchivedResume for a caller that answers within a budget (the
// stopped-only bulk archive). The bookings the episode holds now are refused in memory at once.
// Within ctx they are also recorded for cancellation and taken off the episode, as
// cancelArchivedResume does, so the record survives an Agent restart and a restore that
// follows; only the deletes, which wait on the Control Plane, go to the background. The episode
// lock and the record's lock can both be held across a delete by the sweep, so each is waited for
// only within ctx; past it the whole cancellation goes to the background, which cancels exactly
// those bookings even if the session was restored meanwhile.
func cancelShelvedBookings(ctx context.Context, name string) {
	st, _ := RateLimitStates.Read(name)
	// These are refused already; they lose the condition that a paused row stays.
	ids := cancelsLeavingPaused(name)
	for _, id := range []string{st.ScheduleID, st.MovedFrom} {
		if id != "" {
			refuseInMemory(id, archiveCancelKeep)
			ids = append(ids, id)
		}
	}
	ids = append(ids, unknownBookings(st)...)
	if len(ids) == 0 {
		return
	}
	// A sweep stuck on an unanswered delete would otherwise hold every later session of the batch
	// to the end of the budget.
	ctx, cancel := context.WithTimeout(ctx, shelvedRecordWait)
	defer cancel()
	if recordShelvedBookings(ctx, name, st, ids) {
		inBackground(func() { finishRateLimitCancels(ids) })
		return
	}
	inBackground(func() { cancelBookingsLater(name, st, ids) })
}

// recordShelvedBookings records ids for cancellation and takes them off name's episode, provided
// the episode still holds st's bookings and both locks come free within ctx. It reports whether it
// did; both locks are released on every path out.
func recordShelvedBookings(ctx context.Context, name string, st rateLimitState, ids []string) bool {
	mu := rateLimitEpisodeLock(name)
	if !tryLockWithin(ctx, mu) {
		return false
	}
	defer mu.Unlock()
	cur, has := RateLimitStates.Read(name)
	if !sameBookings(cur, st) || !tryLockWithin(ctx, &rateLimitCleanupMu) {
		return false
	}
	err := func() error {
		defer rateLimitCleanupMu.Unlock()
		return recordRateLimitCancelsLocked(name, ids, archiveCancelKeep)
	}()
	if err != nil {
		log.Printf("rate-limit: could not record the cancellation of the shelved bookings of %s, leaving it to the background step: %v", name, err)
		return false
	}
	if has {
		forgetEpisodeBookings(name, cur)
	}
	return true
}

// inBackground starts f on its own goroutine; a variable so a test can hold the background
// half back and see what was done before the answer.
var inBackground = func(f func()) { go f() }

// cancelBookingsLater is the background half of cancelShelvedBookings when the record could not
// be made in time: the shelved bookings are recorded and deleted even if the session was
// restored meanwhile, and an episode the restored session has started since is left as it is.
func cancelBookingsLater(name string, st rateLimitState, ids []string) {
	mu := rateLimitEpisodeLock(name)
	mu.Lock()
	var send []string
	cur, has := RateLimitStates.Read(name)
	switch {
	case has && sameBookings(cur, st):
		send = dropArchivedEpisode(name, ids...)
	default:
		// A newer episode, or none: only the shelved bookings go. They go also when the sweep settled
		// them meanwhile: after a restore it leaves a row a person paused.
		for _, id := range ids {
			if err := recordRateLimitCancelKeep(name, id, archiveCancelKeep); err != nil {
				if _, derr := dropBooking(name, id); derr != nil {
					log.Printf("rate-limit: the booking %s of %s, archived, could be neither recorded for cancellation (%v) nor cancelled (%v)", id, name, err, derr)
				}
				continue
			}
			send = append(send, id)
		}
	}
	mu.Unlock()
	finishRateLimitCancels(send)
}

// shelvedRecordWait bounds how long one session's cancellation record waits for its locks.
var shelvedRecordWait = 500 * time.Millisecond

func sameBookings(a, b rateLimitState) bool {
	return a.ScheduleID == b.ScheduleID && a.MovedFrom == b.MovedFrom &&
		slices.Equal(unknownBookings(a), unknownBookings(b))
}

// tryLockWithin takes mu unless ctx ends first.
func tryLockWithin(ctx context.Context, mu *sync.Mutex) bool {
	for {
		if mu.TryLock() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func dropIfArchived(name string) []string {
	if m, ok := session.ReadMeta(name); ok && m.Archived {
		return dropArchivedEpisode(name)
	}
	return nil
}

// finishRateLimitCancels sends the recorded deletes, outside the episode lock: the Control Plane
// may take its timeout. A delete it does not confirm stays recorded for the cleanup sweep.
func finishRateLimitCancels(ids []string) {
	for _, id := range ids {
		finishRateLimitCancel(id)
	}
}

// settleArchivedEpisode is the sweep's step for an archived session. Called with the episode
// lock held.
func settleArchivedEpisode(name string) {
	finishRateLimitCancels(dropArchivedEpisode(name))
}

// dropArchivedEpisode takes every booking off an archived session's episode, and the condition off
// its pending cancellations that would leave a paused row, returning the ids whose delete is still to
// be sent. Called with the episode lock held. Each id is recorded for cancellation first; one that
// cannot be recorded is deleted at once instead, and when that fails too the episode is kept, so the
// sweep tries again instead of forgetting a live booking. more are ids found when the session was
// archived, which end as well even if the sweep has settled them since.
func dropArchivedEpisode(name string, more ...string) []string {
	st, has := RateLimitStates.Read(name)
	var ids []string
	all := slices.Concat([]string{st.ScheduleID, st.MovedFrom}, unknownBookings(st), more, cancelsLeavingPaused(name))
	slices.Sort(all)
	for _, id := range slices.Compact(all) {
		if id == "" {
			continue
		}
		if err := recordRateLimitCancelKeep(name, id, archiveCancelKeep); err != nil {
			// Refused in memory at least, before the delete: a fire the Control Plane had already
			// taken up is still on its way to a session that may be restored meanwhile.
			refuseInMemory(id, archiveCancelKeep)
			if _, derr := dropBooking(name, id); derr != nil {
				log.Printf("rate-limit: %s is archived, but its booking %s could be neither recorded for cancellation (%v) nor cancelled (%v); the sweep retries", name, id, err, derr)
				return nil
			}
			continue
		}
		ids = append(ids, id)
	}
	if has {
		forgetEpisodeBookings(name, st)
	}
	return ids
}

// removeEpisode deletes a session's episode file; a variable so a test can fail the unlink.
var removeEpisode = func(name string) error { return RateLimitStates.Delete(name) }

// closedEpisode is what an episode that cannot be deleted is rewritten to: stale at once (no
// opening instant), naming no booking and no resume time, and past its booking attempts so the
// follow-up books nothing on a restored session. The row and the sweep both treat it as over,
// and the sweep deletes it when the unlink works again.
var closedEpisode = rateLimitState{ScheduleTries: maxRateLimitScheduleTries}

// forgetEpisodeBookings takes the bookings, recorded for cancellation already, off st, the
// episode as read: a spend episode stays without them, any other goes. An episode whose unlink
// fails is closed in place instead: a restore that comes before the sweep's next retry would
// otherwise show the resume time of a booking that is cancelled. When the rewrite fails as well
// the episode stays as it was, which is no worse than leaving the unlink unchecked.
func forgetEpisodeBookings(name string, st rateLimitState) {
	if !st.Spend {
		err := removeEpisode(name)
		if err == nil || st == closedEpisode {
			return // gone, or closed already and left for the sweep's next try
		}
		log.Printf("rate-limit: could not remove the usage-limit episode of %s, closing it in place: %v", name, err)
		if werr := RateLimitStates.Write(name, closedEpisode); werr != nil {
			log.Printf("rate-limit: could not close the usage-limit episode of %s either: %v", name, werr)
		}
		return
	}
	if st.ScheduleID != "" || st.MovedFrom != "" || len(unknownBookings(st)) != 0 {
		st.ScheduleID, st.MovedFrom, st.BookingOp, st.Rebook = "", "", "", nil
		if err := RateLimitStates.Write(name, st); err != nil {
			// The ids are recorded, so the cleanup sweep still deletes them.
			log.Printf("rate-limit: could not clear the bookings off the spend episode of %s: %v", name, err)
		}
	}
}

// errBookingBeingCancelled is a booking request the Control Plane answered with a booking this
// Agent has recorded for cancellation. It hands back a live booking of the same session within a
// few minutes of the instant asked for (it takes the request for a resend), so a delete that has
// not gone through yet comes back as the "new" booking, which the cleanup sweep then deletes and
// refuseCancelledResume refuses.
var errBookingBeingCancelled = errors.New("the Control Plane answered with a booking that is being cancelled")

// bookRateLimitSchedule is putRateLimitSchedule that refuses such an answer. The caller books again
// on a later sweep, which retries the pending delete first (rateLimitTick).
func bookRateLimitSchedule(m session.Meta, at time.Time, op string) (string, error) {
	id, err := putRateLimitSchedule(m, at, op)
	if err == nil && !takeUpBooking(id) {
		return "", fmt.Errorf("%w (%s)", errBookingBeingCancelled, id)
	}
	return id, err
}

// unrecordedCancels holds, by id, until when a cancelled booking whose cancellation could not be
// written to disk is still refused (rateLimitCancelRecorded). An Agent restart forgets it; it is
// the fallback for a failed write, not the record.
var unrecordedCancels sync.Map

func refuseInMemory(id string, keep time.Duration) {
	unrecordedCancels.Store(id, time.Now().Add(keep))
}

func refusedInMemory(id string) bool {
	v, ok := unrecordedCancels.Load(id)
	if !ok {
		return false
	}
	if time.Now().Before(v.(time.Time)) {
		return true
	}
	unrecordedCancels.CompareAndDelete(id, v)
	return false
}

// pruneRefusedInMemory forgets the expired ones; a deleted booking is never asked about again, so
// waiting for a lookup would keep each one until the Agent restarts.
func pruneRefusedInMemory(now time.Time) {
	for _, m := range []*sync.Map{&unrecordedCancels, &leftPaused} {
		m.Range(func(k, v any) bool {
			if !now.Before(v.(time.Time)) {
				m.CompareAndDelete(k, v)
			}
			return true
		})
	}
}
