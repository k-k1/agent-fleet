package msp

import (
	"errors"
	"runtime"
	"testing"
	"time"
)

// A refusal that was received before the deadline stays a refusal when the timer is ready too:
// select picks among ready cases at random, so without collecting the answer first this fails
// about half the runs.
func TestAwaitAckPrefersAReceivedAnswerOverAReadyTimer(t *testing.T) {
	refusal := &Error{Code: ErrCodeApprovalNotFound, Message: "refused"}
	for range 200 {
		c := NewClientForTest()
		ch := make(chan rpcResult, 1)
		ch <- rpcResult{err: refusal}
		timer := make(chan time.Time, 1)
		timer <- time.Now()

		_, err := c.awaitAck(7, "turn/start", ch, timer)
		if !errors.Is(err, refusal) || errors.Is(err, ErrAckLost) {
			t.Fatalf("err = %v, want the refusal and not ErrAckLost", err)
		}
	}
}

// With nothing received, the ready timer is a lost acknowledgement.
func TestAwaitAckTimerWithNoAnswerIsAckLost(t *testing.T) {
	c := NewClientForTest()
	ch := make(chan rpcResult, 1)
	c.pending[7] = ch
	timer := make(chan time.Time, 1)
	timer <- time.Now()
	_, err := c.awaitAck(7, "turn/start", ch, timer)
	if !errors.Is(err, ErrAckLost) {
		t.Fatalf("err = %v, want ErrAckLost", err)
	}
}

// NewClientForTest is a Client with no connection: just the maps awaitAck touches.
func NewClientForTest() *Client {
	return &Client{pending: map[int64]chan rpcResult{}, closed: make(chan struct{})}
}

// Whenever the pending entry is gone, the answer is already in its channel: deliver publishes
// both under one lock. A waiter whose timer fired relies on it (awaitAck), because it removes the
// entry itself and then looks at the channel. The observer takes the same lock in a loop, so an
// answer published after the unlock shows up as an empty channel with the entry gone.
func TestDeliverPublishesTheAnswerWithTheEntryRemoval(t *testing.T) {
	for i := range 3000 {
		c := NewClientForTest()
		ch := make(chan rpcResult, 1)
		const id = 9
		c.pending[id] = ch
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.deliver([]byte("9"), nil, &Error{Code: ErrCodeApprovalNotFound, Message: "refused"})
		}()
		for finished := false; !finished; {
			c.mu.Lock()
			_, present := c.pending[id]
			empty := len(ch) == 0
			c.mu.Unlock()
			if !present && empty {
				t.Fatalf("iteration %d: the entry was removed before its answer was published", i)
			}
			select {
			case <-done:
				finished = true
			default:
				runtime.Gosched() // on one CPU the spinning observer would starve deliver
			}
		}
		if len(ch) != 1 {
			t.Fatalf("iteration %d: the answer was never published", i)
		}
	}
}
