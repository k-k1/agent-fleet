package agents

import (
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
)

// QueuedReportSteerer delivers an existing report to the exact turn named by the caller.
type QueuedReportSteerer interface {
	SteerQueuedReport(id, turnID string) (accepted bool, err error)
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
		if !in.onDisk {
			return TurnInput{}, ErrQueuedSteerUnavailable
		}
		path := heldFile(q.name, id)
		if err := os.Rename(path, path+unconfirmedSteerExt); err != nil {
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
		if err := os.Rename(parked, path); err != nil {
			q.dropQueued(id)
			return err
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

// UnconfirmedSteers are preserved outside the drain path. A member can remove a report
// after checking the transcript for the original delivery.
func (q *TurnQueue) UnconfirmedSteers() []QueueItem {
	var items []QueueItem
	for _, hp := range loadSpoolFiles(heldSubdir, q.name, unconfirmedSteerExt) {
		if hp.ID != q.steering {
			items = append(items, itemOf(restoredInput(hp), EntryUnconfirmed))
		}
	}
	return items
}

// RemoveUnconfirmedSteer removes a parked copy without sending it again. A path lookup
// keeps stale removal requests scoped to a single entry, even after a restart.
func (q *TurnQueue) RemoveUnconfirmedSteer(id string) (QueueItem, error) {
	if id == q.steering {
		return QueueItem{}, ErrAlreadyStarted
	}
	path := heldFile(q.name, id) + unconfirmedSteerExt
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return QueueItem{}, ErrNotQueued
	}
	if err != nil {
		return QueueItem{}, err
	}
	var hp heldPeer
	if err := json.Unmarshal(data, &hp); err != nil {
		return QueueItem{}, err
	}
	if err := os.Remove(path); err != nil {
		return QueueItem{}, err
	}
	return itemOf(restoredInput(hp), ""), nil
}
