package sessionx

// Cancelling a usage-limit booking has to be able to fail visibly (ADR 0115 decision 11.5). The
// CP may be unreachable at the moment the Agent cancels, and an id forgotten then is a resume
// that still fires at the reset instant — for a moved source, into a session that must not wake.
// So an id whose delete the CP has not confirmed is kept here, apart from the episode (which
// closes for display regardless), and retried on every sweep. It is a file, not memory, because
// the reset can be days away and the Agent restarts in between.
//
// An id leaves only when the CP confirms the delete or answers that the schedule is gone. There
// is no expiry: a guess that the schedule must have fired by now is exactly what would leave a
// live one behind.
//
// A confirmed id whose session's episode still names it stays as Done until the episode lets go
// of it. That is a moving source whose commit recorded the id and then stopped: the sweep cancels
// the booking, and a rollback must still learn that the id it finds in the episode is dead, or it
// reopens a source whose resume nobody will book again.

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// rateLimitScheduleCleanup is one booking whose cancellation is not yet confirmed.
type rateLimitScheduleCleanup struct {
	Session string `json:"session"`
	Since   string `json:"since"` // first failed attempt (RFC3339)
	Tries   int    `json:"tries"`
	LastErr string `json:"lastErr,omitempty"`
	// Done: the CP confirmed; kept only while the session's episode still names the id.
	Done bool `json:"done,omitempty"`
	// KeepUntil (RFC3339): a confirmed id stays recorded until then even when the episode no
	// longer names it, so a fire of that booking already in flight is still refused after a
	// failed route switch rebooked the episode under a new id.
	KeepUntil string `json:"keepUntil,omitempty"`
	// Unpaused: another booking replaced this one, so a row a person holds paused stays, and a CP that
	// cannot say whether it is paused is asked again, also once the session is gone: nothing else lets
	// go of such a row, and by then it may be a schedule of another use. The id is refused for replacedCancelKeep after
	// the confirmed delete as well: the CP may have taken the row for delivery before.
	Unpaused bool `json:"unpaused,omitempty"`
	// KeepPaused: the sweep gave the booking up (cancelUnlessPaused), so a row a person holds paused or
	// has made into another schedule stays. Against a CP that cannot say, it is deleted (dropLeavingPaused). The end of the session
	// takes the condition away (cancelsLeavingPaused, sessionGone).
	KeepPaused bool `json:"keepPaused,omitempty"`
	// Edited: settled (Done) by a row that is no longer the session's resume, which stays. The booking
	// is over all the same, so a rollback books again, and a fire of it from before the edit is
	// refused. The person's own deliveries say that they are none (refuseScheduledResume).
	Edited bool `json:"edited,omitempty"`
}

// leavesPaused: the cancellation is settled by a row a person holds paused, which stays.
func (c rateLimitScheduleCleanup) leavesPaused() bool { return c.KeepPaused || c.Unpaused }

// end is how a settled (Done) cancellation ended.
func (c rateLimitScheduleCleanup) end() cancelEnd {
	if c.Edited {
		return cancelEdited
	}
	return cancelTried
}

// rateLimitCleanups holds every pending cancellation in one file, keyed by schedule id, or by the op
// of a booking whose id is not known (bookingOpKey). One file
// rather than one per id: the id is the CP's, and nothing promises it is a safe file name.
var rateLimitCleanups = fstore.JSON[map[string]rateLimitScheduleCleanup](paths.AgentStateDir, "session-rate-limit-cleanup", ".json")

const rateLimitCleanupKey = "pending"

// rateLimitCleanupMu serializes the read-modify-write of the file, and keeps two sweeps from
// deleting the same id at once.
var rateLimitCleanupMu sync.Mutex

// cancelRateLimitSchedule cancels the booking id of session name. The id is recorded before the
// CP is called and dropped only once the CP confirms, so an Agent that stops at any point in
// between leaves it where the sweep retries it. An error means the record could not be written:
// the delete is still attempted, but a failure of that one is then lost, and a caller that is
// about to forget the id must not.
//
// It deletes a row a person paused as well, for a session that is going away, but not one they made
// into another schedule (endSessionBooking), which no cancellation takes. The sweep, which gives up a booking of a session that
// stays, uses cancelUnlessPaused.
func cancelRateLimitSchedule(name, id string) error {
	_, err := cancelBooking(name, id, false)
	return err
}

// cancelUnlessPaused is cancelRateLimitSchedule that leaves a row a person holds paused. nil means the
// caller lets go of the id, also when the row stays: it is the person's then, also when they resume it
// before the caller could write that down (leftPaused).
func cancelUnlessPaused(name, id string) error {
	_, err := cancelBooking(name, id, true)
	return err
}

// cancelBooking is the two above. end is how the cancellation ended, also when err says that it could
// not be recorded.
func cancelBooking(name, id string, keepPaused bool) (end cancelEnd, err error) {
	if id == "" {
		return cancelTried, nil
	}
	record := recordRateLimitCancel
	if keepPaused {
		record = recordCancelUnlessPaused
	}
	if err := record(name, id); err != nil {
		log.Printf("rate-limit: could not record the cancellation of %s (%s): %v", id, name, err)
		var derr error
		if keepPaused {
			// An edited row is an error still, as a deleted one is: a fire of the booking may be under way,
			// and the id the caller keeps (MovedFrom) is what refuses it, also after an Agent restart.
			if end, derr = dropLeavingPaused(name, id, true); end == cancelPaused {
				return end, nil
			}
		} else if edited, eerr := dropBooking(name, id); edited {
			end = cancelEdited
		} else {
			derr = eerr
		}
		if derr != nil {
			log.Printf("rate-limit: could not cancel the schedule %s of %s either: %v", id, name, derr)
		}
		return end, err
	}
	return finishRateLimitCancel(id), nil
}

// replacedCancelKeep is how long a replaced booking stays refused after its delete is confirmed, as
// long as an archived session's.
const replacedCancelKeep = archiveCancelKeep

// cancelReplacedRateLimitSchedule cancels a booking another one replaced (MovedFrom). Unlike
// cancelRateLimitSchedule it leaves a row that a person paused in the meantime as well, and keeps refusing a
// delivery that was already under way. When the ledger cannot be written the row is still cancelled
// if the CP answers, and its id refused from memory. An error means it was neither recorded nor
// cancelled: the caller keeps MovedFrom, which refuses the id as well (refuseCancelledResume).
func cancelReplacedRateLimitSchedule(name, id string) error {
	if err := recordReplacedCancel(name, id); err != nil {
		log.Printf("rate-limit: could not record the cancellation of %s (%s): %v", id, name, err)
		end, derr := dropLeavingPaused(name, id, false)
		if derr == nil && end != cancelPaused {
			refuseInMemory(id, replacedCancelKeep) // a delivery may be under way, as below
		}
		return derr
	}
	finishRateLimitCancel(id)
	return nil
}

// dropLeavingPaused deletes the row id of session name, which goes on, unless a person holds it paused
// (cancelPaused) or has made it into another schedule (cancelEdited). Both settle the cancellation too,
// and a paused row is remembered (leftPaused). The CP decides that in the delete itself.
//
// A CP from before that route is asked for the row's state first. When it cannot say (it has no
// outcome route either, or answers with an error), orElseDelete decides: true deletes the row, for one
// that would otherwise type "continue" into work that is over; false keeps it, as an error to retry.
// What the row has become it cannot be asked.
func dropLeavingPaused(name, id string, orElseDelete bool) (end cancelEnd, err error) {
	if isLeftPaused(id) {
		return cancelPaused, nil
	}
	end, err = dropUnpausedRateLimitSchedule(name, id)
	if errors.Is(err, errNoConditionalDelete) {
		o := readRateLimitOutcome(id, rateLimitOutcomeBudget)
		switch {
		case o == outcomePaused:
			end, err = cancelPaused, nil
		case o.answered() || orElseDelete:
			err = dropRateLimitSchedule(id)
		default:
			err = fmt.Errorf("the Control Plane did not say whether the schedule is paused (%q)", o)
		}
	}
	switch end {
	case cancelPaused:
		leaveToPerson(id)
	case cancelEdited:
		logEditedAway(name, id)
	}
	return end, err
}

func logEditedAway(name, id string) {
	log.Printf("rate-limit: the schedule %s is not the usage-limit resume of %s any more, so it is left alone", id, name)
}

// endSessionBooking deletes the row id of a session that goes away or changes route, paused or not,
// as long as it is still that session's usage-limit resume. The CP decides that in the delete itself.
// edited: it is a schedule of another use by now, so it stays.
//
// A CP from before that route deletes the row whatever it has become: it cannot be asked.
func endSessionBooking(name, id string) (edited bool, err error) {
	edited, err = dropSessionResume(name, id)
	if errors.Is(err, errNoConditionalDelete) {
		return false, dropRateLimitSchedule(id)
	}
	if edited {
		logEditedAway(name, id)
	}
	return edited, err
}

func recordReplacedCancel(name, id string) error {
	return recordSweepCancel(id, rateLimitScheduleCleanup{Session: name, Unpaused: true})
}

func recordCancelUnlessPaused(name, id string) error {
	return recordSweepCancel(id, rateLimitScheduleCleanup{Session: name, KeepPaused: true})
}

// recordSweepCancel notes id as c, unless its cancellation is on record already.
func recordSweepCancel(id string, c rateLimitScheduleCleanup) error {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, err := readRateLimitCleanupsForWrite()
	if err != nil {
		return err
	}
	if _, had := all[id]; had {
		return nil
	}
	c.Since = time.Now().Format(time.RFC3339)
	all[id] = c
	return rateLimitCleanups.Write(rateLimitCleanupKey, all)
}

// recordRateLimitCancel durably notes that id is to be cancelled.
func recordRateLimitCancel(name, id string) error { return recordRateLimitCancelKeep(name, id, 0) }

// recordRateLimitCancelKeep is recordRateLimitCancel that also keeps the id on record for keep
// beyond the episode naming it, in the same checked write: a retention written separately could
// fail alone and leave a cancellation the sweep forgets as soon as a rollback rebooks.
func recordRateLimitCancelKeep(name, id string, keep time.Duration) error {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	return recordRateLimitCancelKeepLocked(name, id, keep)
}

// recordRateLimitCancelsKeep is recordRateLimitCancelKeep for several ids in one write: all of them are
// on record, or none.
func recordRateLimitCancelsKeep(name string, ids []string, keep time.Duration) error {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	return recordRateLimitCancelsLocked(name, ids, keep)
}

// readRateLimitCleanupsForWrite reads the ledger a record is about to rewrite. Only a ledger the
// file system says does not exist, or one that holds JSON null, is empty: one that exists but
// cannot be read is an error, since rewriting it would drop every cancellation already on it.
// The caller holds rateLimitCleanupMu.
func readRateLimitCleanupsForWrite() (map[string]rateLimitScheduleCleanup, error) {
	all, ok := rateLimitCleanups.Read(rateLimitCleanupKey)
	if !ok {
		if _, err := os.Lstat(rateLimitCleanups.Path(rateLimitCleanupKey)); !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the cancellation ledger cannot be read: %v", err)
		}
	}
	if all == nil {
		all = map[string]rateLimitScheduleCleanup{}
	}
	return all, nil
}

// recordRateLimitCancelsLocked records every id of name for cancellation, kept for keep, in one
// read-modify-write with rateLimitCleanupMu held.
func recordRateLimitCancelsLocked(name string, ids []string, keep time.Duration) error {
	all, err := readRateLimitCleanupsForWrite()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, id := range ids {
		c, had := all[id]
		if !had {
			c = rateLimitScheduleCleanup{Session: name, Since: now.Format(time.RFC3339)}
		}
		c.KeepPaused, c.Unpaused = false, false
		c.KeepUntil = now.Add(keep).Format(time.RFC3339)
		all[id] = c
	}
	return rateLimitCleanups.Write(rateLimitCleanupKey, all)
}

// cancelsLeavingPaused lists the ids of name that the sweep gave up (KeepPaused) and whose cancellation
// is still pending. The episode let go of them when they were recorded, so whoever ends the session's
// bookings whatever their state (archive, retire, move, route switch) finds them here. Not among them
// are a row a newer booking replaced (Unpaused) and one already left to a person: a person may have
// made a schedule of another use of it by now (an edit keeps the id).
//
// It takes no lock: the sweep can hold rateLimitCleanupMu across a delete, and a caller with a budget
// must not wait for it. An id the sweep settles meanwhile is cancelled once more: the caller's decision
// stands. One it settles just before the read is covered by settleAndSaveCancel.
func cancelsLeavingPaused(name string) []string {
	var ids []string
	all, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	for id, c := range all {
		if c.Session == name && c.KeepPaused && !c.Done && !isLeftPaused(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// recordRateLimitCancelKeepLocked is recordRateLimitCancelKeep with rateLimitCleanupMu held.
func recordRateLimitCancelKeepLocked(name, id string, keep time.Duration) error {
	all, err := readRateLimitCleanupsForWrite()
	if err != nil {
		return err
	}
	c, ok := all[id]
	if !ok {
		c = rateLimitScheduleCleanup{Session: name, Since: time.Now().Format(time.RFC3339)}
	}
	// The session goes away or changes route, and its row with it, paused or not.
	c.KeepPaused, c.Unpaused = false, false
	if keep > 0 {
		c.KeepUntil = time.Now().Add(keep).Format(time.RFC3339)
	}
	all[id] = c
	return rateLimitCleanups.Write(rateLimitCleanupKey, all)
}

// cancelEnd is how one try to settle a cancellation ended, where the ledger alone does not tell: an
// entry can be off it as soon as it is settled.
type cancelEnd int

const (
	cancelTried  cancelEnd = iota // the row is gone, or the cancellation stays on the ledger to be retried
	cancelPaused                  // the row stays: the CP has just said that a person holds it paused
	cancelEdited                  // the row stays: it is not the session's resume any more
)

// finishRateLimitCancel deletes a recorded id at the CP and forgets it once confirmed.
func finishRateLimitCancel(id string) (end cancelEnd) {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, ok := rateLimitCleanups.Read(rateLimitCleanupKey)
	if !ok {
		return cancelTried
	}
	c, ok := all[id]
	if !ok {
		return cancelTried
	}
	end = settleAndSaveCancel(all, id, c)
	writeRateLimitCleanups(all)
	return end
}

// settleAndSaveCancel is settleRateLimitCancel for a session that may be going away at the same time. A
// row left to a person is written down at once, and the session looked at once more after that: one
// that is gone by then takes the row with it. Whoever ended the session before the write either still
// read the id on the ledger (cancelsLeavingPaused) or is seen here. The caller writes all, with
// rateLimitCleanupMu held throughout.
func settleAndSaveCancel(all map[string]rateLimitScheduleCleanup, id string, c rateLimitScheduleCleanup) (end cancelEnd) {
	if end = settleRateLimitCancel(all, id, c); end != cancelPaused {
		return end
	}
	writeRateLimitCleanups(all)
	if c.KeepPaused && sessionGone(c.Session) {
		c.KeepPaused = false
		return settleRateLimitCancel(all, id, c)
	}
	return end
}

// settleRateLimitCancel tries one delete and updates all in place. After cancelPaused the cancellation
// is off all.
func settleRateLimitCancel(all map[string]rateLimitScheduleCleanup, id string, c rateLimitScheduleCleanup) cancelEnd {
	if strings.HasPrefix(id, bookingOpPrefix) {
		return settleOpCancel(all, id, c)
	}
	if c.Done {
		forgetIfEpisodeLetGo(all, id, c)
		return c.end()
	}
	if c.leavesPaused() && isLeftPaused(id) {
		delete(all, id) // settled before, and the write that said so failed: whatever the row is now, it stays
		return cancelTried
	}
	var err error
	if c.Unpaused || c.KeepPaused && !sessionGone(c.Session) {
		var end cancelEnd
		if end, err = dropLeavingPaused(c.Session, id, c.KeepPaused); end == cancelPaused {
			delete(all, id) // the row is the person's: they may resume it, and its delivery is not refused
			return cancelPaused
		}
		c.Edited = end == cancelEdited
	} else {
		c.Edited, err = endSessionBooking(c.Session, id)
	}
	if err != nil {
		c.Tries++
		c.LastErr = err.Error()
		all[id] = c
		log.Printf("rate-limit: could not cancel the schedule %s of %s, keeping it to retry: %v", id, c.Session, err)
		return cancelTried
	}
	if c.Tries > 0 && !c.Edited {
		log.Printf("rate-limit: cancelled the schedule %s of %s after %d failed attempt(s)", id, c.Session, c.Tries)
	}
	if c.Unpaused {
		c.KeepUntil = time.Now().Add(replacedCancelKeep).Format(time.RFC3339)
	}
	c.Done, c.LastErr = true, ""
	all[id] = c
	forgetIfEpisodeLetGo(all, id, c)
	return c.end()
}

// leftPaused holds, by id, until when a cancellation settled by leaving a paused row stays settled
// whatever the ledger or the episode on disk says. The person may resume the row at any time, and a
// write that failed right after the CP's answer would otherwise have the next sweep delete it, or its
// delivery refused.
var leftPaused sync.Map

func leaveToPerson(id string) {
	log.Printf("rate-limit: the schedule %s is paused by a person, so it is left alone", id)
	leftPaused.Store(id, time.Now().Add(replacedCancelKeep))
}

func isLeftPaused(id string) bool {
	v, ok := leftPaused.Load(id)
	return ok && time.Now().Before(v.(time.Time))
}

// sessionGone reports that a cancellation's session takes no resume any more (deleted, archived,
// retired or moved away), so a row the sweep gave up goes paused or not. That covers a cancellation still pending
// when the session went and that could not be put on record (cancelsLeavingPaused). An unreadable
// meta says nothing.
func sessionGone(name string) bool {
	m, state := session.ReadMetaState(name)
	switch state {
	case session.MetaAbsent:
		return true
	case session.MetaUnreadable:
		return false
	}
	return isRetired(m) || m.MovedTo != "" || (m.Archived && !shelvedProvisionally(name))
}

// forgetIfEpisodeLetGo drops a confirmed id once its session's episode no longer names it.
func forgetIfEpisodeLetGo(all map[string]rateLimitScheduleCleanup, id string, c rateLimitScheduleCleanup) {
	if st, ok := RateLimitStates.Read(c.Session); ok && st.ScheduleID == id {
		return
	}
	if t, err := time.Parse(time.RFC3339, c.KeepUntil); err == nil && time.Now().Before(t) {
		return
	}
	delete(all, id)
}

func writeRateLimitCleanups(all map[string]rateLimitScheduleCleanup) {
	if err := saveRateLimitCleanups(all); err != nil {
		log.Printf("rate-limit: could not update the pending cancellations: %v", err)
	}
}

func saveRateLimitCleanups(all map[string]rateLimitScheduleCleanup) error {
	if len(all) == 0 {
		return rateLimitCleanups.Delete(rateLimitCleanupKey)
	}
	return rateLimitCleanups.Write(rateLimitCleanupKey, all)
}

// retryRateLimitScheduleCleanups retries every pending cancellation once.
func retryRateLimitScheduleCleanups() {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, ok := rateLimitCleanups.Read(rateLimitCleanupKey)
	if !ok || len(all) == 0 {
		return
	}
	for _, id := range slices.Collect(maps.Keys(all)) {
		if c, ok := all[id]; ok { // an op settled before it can have taken the row off
			settleAndSaveCancel(all, id, c)
		}
	}
	writeRateLimitCleanups(all)
}

// pendingRateLimitCleanups lists the ids still waiting for a confirmed cancellation.
func pendingRateLimitCleanups() map[string]rateLimitScheduleCleanup {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	for id, c := range all {
		if c.Done {
			delete(all, id)
		}
	}
	return all
}

// rateLimitCancelRecorded reports whether id was ever recorded for cancellation and not yet
// forgotten — pending or confirmed — or, its record having failed, is refused in memory
// (refuseInMemory). Either way the booking is not one to keep.
func rateLimitCancelRecorded(id string) bool {
	if refusedInMemory(id) {
		return true
	}
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	return cancelStands(all, id)
}

// cancelStands reports whether all holds a cancellation of id that was not settled by leaving the row
// to a person (one a failed write left behind).
func cancelStands(all map[string]rateLimitScheduleCleanup, id string) bool {
	c, ok := all[id]
	return ok && (c.Done || !c.leavesPaused() || !isLeftPaused(id))
}

// takeUpBooking reports whether an episode may hold id, a row the CP answered a booking with: not one
// whose cancellation stands. A row that was left to a person can be cancelled again from here on, so
// what a failed write left of its settled cancellation has to go first: it would otherwise cancel the
// new booking. While the ledger cannot be read or written the row is not taken up, and it stays the
// person's.
func takeUpBooking(id string) bool {
	if refusedInMemory(id) {
		return false
	}
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, _, err := rateLimitCleanups.Load(rateLimitCleanupKey)
	if cancelStands(all, id) {
		return false
	}
	if !isLeftPaused(id) {
		return true
	}
	if _, stale := all[id]; err == nil && stale {
		delete(all, id)
		err = saveRateLimitCleanups(all)
	}
	if err != nil {
		log.Printf("rate-limit: could not forget the settled cancellation of %s: %v", id, err)
		return false
	}
	leftPaused.Delete(id)
	return true
}
