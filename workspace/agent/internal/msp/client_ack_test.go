package msp

import (
	"errors"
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
