package mcpreg

import (
	"context"
	"encoding/json"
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
	m                       *meterStore
	def, origin, name, tool string
	toolCall                bool
	unclassifiable          bool
	// hint is the daily limit of the definition the relay resolved (meterStore.limitLocked).
	hint int64
	// id is the tool call's JSON-RPC id, for the result a daily limit answers it with.
	id json.RawMessage
	// unsortable is how an unclassifiable POST is refused on a limited definition.
	unsortable *relayProblem

	begun   bool
	gotConn atomic.Bool
	write   atomic.Int32
	counted sync.Once
}

// newMeterCall meters into m, the store of the relay that serves the call. id is the tool call's
// JSON-RPC id; body and h are what is sent, which tell how an unclassifiable one is refused.
func newMeterCall(m *meterStore, def ServerDef, tool string, toolCall bool, id json.RawMessage, h http.Header, body []byte) *meterCall {
	c := &meterCall{m: m, def: def.ID, origin: def.Origin, name: def.Name, tool: tool, toolCall: toolCall, unclassifiable: !toolCall, id: id, hint: def.DailyCallLimit}
	if c.unclassifiable {
		c.unsortable = unsortableProblem(h, body)
	}
	return c
}

// unsortableProblem is how a limited definition refuses a POST the relay could not sort (ADR 0149
// decision 5): it may carry a tool call the limit would not see.
func unsortableProblem(h http.Header, body []byte) *relayProblem {
	switch {
	case contentEncoded(h):
		return &relayProblem{status: http.StatusUnsupportedMediaType, msg: "this MCP server has a daily call limit, and the relay cannot count a compressed request; send it uncompressed"}
	case firstByte(body) == '[':
		return &relayProblem{status: http.StatusBadRequest, msg: "this MCP server has a daily call limit, and the relay cannot count a batch; send one message per request"}
	default:
		return &relayProblem{status: http.StatusBadRequest, msg: "this MCP server has a daily call limit, and the relay cannot tell whether this request is a tool call; send one plain JSON-RPC message"}
	}
}

// refusal is the problem a refused admission answers with: a tool call is answered with a complete
// tool result saying why (the agent shows it to the model), anything else with an HTTP status.
func (c *meterCall) refusal(a meterAdmission) *relayProblem {
	switch a.verdict {
	case meterSealed:
		return relayStopping
	case meterNoEntry:
		if c.unclassifiable {
			// It may carry a tool call, and has no result shape to answer one with.
			return meteringUnavailable
		}
	case meterUnsortable:
		if c.unsortable != nil {
			return c.unsortable
		}
		return unsortableProblem(nil, nil)
	}
	return &relayProblem{status: http.StatusOK, id: c.id, result: errorResult(limitText(c.name, a))}
}

func (c *meterCall) deadlineHit() bool { return c != nil && c.write.Load() == writeExpired }

var (
	relayStopping = &relayProblem{status: http.StatusServiceUnavailable, msg: "the relay is stopping; try again"}
	// meteringUnavailable refuses a POST the relay could not sort while this run's entry is not on
	// disk (meterNoEntry).
	meteringUnavailable = &relayProblem{status: http.StatusServiceUnavailable, msg: "MCP call metering is unavailable (the call counter cannot be written); try again later"}
	relayTooSlow        = &relayProblem{status: http.StatusGatewayTimeout, msg: "the MCP server could not be reached in time"}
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
		a := m.reserve(c.def, c.origin, resvUnclassifiable, c.hint)
		if a.verdict != meterAdmitted {
			return ctx, nil, c.refusal(a)
		}
		resv := a.resv
		trace.GotConn = func(httptrace.GotConnInfo) {
			c.gotConn.Store(true)
			c.counted.Do(func() { m.settleUnclassifiable(resv, true) })
		}
		done := func(*http.Response, error) {
			c.counted.Do(func() { m.settleUnclassifiable(resv, false) })
		}
		return httptrace.WithClientTrace(ctx, trace), done, nil
	}
	a := m.reserve(c.def, c.origin, resvWriting, c.hint)
	if a.verdict != meterAdmitted {
		return ctx, nil, c.refusal(a)
	}
	resv, taken := a.resv, a.taken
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
	done := func(_ *http.Response, err error) {
		timer.Stop()
		c.write.CompareAndSwap(writePending, writeFinished)
		switch {
		case err == nil:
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
