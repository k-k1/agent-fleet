package mcpreg

// The detail log of the tool-call counter (ADR 0149 decision 3): one JSONL row per counted tool
// call, beside the token ledger, saying when it ended, the date it was admitted under, its
// definition, a bounded tool name, who called it and how it ended. Arguments, results and bodies
// are never written.
//
// The counter is the authority; the log only explains it. A call is logged only once it is
// counted (sent or assumed), and a row that is not written (past the day's cap, a failed append,
// a store already sealed) is never retried: the first two are added to the definition's
// LogOmitted on that date's record, so the log can fall short of the count by a known amount
// only, the third by what the next store's recovery assumes. The log is never above the count.
//
// The day's file is capped in rows and bytes, and a definition keeps at most
// meterLogToolsPerDef distinct tool names a day, each at most meterLogToolMax bytes: a tool
// name comes from the client, and past those bounds the row carries no name (folded). Files are
// kept as long as the counter's records (meterRetention).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Outcomes of a logged call. limited (refused by the daily limit, #5631) is counted on the record
// and never logged row by row.
const (
	outcomeOK            = "ok"
	outcomeToolError     = "tool_error"     // a result with isError
	outcomeRPCError      = "rpc_error"      // a JSON-RPC error for the call
	outcomeUpstreamError = "upstream_error" // no usable answer: an HTTP error, a redirect, a stream that ended without the response, a message that does not belong to the call
	outcomeDeclined      = "declined"       // a person declined, the confirmation timed out, or it could not be asked
	outcomeUnknown       = "unknown"        // the relay could not read the end: compressed, oversized, broken or resumed, or the CLI left
)

// Callers. A call that names none of them is unattributed and still counted.
const (
	callerSessionKind = "session"
	callerAssistant   = "assistant"
	callerWatch       = "watch"
)

// RelayViaParam marks, in the relay URL the Agent writes into a config, which of its own
// consumers the config is for: the assistant chat or the watch engine. A session's config has
// none, and its calls are attributed by the caller's process instead. Like a session's
// AF_SESSION_NAME it is a claim any process of the member can make; it labels the member's own
// detail view and decides nothing else.
const RelayViaParam = "via"

var (
	// meterLogMaxRows and meterLogMaxBytes cap one date's file; vars so a test can lower them.
	meterLogMaxRows  = 20000
	meterLogMaxBytes = int64(8 << 20)
	// meterLogToolMax bounds a logged tool name in bytes, meterLogToolsPerDef the distinct names
	// a definition keeps a day.
	meterLogToolMax     = 128
	meterLogToolsPerDef = 100
	// meterAttribSlots bounds the attribution lookups the log runs, apart from the held calls'
	// own (attribSlots), so a burst of logged calls never takes a held call's name from the
	// Console. Past the bound a call is logged unattributed.
	meterAttribSlots = make(chan struct{}, 4)
)

// meterLogRow is one line of the detail log.
type meterLogRow struct {
	// Time is when the call ended (UTC); Date the date it was admitted under and counted on.
	Time   time.Time `json:"time"`
	Date   string    `json:"date"`
	Def    string    `json:"def"`
	Origin string    `json:"origin,omitempty"`
	Tool   string    `json:"tool,omitempty"`
	// Folded: the definition had its day's share of distinct names, so the name is left out.
	Folded bool `json:"folded,omitempty"`
	// Caller is session, assistant or watch; empty when unattributed. Session names the
	// session, Unverified when the Agent could not tie the caller's process to it.
	Caller     string `json:"caller,omitempty"`
	Session    string `json:"session,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
	Outcome    string `json:"outcome"`
	// Assumed: the call was counted as assumed sent (its fate is unknown).
	Assumed bool `json:"assumed,omitempty"`
}

// meterLogDay is what the log knows about one date's file.
type meterLogDay struct {
	rows  int
	bytes int64
	tools map[string]map[string]bool
	// cut: the file does not end with a line break (a write cut short); the next row starts
	// on a new line.
	cut bool
}

func meterLogDir() string {
	return filepath.Join(paths.AgentDataDir(), "usage", "mcp-call-log")
}

func (m *meterStore) logPath(date string) string { return filepath.Join(m.logDir, date+".jsonl") }

// logCall appends row to its date's file, within the caps; a row left out is counted on the
// date's record instead.
func (m *meterStore) logCall(row meterLogRow) {
	// Sealed is read under logMu, which close takes after sealing: no row is appended once the
	// store is closed.
	m.logMu.Lock()
	m.mu.Lock()
	sealed, cut := m.sealed, dateAdd(m.open, -meterRetention)
	m.mu.Unlock()
	if sealed || !validDate(row.Date) || row.Date < cut {
		m.logMu.Unlock()
		return
	}
	written := m.appendLogLocked(row, cut)
	m.logMu.Unlock()
	if !written {
		m.noteLogOmitted(row.Date, row.Def, row.Origin)
	}
}

func (m *meterStore) appendLogLocked(row meterLogRow, cut string) bool {
	for date := range m.logDays {
		if date < cut {
			delete(m.logDays, date)
		}
	}
	ld := m.logDayLocked(row.Date)
	row.Tool = boundToolName(row.Tool)
	if row.Tool != "" {
		names := ld.tools[row.Def]
		if names == nil {
			names = map[string]bool{}
			ld.tools[row.Def] = names
		}
		if !names[row.Tool] {
			if len(names) >= meterLogToolsPerDef {
				row.Tool, row.Folded = "", true
			} else {
				names[row.Tool] = true
			}
		}
	}
	line, err := json.Marshal(row)
	if err != nil {
		return false
	}
	line = append(line, '\n')
	if ld.cut {
		line = append([]byte{'\n'}, line...)
	}
	if ld.rows >= meterLogMaxRows || ld.bytes+int64(len(line)) > meterLogMaxBytes {
		return false
	}
	n, err := appendFile(m.logPath(row.Date), line)
	ld.bytes += int64(n)
	if err != nil {
		// Whatever part reached the file is a line cut short.
		ld.cut = ld.cut || n > 0
		if !m.logFailLogged {
			m.logFailLogged = true
			log.Printf("mcp meter: a detail log row could not be written (%v); it is counted as left out", err)
		}
		return false
	}
	ld.rows++
	ld.cut = false
	return true
}

// appendFile appends b to path, making the directory when it is missing.
func appendFile(path string, b []byte) (int, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		}
	}
	if err != nil {
		return 0, err
	}
	n, err := f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// logDayLocked is what the date's file holds, read once per run: a run that starts mid-day goes
// on from the rows, bytes and names already there.
func (m *meterStore) logDayLocked(date string) *meterLogDay {
	if ld := m.logDays[date]; ld != nil {
		return ld
	}
	ld := &meterLogDay{tools: map[string]map[string]bool{}}
	m.logDays[date] = ld
	f, err := os.Open(m.logPath(date))
	if err != nil {
		return ld
	}
	defer f.Close()
	// Read no further than the cap: a file at it takes no more rows anyway.
	rd := bufio.NewReader(io.LimitReader(f, meterLogMaxBytes+1))
	for {
		line, err := rd.ReadBytes('\n')
		ld.bytes += int64(len(line))
		if len(line) > 0 {
			ld.rows++
			ld.cut = line[len(line)-1] != '\n'
			var r struct {
				Def  string `json:"def"`
				Tool string `json:"tool"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &r) == nil && r.Def != "" && r.Tool != "" {
				names := ld.tools[r.Def]
				if names == nil {
					names = map[string]bool{}
					ld.tools[r.Def] = names
				}
				names[r.Tool] = true
			}
		}
		if err != nil {
			break
		}
	}
	return ld
}

// boundToolName cuts a client's tool name to meterLogToolMax bytes on a rune boundary.
func boundToolName(s string) string {
	if len(s) <= meterLogToolMax {
		return s
	}
	s = s[:meterLogToolMax]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// noteLogOmitted counts one row of def that the log left out on date's record.
func (m *meterStore) noteLogOmitted(date, def, origin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed || date < dateAdd(m.open, -meterRetention) {
		return
	}
	m.flushDirtyLocked()
	d := m.dayLocked(date)
	d.def(def, origin).LogOmitted++
	m.writeLocked(d, def)
	m.evictLocked(date)
}

// pruneLogLocked deletes the detail log of dates past cut.
func (m *meterStore) pruneLogLocked(cut string) {
	ents, err := os.ReadDir(m.logDir)
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if date, ok := strings.CutSuffix(name, ".jsonl"); ok && validDate(date) && date < cut {
			_ = os.Remove(filepath.Join(m.logDir, name))
		}
	}
}

// answerOutcome is the outcome a JSON-RPC response for the call says: an error, a result with
// isError, or a complete result. A result asking for input (MRTR) ends in a later call the relay
// cannot tie to this one, and a result that cannot be read says nothing: both are unknown.
func answerOutcome(result, rpcErr json.RawMessage) string {
	if len(rpcErr) > 0 {
		return outcomeRPCError
	}
	keys, vals, ok := objectMembers(result)
	if !ok || vals == nil || foldDuplicate(keys) {
		return outcomeUnknown
	}
	if raw, has := vals["resultType"]; has {
		if t, isStr := jsonString(raw); !isStr || (t != "complete" && t != "") {
			return outcomeUnknown
		}
	}
	if raw, has := vals["isError"]; has {
		var failed bool
		if json.Unmarshal(raw, &failed) != nil {
			return outcomeUnknown
		}
		if failed {
			return outcomeToolError
		}
	}
	return outcomeOK
}

// relayVia is the consumer a relay URL's via parameter names, "" for any other value.
func relayVia(r *http.Request) string {
	switch v := r.URL.Query().Get(RelayViaParam); v {
	case callerAssistant, callerWatch:
		return v
	}
	return ""
}

// openCodeIDOf is the OpenCode native session id in a tools/call's params._meta, for attribution
// only: a body it cannot read plainly gives none.
func openCodeIDOf(body []byte) string {
	_, top, ok := objectMembers(body)
	if !ok || top == nil {
		return ""
	}
	_, params, ok := objectMembers(top["params"])
	if !ok || params == nil {
		return ""
	}
	_, meta, ok := objectMembers(params["_meta"])
	if !ok || meta == nil {
		return ""
	}
	id, _ := jsonString(meta[OpenCodeSessionIDMetaKey])
	return id
}
