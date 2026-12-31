package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
)

// Steering reports whether one selected report is awaiting a runtime response.
func (q *TurnQueue) Steering() bool { return q.steering != "" }

var (
	ErrQueuedSteerUnavailable = errors.New("the active turn can no longer accept this queued report")
	ErrNotChildReport         = errors.New("the queued input is not a child report")
	ErrQueuedReportDeclined   = errors.New("Codex declined the report and the report could not return to the queue")
)

// QueuedReportSteerer delivers an existing report to the exact turn named by the caller.
type QueuedReportSteerer interface {
	SteerQueuedReport(id, turnID string) (accepted bool, err error)
}

// DeclinedReportRequeuer restores a report after a definite refusal left it parked.
type DeclinedReportRequeuer interface {
	RequeueDeclinedReport(id string) error
}

// The suffix is JSON whitespace so older Agents can still read the parked token.
// Appending it needs no directory write permission, unlike restoring the queue entry.
const steerDeclinedSuffix = "\n\t\n"

func steerWasDeclined(data []byte) bool {
	return bytes.HasSuffix(data, []byte(steerDeclinedSuffix))
}

func markSteerDeclined(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(steerDeclinedSuffix)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// ReserveSteer parks the durable queue token before any bytes go out. The pump and queue
// edits cannot claim it while the runtime's answer is pending. A restart sees the parked
// token as unconfirmed, so it cannot replay an accepted report whose reply was lost.
func (q *TurnQueue) ReserveSteer(id string, eligible func(TurnInput) bool) (TurnInput, error) {
	if q.Steering() {
		return TurnInput{}, ErrQueuedSteerUnavailable
	}
	if q.head != nil && q.head.ID() == id {
		return TurnInput{}, ErrAlreadyStarted
	}
	for _, in := range q.queue {
		if in.ClientMessageID != id {
			continue
		}
		if !eligible(in) {
			return TurnInput{}, ErrNotChildReport
		}
		if !in.onDisk || q.heldBack(in) {
			return TurnInput{}, ErrQueuedSteerUnavailable
		}
		path := heldFile(q.name, id)
		if err := reserveSteerFile(path); err != nil {
			if os.IsNotExist(err) {
				q.dropQueued(id)
				q.maybeEndEpisode()
				return TurnInput{}, ErrNotQueued
			}
			return TurnInput{}, err
		}
		q.steering = id
		return in, nil
	}
	return TurnInput{}, ErrNotQueued
}

func reserveSteerFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Requeuing renames the original token. Clear its old outcome before parking
	// it again, so a crash during the next attempt leaves an unconfirmed report.
	if steerWasDeclined(data) {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		err = f.Truncate(int64(len(data) - len(steerDeclinedSuffix)))
		if err == nil {
			err = f.Sync()
		}
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return os.Rename(path, path+unconfirmedSteerExt)
}

// FinishSteer restores a refused report in place, keeps an ambiguous handoff parked, and
// retires an acknowledged handoff. The rest of the queue can drain in each case.
func (q *TurnQueue) FinishSteer(id string, accepted, refused bool) error {
	return q.finishSteer(id, accepted, refused, os.Remove)
}

func (q *TurnQueue) finishSteer(id string, accepted, refused bool, remove func(string) error) error {
	path := heldFile(q.name, id)
	parked := path + unconfirmedSteerExt
	q.steering = ""
	if refused {
		// A crash before the rename finishes must leave a recoverable refusal.
		markErr := markSteerDeclined(parked)
		if err := os.Rename(parked, path); err != nil {
			q.dropQueued(id)
			q.maybeEndEpisode()
			if markErr != nil && !os.IsNotExist(markErr) {
				if q.steerDeclined == nil {
					q.steerDeclined = make(map[string]bool)
				}
				q.steerDeclined[id] = true
			}
			return errors.Join(ErrQueuedReportDeclined, err, markErr)
		}
		return nil
	}
	q.dropQueued(id)
	q.maybeEndEpisode()
	if !accepted {
		return nil
	}

	err := remove(parked)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	// If deletion fails, retire the token outside the delivery and display paths.
	// The existing temp-file sweep can remove the retained copy.
	retired := filepath.Join(filepath.Dir(parked), ".tmp-steered-"+filepath.Base(parked))
	if moveErr := os.Rename(parked, retired); moveErr != nil && !os.IsNotExist(moveErr) {
		return errors.Join(err, moveErr)
	}
	log.Printf("held peer message: remove acknowledged steer: %v", err)
	return nil
}

// ParkedSteers are preserved outside the drain path until the member acts on them.
func (q *TurnQueue) ParkedSteers() []QueueItem {
	var items []QueueItem
	for _, hp := range loadSpoolFiles(heldSubdir, q.name, unconfirmedSteerExt) {
		if hp.ID != q.steering {
			state := EntryUnconfirmed
			if hp.declined || q.steerDeclined[hp.ID] {
				state = EntryDeclined
			}
			items = append(items, itemOf(restoredInput(hp), state))
		}
	}
	return items
}

// RemoveParkedSteer removes a parked copy without sending it again. A path lookup
// keeps stale removal requests scoped to a single entry, even after a restart.
func (q *TurnQueue) RemoveParkedSteer(id string) (QueueItem, error) {
	path, hp, err := q.readParkedSteer(id)
	if err != nil {
		return QueueItem{}, err
	}
	if err := os.Remove(path); err != nil {
		return QueueItem{}, err
	}
	delete(q.steerDeclined, id)
	return itemOf(restoredInput(hp), ""), nil
}

// RequeueDeclinedSteer puts the original input back into ordinary delivery.
func (q *TurnQueue) RequeueDeclinedSteer(id string) error {
	parked, hp, err := q.readParkedSteer(id)
	if err != nil {
		return err
	}
	if !(hp.declined || q.steerDeclined[id]) {
		return ErrNotQueued
	}
	path := heldFile(q.name, id)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return errors.New("the destination already contains a queue token")
	}
	if err := os.Rename(parked, path); err != nil {
		return err
	}
	delete(q.steerDeclined, id)
	q.acceptRestored(restoredInput(hp))
	return nil
}

func (q *TurnQueue) readParkedSteer(id string) (string, heldPeer, error) {
	if id == q.steering {
		return "", heldPeer{}, ErrAlreadyStarted
	}
	path := heldFile(q.name, id) + unconfirmedSteerExt
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", heldPeer{}, ErrNotQueued
	}
	if err != nil {
		return "", heldPeer{}, err
	}
	var hp heldPeer
	if err := json.Unmarshal(data, &hp); err != nil {
		return "", heldPeer{}, err
	}
	if hp.ID != id {
		return "", heldPeer{}, ErrNotQueued
	}
	hp.declined = steerWasDeclined(data)
	return path, hp, nil
}
