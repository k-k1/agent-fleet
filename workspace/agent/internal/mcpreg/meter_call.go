package mcpreg

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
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
// The deadline also bounds the last flush of an HTTP/1 request: a write still under way on its
// connection at the deadline is cut (flushBound).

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
	flush   flushBound

	// What the detail log needs (meter_log.go). The relay's handler goroutine sets these (done
	// runs on it, inside relayExchange); the row is made apart from it (finish).
	resv            meterResv
	logRow, assumed bool // counted with its record written (settle), assumed sent
	outcome         string
	declined        bool
	via, openCodeID string
	r               *http.Request // the CLI's request, on a context that outlives the handler
	lookup          *callerLookup
	callerName      string // from the held path's lookup
	callerVerified  bool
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
	if c == nil || !c.toolCall || c.m == nil || c.r == nil || c.lookup != nil || c.via != "" || c.flagged {
		return
	}
	c.lookup = c.m.startCallerLookup(c.r, c.openCodeID)
}

// finish hands the call's row to the store's worker once the call is over, when its count was
// written. Nothing here waits: net/http ends an answer without a declared length only when the
// handler returns. The relay defers it so it runs on every way out, an aborted stream's panic
// included.
func (c *meterCall) finish() {
	if c == nil || !c.toolCall || c.m == nil || !c.logRow {
		return
	}
	row := meterLogRow{
		// A copy of the bounded name: a slice of the client's would keep its whole body queued.
		Time: meterNow().UTC(), Date: c.resv.date, Def: c.def, Origin: c.origin, Tool: strings.Clone(boundToolName(c.tool)),
		Outcome: c.outcome, Assumed: c.assumed,
	}
	switch {
	case c.declined:
		row.Outcome = outcomeDeclined
	case row.Outcome == "":
		row.Outcome = outcomeUnknown
	}
	lookup := c.lookup
	switch {
	case c.via != "":
		row.Caller, lookup = c.via, nil
	case c.callerName != "":
		row.Caller, row.Session, row.Unverified = callerSessionKind, c.callerName, !c.callerVerified
	case c.flagged && !c.held && c.r != nil:
		// The CLI's socket normally outlives its answer (a kept-alive connection); when it does
		// not, the call is logged unattributed.
		lookup = c.m.startCallerLookup(c.r, c.openCodeID)
	}
	c.m.enqueueRow(rowJob{row: row, lookup: lookup})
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

func (c *meterCall) deadlineHit() bool {
	return c != nil && (c.write.Load() == writeExpired || c.flush.cut.Load())
}

// flushBound bounds the last flush of an HTTP/1 request, which the transport makes after
// WroteRequest. At the deadline, a write still under way on the attempt's connection as dialed
// (meterConn) is that flush hanging: the connection is closed, which ends the write, and the call
// is assumed sent. A write that ended before leaves nothing to do, so an answer that comes later is
// never touched, and nothing is set on a connection the transport may give to another request.
// An HTTP/2 connection is shared by other requests' streams and flushes before WroteRequest: it is
// left alone.
type flushBound struct {
	mu      sync.Mutex
	conn    *meterConn // the attempt's HTTP/1 connection as dialed; nil before one, on HTTP/2, or undialed by meteredDial
	expired bool       // the deadline passed after the request was handed over
	over    bool       // the attempt ended: the connection may serve another request
	cut     atomic.Bool
}

// got notes the connection the transport took. One taken after the deadline is a retry of a
// request whose flush was cut: it is closed before the transport can write to it, and the call
// cancelled. Cancelling alone would not do, since the transport may hand the request to the
// connection's writer before it looks at the context.
func (b *flushBound) got(conn net.Conn, cancel context.CancelFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw := rawMeterConn(conn)
	h2 := isHTTP2(conn)
	if !b.expired {
		if !h2 {
			b.conn = raw
		}
		return
	}
	b.cut.Store(true)
	if raw != nil && !h2 {
		_ = raw.Close()
	}
	cancel()
}

// expire runs at the deadline once the request was handed over: a write still under way is the
// last flush hanging, and is cut.
func (b *flushBound) expire(cancel context.CancelFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expired = true
	if !b.over && b.conn != nil && b.conn.writing.Load() > 0 {
		b.cut.Store(true)
		_ = b.conn.Close()
		cancel()
	}
}

// end notes that the attempt ended, so a deadline that fires meanwhile leaves its connection alone.
func (b *flushBound) end() {
	b.mu.Lock()
	b.over = true
	b.mu.Unlock()
}

// meterConn is a dialed connection whose writes the meter can see (flushBound).
type meterConn struct {
	net.Conn
	writing atomic.Int32
}

func (c *meterConn) Write(b []byte) (int, error) {
	c.writing.Add(1)
	defer c.writing.Add(-1)
	return c.Conn.Write(b)
}

// meteredDial wraps dial so every connection it makes is a meterConn.
func meteredDial(dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &meterConn{Conn: conn}, nil
	}
}

// rawMeterConn is the meterConn under conn: conn itself, or under TLS, a TLS proxy's included.
func rawMeterConn(conn net.Conn) *meterConn {
	for range 4 {
		switch c := conn.(type) {
		case *meterConn:
			return c
		case interface{ NetConn() net.Conn }:
			conn = c.NetConn()
		default:
			return nil
		}
	}
	return nil
}

// isHTTP2 reports whether conn negotiated HTTP/2 (ALPN "h2").
func isHTTP2(conn net.Conn) bool {
	tc, ok := conn.(interface{ ConnectionState() tls.ConnectionState })
	return ok && tc.ConnectionState().NegotiatedProtocol == "h2"
}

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
		} else if c.write.Load() == writeHanded {
			c.flush.expire(cancel)
		}
	})
	trace.GotConn = func(i httptrace.GotConnInfo) {
		c.gotConn.Store(true)
		c.flush.got(i.Conn, cancel)
	}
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
		c.flush.end()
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
