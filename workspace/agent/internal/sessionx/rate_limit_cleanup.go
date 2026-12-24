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
	"os"
	"slices"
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
	// cannot say whether it is paused is asked again. The id is refused for replacedCancelKeep after
	// the confirmed delete as well: the CP may have taken the row for delivery before.
	Unpaused bool `json:"unpaused,omitempty"`
	// KeepPaused: the sweep gave the booking up (cancelUnlessPaused), so a row a person holds paused
	// stays. Against a CP that cannot say, it is deleted (dropLeavingPaused).
	KeepPaused bool `json:"keepPaused,omitempty"`
}

// leavesPaused: the cancellation is settled by a row a person holds paused, which stays.
func (c rateLimitScheduleCleanup) leavesPaused() bool { return c.KeepPaused || c.Unpaused }

// rateLimitCleanups holds every pending cancellation in one file, keyed by schedule id. One file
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
// It deletes a row a person paused as well, for a session that is going away. The sweep, which gives
// up a booking of a session that stays, uses cancelUnlessPaused.
func cancelRateLimitSchedule(name, id string) error {
	return cancelBooking(name, id, false)
}

// cancelUnlessPaused is cancelRateLimitSchedule that leaves a row a person holds paused. nil then
// means the caller lets go of the id all the same: the row is theirs, also when they resume it
// before the caller could write that down (leftPaused).
func cancelUnlessPaused(name, id string) error {
	return cancelBooking(name, id, true)
}

func cancelBooking(name, id string, keepPaused bool) error {
	if id == "" {
		return nil
	}
	record := recordRateLimitCancel
	if keepPaused {
		record = recordCancelUnlessPaused
	}
	if err := record(name, id); err != nil {
		log.Printf("rate-limit: could not record the cancellation of %s (%s): %v", id, name, err)
		var paused bool
		var derr error
		if keepPaused {
			paused, derr = dropLeavingPaused(name, id, true)
		} else {
			derr = dropRateLimitSchedule(id)
		}
		if paused {
			return nil
		}
		if derr != nil {
			log.Printf("rate-limit: could not cancel the schedule %s of %s either: %v", id, name, derr)
		}
		return err
	}
	finishRateLimitCancel(id)
	return nil
}

// replacedCancelKeep is how long a replaced booking stays refused after its delete is confirmed, as
// long as an archived session's.
const replacedCancelKeep = archiveCancelKeep

// cancelReplacedRateLimitSchedule cancels a booking another one replaced (MovedFrom). Unlike
// cancelRateLimitSchedule it leaves a row that a person paused in the meantime, and keeps refusing a
// delivery that was already under way. When the ledger cannot be written the row is still cancelled
// if the CP answers, and its id refused from memory. An error means it was neither recorded nor
// cancelled: the caller keeps MovedFrom, which refuses the id as well (refuseCancelledResume).
func cancelReplacedRateLimitSchedule(name, id string) error {
	if err := recordReplacedCancel(name, id); err != nil {
		log.Printf("rate-limit: could not record the cancellation of %s (%s): %v", id, name, err)
		paused, derr := dropLeavingPaused(name, id, false)
		if derr == nil && !paused {
			refuseInMemory(id, replacedCancelKeep) // a delivery may be under way, as below
		}
		return derr
	}
	finishRateLimitCancel(id)
	return nil
}

// dropLeavingPaused deletes the row id of session name unless a person holds it paused, which settles
// the cancellation too: paused is then remembered (leftPaused). The CP decides that in the delete
// itself.
//
// A CP from before that route is asked for the row's state first. When it cannot say (it has no
// outcome route either, or answers with an error), orElseDelete decides: true deletes the row, for one
// that would otherwise type "continue" into work that is over; false keeps it, as an error to retry.
func dropLeavingPaused(name, id string, orElseDelete bool) (paused bool, err error) {
	if isLeftPaused(id) {
		return true, nil
	}
	paused, err = dropUnpausedRateLimitSchedule(id)
	if errors.Is(err, errNoConditionalDelete) {
		o := readRateLimitOutcome(id, rateLimitOutcomeBudget)
		switch {
		case o == outcomePaused:
			paused, err = true, nil
		case o.answered() || orElseDelete:
			err = dropRateLimitSchedule(id)
		default:
			err = fmt.Errorf("the Control Plane did not say whether the schedule is paused (%q)", o)
		}
	}
	if paused {
		leaveToPerson(name, id)
	}
	return paused, err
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
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, all); err != nil {
		return err
	}
	for _, id := range ids {
		leftPaused.Delete(id)
	}
	return nil
}

// cancelsLeavingPaused lists the ids of name whose cancellation leaves a paused row: still pending, or
// settled that way (leftPaused). The episode let go of them, so whoever ends the session's bookings
// whatever their state (archive, retire, move, route switch) finds them here. The settled ones count
// because the sweep may settle one while the session is going away.
//
// It takes no lock: the sweep can hold rateLimitCleanupMu across a delete, and a caller with a budget
// must not wait for it. The ledger is read first, since an id is in leftPaused before it leaves the
// ledger. An id that is deleted meanwhile is cancelled once more, which does no harm.
func cancelsLeavingPaused(name string) []string {
	var ids []string
	all, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	for id, c := range all {
		if c.Session == name && c.leavesPaused() && !c.Done {
			ids = append(ids, id)
		}
	}
	leftPaused.Range(func(k, v any) bool {
		if v.(leftRow).session == name {
			ids = append(ids, k.(string))
		}
		return true
	})
	slices.Sort(ids)
	return slices.Compact(ids)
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
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, all); err != nil {
		return err
	}
	leftPaused.Delete(id)
	return nil
}

// finishRateLimitCancel deletes a recorded id at the CP and forgets it once confirmed.
func finishRateLimitCancel(id string) {
	rateLimitCleanupMu.Lock()
	defer rateLimitCleanupMu.Unlock()
	all, ok := rateLimitCleanups.Read(rateLimitCleanupKey)
	if !ok {
		return
	}
	c, ok := all[id]
	if !ok {
		return
	}
	settleRateLimitCancel(all, id, c)
	writeRateLimitCleanups(all)
}

// settleRateLimitCancel tries one delete and updates all in place.
func settleRateLimitCancel(all map[string]rateLimitScheduleCleanup, id string, c rateLimitScheduleCleanup) {
	if c.Done {
		forgetIfEpisodeLetGo(all, id, c)
		return
	}
	var err error
	if c.leavesPaused() && !sessionGone(c.Session) {
		var paused bool
		if paused, err = dropLeavingPaused(c.Session, id, c.KeepPaused); paused {
			delete(all, id) // the row is the person's: they may resume it, and its delivery is not refused
			return
		}
	} else {
		err = dropRateLimitSchedule(id)
	}
	if err != nil {
		c.Tries++
		c.LastErr = err.Error()
		all[id] = c
		log.Printf("rate-limit: could not cancel the schedule %s of %s, keeping it to retry: %v", id, c.Session, err)
		return
	}
	if c.Tries > 0 {
		log.Printf("rate-limit: cancelled the schedule %s of %s after %d failed attempt(s)", id, c.Session, c.Tries)
	}
	if c.Unpaused {
		c.KeepUntil = time.Now().Add(replacedCancelKeep).Format(time.RFC3339)
	}
	c.Done, c.LastErr = true, ""
	all[id] = c
	forgetIfEpisodeLetGo(all, id, c)
}

// leftPaused holds, by id, the session of a cancellation settled by leaving a paused row, and until
// when it stays settled whatever the ledger or the episode on disk says. The person may resume the row
// at any time, and a write that failed right after the CP's answer would otherwise have the next sweep
// delete it, or its delivery refused.
//
// It ends early when an episode takes the row up again (takeUpBooking), or when the row is cancelled
// whatever its state.
var leftPaused sync.Map

type leftRow struct {
	session string
	until   time.Time
}

func leaveToPerson(name, id string) {
	log.Printf("rate-limit: the schedule %s of %s is paused by a person, so it is left alone", id, name)
	leftPaused.Store(id, leftRow{name, time.Now().Add(replacedCancelKeep)})
}

func isLeftPaused(id string) bool {
	v, ok := leftPaused.Load(id)
	return ok && time.Now().Before(v.(leftRow).until)
}

// sessionGone reports that a cancellation's session takes no resume any more (deleted, archived,
// retired or moved away), so its row goes paused or not. That covers a cancellation still pending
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
	for id, c := range all {
		settleRateLimitCancel(all, id, c)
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
