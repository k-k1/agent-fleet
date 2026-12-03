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
//
// What the transport reports is coarse: net/http calls WroteRequest once the request is in the
// connection's buffer, before its last flush, and nothing tells when the bytes reached the wire.
// So a tool call is settled as sent only on an answer, released only when no connection was had,
// and assumed sent on any other end. Both errors lean the same way: a call is never counted low.

// The first attempt's progress, decided once: handed to the connection and expired exclude each
// other, so the deadline never cuts a request the transport has taken in full.
const (
	writePending  int32 = iota
	writeHanded         // the transport has the whole request (WroteRequest without an error)
	writeExpired        // the deadline came first
	writeFinished       // the attempt ended (an answer or an error) before either
)

// meterCall is one relayed POST the counter sees: a tool call (toolCall), or one the relay could
// not sort (unclassifiable, never a tool call).
type meterCall struct {
	m                 *meterStore
	def, origin, tool string
	toolCall          bool
	unclassifiable    bool

	begun   bool
	gotConn atomic.Bool
	write   atomic.Int32
	counted sync.Once

	// What the detail log needs (meter_log.go). The relay's handler goroutine sets these (done
	// runs on it, inside relayExchange); the row is made after it is over (finish).
	resv            meterResv
	logRow, assumed bool // counted with its record written (settle), assumed sent
	outcome         string
	declined        bool
	via, openCodeID string
	r               *http.Request // the CLI's request, on a context that outlives the handler
	attributing     bool
	callerName      string
	callerVerified  bool
	callerFound     chan struct{} // closed when the lookup has ended; nil when none was started
	// flagged: the call may be held for a confirmation, whose own lookup comes after its slot in
	// the held list (a full list refuses before anything is scanned). Such a call is attributed by
	// that lookup once it reached a hold (held), and otherwise looked up when it is over.
	flagged, held bool
}

// from takes what the detail log reads from the CLI's request: the consumer its URL names and an
// OpenCode session id.
func (c *meterCall) from(r *http.Request, body []byte, flagged bool) *meterCall {
	c.r = r.WithContext(context.WithoutCancel(r.Context()))
	c.via, c.openCodeID, c.flagged = relayVia(r), openCodeIDOf(body), flagged
	return c
}

// heldWith records that the call reached a hold, attributed as the held path found it. An empty
// name (a hold that did not look) leaves an earlier round's attribution as it is.
func (c *meterCall) heldWith(name string, verified bool) {
	if c == nil {
		return
	}
	c.held = true
	if name != "" {
		c.callerName, c.callerVerified = name, verified
	}
}

func (c *meterCall) isToolCall() bool { return c != nil && c.toolCall }

// end records how the call ended; the first outcome recorded is the one kept.
func (c *meterCall) end(outcome string) {
	if c != nil && c.outcome == "" {
		c.outcome = outcome
	}
}

// decline records that a person declined the call (or its confirmation timed out): whatever the
// server answers to the decline, the call is logged as declined.
func (c *meterCall) decline() {
	if c != nil {
		c.declined = true
	}
}

// attribute starts looking up the caller's session, once, beside the forward: the CLI's socket is
// open while the call is, and the call does not wait for the lookup. A URL that names the
// assistant or the watch engine needs none.
func (c *meterCall) attribute() {
	if c == nil || !c.toolCall || c.r == nil || c.attributing || c.via != "" || c.flagged {
		return
	}
	c.attributing = true
	c.callerFound = make(chan struct{})
	go func() {
		defer close(c.callerFound)
		c.callerName, c.callerVerified = callerSessionIn(c.r, c.openCodeID, meterAttribSlots)
	}()
}

// finish makes the call's detail row once it is over, apart from the CLI's answer: net/http ends
// an answer without a declared length only when the handler returns, so nothing here may hold
// the handler. The relay defers it so it runs on every way out, an aborted stream's panic
// included. A store that is closing takes no new row (close waits for the ones under way).
func (c *meterCall) finish() {
	if c == nil || !c.toolCall || c.m == nil {
		return
	}
	m := c.m
	m.rowsMu.Lock()
	if m.rowsClosing {
		m.rowsMu.Unlock()
		return
	}
	m.rows.Add(1)
	m.rowsMu.Unlock()
	go func() {
		defer m.rows.Done()
		c.logEnd()
	}()
}

// logEnd writes the call's detail row, when the call was counted and its count written.
func (c *meterCall) logEnd() {
	if c.callerFound != nil {
		<-c.callerFound
	}
	if !c.logRow {
		return
	}
	if c.flagged && !c.held && c.via == "" && c.r != nil {
		// The CLI's socket normally outlives its answer (a kept-alive connection); when it does
		// not, the call is logged unattributed.
		c.callerName, c.callerVerified = callerSessionIn(c.r, c.openCodeID, meterAttribSlots)
	}
	row := meterLogRow{
		Time: meterNow().UTC(), Date: c.resv.date, Def: c.def, Origin: c.origin, Tool: c.tool,
		Outcome: c.outcome, Assumed: c.assumed,
	}
	switch {
	case c.declined:
		row.Outcome = outcomeDeclined
	case row.Outcome == "":
		row.Outcome = outcomeUnknown
	}
	switch {
	case c.via != "":
		row.Caller = c.via
	case c.callerName != "":
		row.Caller, row.Session, row.Unverified = callerSessionKind, c.callerName, !c.callerVerified
	}
	c.m.logCall(row)
}

// newMeterCall meters into m, the store of the relay that serves the call.
func newMeterCall(m *meterStore, def ServerDef, tool string, toolCall bool) *meterCall {
	return &meterCall{m: m, def: def.ID, origin: def.Origin, tool: tool, toolCall: toolCall, unclassifiable: !toolCall}
}

func (c *meterCall) deadlineHit() bool { return c != nil && c.write.Load() == writeExpired }

var (
	relayStopping = &relayProblem{http.StatusServiceUnavailable, "the relay is stopping; try again"}
	relayTooSlow  = &relayProblem{http.StatusGatewayTimeout, "the MCP server could not be reached in time"}
)

// firstAttempt prepares the first attempt: it takes and persists the reservation, and for a tool
// call bounds the time until the transport has the request. It returns the context to
// send with and what to call with the attempt's outcome (nil when there is nothing to settle). A
// problem means the call is not sent: the relay is stopping, or the deadline passed while the
// reservation was being persisted. Any attempt after the first gets ctx back unchanged.
func (c *meterCall) firstAttempt(ctx context.Context) (context.Context, func(*http.Response, error), *relayProblem) {
	if c == nil || c.begun {
		return ctx, nil, nil
	}
	c.begun = true
	m := c.m
	if m == nil {
		return ctx, nil, relayStopping
	}
	trace := &httptrace.ClientTrace{
		// No byte of the request reaches the wire before a connection is had, through a proxy too.
		GotConn: func(httptrace.GotConnInfo) { c.gotConn.Store(true) },
	}
	if c.unclassifiable {
		// Reserved before it is sent, like a tool call, so a relay superseded in between leaves it
		// to the next store's recovery instead of sending it uncounted. Counting it on the
		// connection may count one whose body the server then declined: that only leans towards
		// partial.
		resv, _, ok := m.reserve(c.def, c.origin, resvUnclassifiable)
		if !ok {
			return ctx, nil, relayStopping
		}
		trace.GotConn = func(httptrace.GotConnInfo) {
			c.gotConn.Store(true)
			c.counted.Do(func() { m.settleUnclassifiable(resv, true) })
		}
		done := func(*http.Response, error) {
			c.counted.Do(func() { m.settleUnclassifiable(resv, false) })
		}
		return httptrace.WithClientTrace(ctx, trace), done, nil
	}
	resv, taken, ok := m.reserveWriting(c.def, c.origin)
	if !ok {
		return ctx, nil, relayStopping
	}
	left := meterWriteDeadline - time.Since(taken)
	if left <= 0 {
		// Decided here, before any connection is asked for: nothing was written.
		c.write.Store(writeExpired)
		m.settle(resv, false, false)
		return ctx, nil, relayTooSlow
	}
	cctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(left, func() {
		if c.write.CompareAndSwap(writePending, writeExpired) {
			cancel()
		}
	})
	// A write that failed is not handed over: the transport may still send the request on a new
	// connection, under the same deadline.
	trace.WroteRequest = func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			c.write.CompareAndSwap(writePending, writeHanded)
		}
	}
	c.resv = resv
	done := func(_ *http.Response, err error) {
		timer.Stop()
		c.write.CompareAndSwap(writePending, writeFinished)
		switch {
		case err == nil:
			c.logRow = m.settle(resv, true, false)
		case !c.gotConn.Load():
			m.settle(resv, false, false)
		default:
			c.logRow, c.assumed = m.settle(resv, false, true), true
		}
		if err != nil {
			cancel()
		}
	}
	return httptrace.WithClientTrace(cctx, trace), done, nil
}
