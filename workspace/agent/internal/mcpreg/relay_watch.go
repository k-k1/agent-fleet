package mcpreg

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

// A Streamable HTTP client that POSTed a JSON-RPC request waits for the response to that id, and
// reads a stream that ends without one as "still waiting" (a 202 to a request likewise): the call
// then never returns, and only the client's own timeout, which a code-execution sandbox may not
// set, ends it. The relay still passes an unflagged definition's answer on unchanged and logs no
// body, but it reads the one request's id and, in a stream, each event's id, result and error
// members, which is enough to tell that an answer which finished without a response for the call
// is not an answer, and to say so. A stream that gave a resumption cursor (SSE id) is left alone,
// since the response may follow on a GET with Last-Event-ID.

// maxWatchedEvent bounds what is held to read one event's id. An event past it is let through
// unread and the call counts as answered: when in doubt, the relay does not invent an error.
const maxWatchedEvent = 4 << 20

// isToolsCall reports whether body is one JSON-RPC tools/call request.
func isToolsCall(body []byte) bool {
	keys, vals, ok := objectMembers(body)
	if !ok || vals == nil || foldDuplicate(keys) {
		return false
	}
	m, isStr := jsonString(vals["method"])
	return isStr && m == "tools/call"
}

// watchedCallID is the id of a body that is one JSON-RPC request. A notification, a batch, a
// response and anything the relay cannot read unambiguously have none, and are not watched.
func watchedCallID(body []byte) (json.RawMessage, bool) {
	keys, vals, ok := objectMembers(body)
	if !ok || vals == nil || foldDuplicate(keys) || !canonical(keys, "jsonrpc", "id", "method", "params") {
		return nil, false
	}
	m, isStr := jsonString(vals["method"])
	if !isStr || m == "" || m == "subscriptions/listen" {
		// A listen stream carries notifications only and may end without a response.
		return nil, false
	}
	if _, ok := idKey(vals["id"]); !ok {
		return nil, false
	}
	return vals["id"], true
}

// respWatch reads an event stream as it passes and records whether the response for id went by.
type respWatch struct {
	id       json.RawMessage
	line     []byte
	data     bytes.Buffer // the current event's data lines, each followed by LF
	hasData  bool
	started  bool // some line of the current event has been read
	afterCR  bool
	began    bool   // the first line has been read (a BOM is dropped from it)
	idBuf    string // the last event ID buffer (SSE): set by an id field, kept across events
	resume   bool   // the cursor committed at the last blank line is non-empty: the client may resume
	answered bool
	// succeeded: the response for id carried a result and no error. observe: the watch only reads
	// (nothing is appended or withheld); a plain JSON answer is buffered up to maxWatchedEvent, an
	// event stream (stream) is read as newRespWatch reads it.
	succeeded bool
	// disabled: the response for id was Google's disabled-service answer (disabledAnswer), naming
	// disabledService when it carried a well formed host.
	disabled        bool
	disabledService string
	// outcome is how the response for id ended the call, for the detail log (meter_log.go): ""
	// while none was read.
	outcome string
	// classify turns the disabled-service reading on (a Google server only); onAnswered runs once,
	// as soon as the response for id has been read, so the outcome is recorded before the stream ends.
	classify   bool
	onAnswered func()
	// keep: the message that answered id is copied to answer (the connection test reads its result).
	keep    bool
	answer  []byte
	observe bool
	stream  bool
	plain   bytes.Buffer
	// plainOver: a plain body outgrew maxWatchedEvent; it is not judged.
	plainOver bool
	// guardElicit: the call is a tools/call of a definition the relay holds confirmations for, and
	// not one it can hold (its client speaks an older revision). elicitAsked: the server then sent
	// the client an elicitation request (a JSON-RPC request with an id) on the stream.
	guardElicit bool
	// fromSource: the caller is the Assistant's sources, which are told a confirmation was asked
	// for in the form they read as one.
	fromSource  bool
	elicitAsked bool
	// events counts the events dispatched so far; pending holds the bytes of the event being read,
	// which a guarded copy withholds until the event is complete.
	events  int
	pending []byte
}

func newRespWatch(id json.RawMessage) *respWatch { return &respWatch{id: id} }

// newObserveWatch reads an answer to tell whether it succeeded, without changing it.
func newObserveWatch(id json.RawMessage, stream bool) *respWatch {
	return &respWatch{id: id, observe: true, stream: stream}
}

// plainBody: an observed answer that is not an event stream.
func (w *respWatch) plainBody() bool { return w != nil && w.observe && !w.stream }

// feed takes the next bytes of the stream.
func (w *respWatch) feed(b []byte) {
	if w == nil || (w.answered && !w.plainBody()) {
		return
	}
	if w.plainBody() {
		if w.plainOver {
			return
		}
		if w.plain.Len()+len(b) > maxWatchedEvent {
			// Past the bound the body is not read at all: what was kept is only its head, and the
			// CLI's whole body may not be the JSON the head looks like.
			w.plainOver = true
			w.plain = bytes.Buffer{} // drops the 4 MiB backing array
			return
		}
		w.plain.Write(b)
		return
	}
	for _, c := range b {
		if w.afterCR {
			w.afterCR = false
			if c == '\n' {
				continue
			}
		}
		switch c {
		case '\r', '\n':
			w.afterCR = c == '\r'
			w.endLine()
		default:
			w.line = append(w.line, c)
			if len(w.line)+w.data.Len() > maxWatchedEvent {
				w.answered = true
				return
			}
		}
		if w.answered {
			return
		}
	}
}

func (w *respWatch) endLine() {
	line := w.line
	w.line = w.line[:0]
	if !w.began {
		// A leading BOM is not part of the first field name; only what is observed loses it.
		w.began = true
		line = bytes.TrimPrefix(line, []byte("\uFEFF"))
	}
	if len(line) == 0 {
		w.dispatch()
		return
	}
	w.started = true
	s := string(line)
	if s == "data" || strings.HasPrefix(s, "data:") {
		v := strings.TrimPrefix(strings.TrimPrefix(s, "data"), ":")
		v = strings.TrimPrefix(v, " ")
		w.data.WriteString(v)
		w.data.WriteByte('\n')
		w.hasData = true
	} else if s == "id" || strings.HasPrefix(s, "id:") {
		// As an SSE parser reads it: one space dropped, a value with NUL ignored, an empty one
		// clears the cursor. It counts once the event is ended by a blank line.
		if v := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(s, "id"), ":"), " "); !strings.ContainsRune(v, 0) {
			w.idBuf = v
		}
	}
}

func (w *respWatch) dispatch() {
	w.events++
	w.resume = w.idBuf != ""
	data := bytes.TrimSuffix(w.data.Bytes(), []byte("\n"))
	has := w.hasData
	defer func() { w.data.Reset(); w.hasData, w.started = false, false }()
	if !has || len(data) == 0 {
		return
	}
	keys, vals, ok := objectMembers(data)
	if !ok || vals == nil || foldDuplicate(keys) {
		return
	}
	if m, isReq := vals["method"]; isReq {
		// Only a JSON-RPC 2.0 request with an id is one the client could be left waiting on; a
		// notification, or an event of another shape that happens to use the name, passes.
		if method, _ := jsonString(m); w.guardElicit && method == "elicitation/create" {
			ver, _ := jsonString(vals["jsonrpc"])
			if _, hasID := idKey(vals["id"]); hasID && ver == "2.0" {
				w.elicitAsked = true
			}
		}
		return
	}
	_, hasResult := vals["result"]
	_, hasError := vals["error"]
	if (hasResult || hasError) && sameJSONID(vals["id"], w.id) {
		w.answered = true
		if w.keep {
			w.answer = append([]byte(nil), data...)
		}
		w.succeeded = hasResult && !hasError && resultSucceeded(vals["result"])
		w.outcome = answerOutcome(vals["result"], vals["error"])
		if w.classify && !w.succeeded {
			w.disabledService, w.disabled = disabledAnswer(vals["error"], vals["result"])
		}
		if w.onAnswered != nil {
			w.onAnswered()
		}
	}
}

// atBoundary reports whether the stream stopped between events, where one more can be appended.
func (w *respWatch) atBoundary() bool { return len(w.line) == 0 && !w.started }

// finish is called when the upstream stream ended cleanly. When it carried no response for the
// call, the CLI is given one: a JSON-RPC error on the stream, or, when the stream stopped inside
// an event so that nothing can be appended safely, an aborted connection.
func (w *respWatch) finish(rw http.ResponseWriter, flush func()) {
	if w != nil && w.plainBody() {
		if w.plainOver {
			return
		}
		keys, vals, ok := objectMembers(w.plain.Bytes())
		// Read whole, and not the response for the call (another id, or no JSON-RPC response at
		// all): the server's failure.
		w.outcome = outcomeUpstreamError
		if ok && vals != nil && !foldDuplicate(keys) && sameJSONID(vals["id"], w.id) {
			_, hasResult := vals["result"]
			_, hasError := vals["error"]
			_, isRequest := vals["method"]
			w.succeeded = hasResult && !hasError && resultSucceeded(vals["result"])
			if (hasResult || hasError) && !isRequest {
				w.outcome = answerOutcome(vals["result"], vals["error"])
			}
			if w.classify && !w.succeeded {
				w.disabledService, w.disabled = disabledAnswer(vals["error"], vals["result"])
			}
			if w.onAnswered != nil {
				w.onAnswered()
			}
		}
		return
	}
	if w != nil && w.observe && !w.answered && !w.resume {
		// An observed stream that ended cleanly without the response; one with a cursor may
		// still finish on a GET, and stays unknown.
		w.outcome = outcomeUpstreamError
	}
	if w == nil || w.observe || w.answered || w.resume {
		// A stream that gave a resumption cursor ends cleanly: the response may follow on a GET.
		return
	}
	if !w.atBoundary() {
		panic(http.ErrAbortHandler)
	}
	w.outcome = outcomeUpstreamError
	msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": w.id, "error": map[string]any{
		"code": -32603, "message": "Agent Fleet: the MCP server ended its answer without the call's response"}})
	_, _ = rw.Write([]byte("event: message\ndata: " + string(msg) + "\n\n"))
	flush()
}

type guardRefusal int

const (
	refuseNone guardRefusal = iota
	refuseConfirmation
	refuseUndecidable
)

// writeGuarded passes the stream on one complete event at a time, so that the server's elicitation
// request is never written to the CLI and what the relay appends always follows a whole event. It
// reports whether the call must now be refused (refuseElicitation) and with which reason; the
// request and every byte after it are then dropped. Once the call's own response has gone by, the
// rest passes unread. The bytes held for one unfinished event are bounded by maxWatchedEvent,
// counted raw (a run of comment lines grows no data): past it the relay cannot tell whether a
// confirmation follows, and the call ends rather than letting the unguarded wait come back.
func (w *respWatch) writeGuarded(rw http.ResponseWriter, chunk []byte, flush func()) (refuse guardRefusal, err error) {
	start := 0
	emit := func(b []byte) error {
		if len(b) == 0 {
			return nil
		}
		_, err := rw.Write(b)
		flush()
		return err
	}
	for i := 0; i < len(chunk) && !w.answered; i++ {
		if len(w.pending)+i+1-start > maxWatchedEvent {
			w.pending = nil
			return refuseUndecidable, nil
		}
		before := w.events
		w.feed(chunk[i : i+1])
		if w.events == before {
			continue
		}
		if w.elicitAsked {
			w.pending = nil
			return refuseConfirmation, nil
		}
		out := append(w.pending, chunk[start:i+1]...)
		w.pending, start = nil, i+1
		if err := emit(out); err != nil {
			return refuseNone, err
		}
	}
	rest := chunk[start:]
	if w.answered {
		out := append(w.pending, rest...)
		w.pending = nil
		return refuseNone, emit(out)
	}
	w.pending = append(w.pending, rest...)
	return refuseNone, nil
}

// flushPending writes the partial event held back when the upstream stream ends, so that finish
// sees the same cut the CLI would have seen.
func (w *respWatch) flushPending(rw http.ResponseWriter, flush func()) {
	if len(w.pending) > 0 {
		_, _ = rw.Write(w.pending)
		flush()
		w.pending = nil
	}
}

// refuseElicitation ends a call the relay could not hold once the server has asked the client to
// confirm it. A client of an older revision that never answers an elicitation request (kiro and
// muse, measured on a loopback probe in #5282; agy, by hypothesis in #5486) would otherwise wait for its own timeout with nothing shown to the member. The result is
// the standard tools/call shape of every revision (content, isError), under the call's own id; the
// caller then drops the upstream connection. The relay answers nothing upstream: no choice is made
// for the person, and the CLI never gets to answer the request itself.
func (w *respWatch) refuseElicitation(rw http.ResponseWriter, flush func(), why guardRefusal) {
	text := "Agent Fleet: the MCP server needs the member to confirm this call, and this client's MCP revision cannot carry the confirmation to the Console; the call was not completed. Use a client that speaks MCP 2026-07-28 (for example Claude Code) for actions that need confirmation"
	// A confirmation that cannot be asked is never given: logged as declined.
	w.outcome = outcomeDeclined
	if why == refuseUndecidable {
		text = "Agent Fleet: the MCP server's answer was too large to check for a confirmation request; the call was not completed"
		w.outcome = outcomeUnknown
	}
	result := map[string]any{
		"isError": true,
		"content": []any{map[string]any{"type": "text", "text": text}},
	}
	if w.fromSource && why != refuseUndecidable {
		result["resultType"] = "input_required"
	}
	msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": w.id, "result": result})
	_, _ = rw.Write([]byte("event: message\ndata: " + string(msg) + "\n\n"))
	flush()
}
