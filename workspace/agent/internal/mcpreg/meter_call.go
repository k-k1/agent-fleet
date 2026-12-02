package mcpreg

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

// The relay's side of the counter (ADR 0149 decision 2): what one POST does to it on its way
// upstream. Only the first attempt is observed; every later attempt of the same call (the relay's
// own retry after a 401, the confirmation loop's retries) shares what the first one counted.

// The first attempt's write, decided once: written and expired exclude each other, so the deadline
// can never cut a request that has been written, nor a written request outlive a deadline that
// already fired.
const (
	writePending  int32 = iota
	writeDone           // the transport wrote the whole request
	writeExpired        // the deadline came first
	writeFinished       // the attempt ended (an answer or an error) before either
)

// meterCall is one relayed POST that the counter has to see: a tool call (toolCall), one the relay
// could not sort (unclassifiable), or a tool call it could not sort (both).
type meterCall struct {
	def, origin, tool string
	toolCall          bool
	unclassifiable    bool

	begun   bool
	gotConn atomic.Bool
	write   atomic.Int32
	counted sync.Once
}

func newMeterCall(def ServerDef, tool string, toolCall, unclassifiable bool) *meterCall {
	return &meterCall{def: def.ID, origin: def.Origin, tool: tool, toolCall: toolCall, unclassifiable: unclassifiable}
}

func (c *meterCall) deadlineHit() bool { return c != nil && c.write.Load() == writeExpired }

var relayStopping = &relayProblem{http.StatusServiceUnavailable, "the relay is stopping; try again"}

// firstAttempt prepares the first attempt: for a tool call it takes the reservation, records it as
// writing, and bounds the time until the request is written. It returns the context to send with
// and what to call with the attempt's outcome (nil when there is nothing to settle). A call that
// cannot be metered because the relay is stopping is not sent. Any attempt after the first gets
// ctx back unchanged.
func (c *meterCall) firstAttempt(ctx context.Context) (context.Context, func(*http.Response, error), *relayProblem) {
	if c == nil || c.begun {
		return ctx, nil, nil
	}
	c.begun = true
	m := meterCur.Load()
	if m == nil {
		return ctx, nil, relayStopping
	}
	trace := &httptrace.ClientTrace{
		// No byte of the request reaches the wire before a connection is had, through a proxy too.
		GotConn: func(httptrace.GotConnInfo) {
			c.gotConn.Store(true)
			if c.unclassifiable {
				c.counted.Do(func() { m.unclassifiable(c.def, c.origin) })
			}
		},
	}
	if !c.toolCall {
		return httptrace.WithClientTrace(ctx, trace), nil, nil
	}
	taken := time.Now()
	resv, ok := m.reserveWriting(c.def, c.origin)
	if !ok {
		return ctx, nil, relayStopping
	}
	cctx, cancel := context.WithCancel(ctx)
	// From the moment the reservation was taken, its persisting included.
	timer := time.AfterFunc(max(0, meterWriteDeadline-time.Since(taken)), func() {
		if c.write.CompareAndSwap(writePending, writeExpired) {
			cancel()
		}
	})
	// net/http reports WroteRequest after the request's last flush to the connection. A write that
	// failed is not one: the transport may still send the request on a new connection.
	trace.WroteRequest = func(i httptrace.WroteRequestInfo) {
		// The timer is left to fire: the state decided here is what makes it a no-op.
		if i.Err == nil && c.write.CompareAndSwap(writePending, writeDone) {
			m.settle(resv, true, false)
		}
	}
	done := func(_ *http.Response, err error) {
		timer.Stop()
		c.write.CompareAndSwap(writePending, writeFinished)
		switch {
		case c.write.Load() == writeDone:
			// Settled as sent when it was written.
		case err == nil:
			// An answer came before the request was reported written: it was sent.
			m.settle(resv, true, false)
		case !c.gotConn.Load():
			m.settle(resv, false, false)
		default:
			m.settle(resv, false, true)
		}
		if err != nil {
			cancel()
		}
	}
	return httptrace.WithClientTrace(cctx, trace), done, nil
}
