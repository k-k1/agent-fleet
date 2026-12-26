package mcpreg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// openDate is the current store's open date.
func openDate(t *testing.T) string {
	t.Helper()
	m := meterCur.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.open
}

func readLogRows(t *testing.T, date string) []meterLogRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(meterLogDir(), date+".jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var rows []meterLogRow
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r meterLogRow
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		rows = append(rows, r)
	}
	return rows
}

// waitLogRows waits until date's log holds n rows: the relay writes a row after the CLI has its
// answer.
func waitLogRows(t *testing.T, date string, n int) []meterLogRow {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows := readLogRows(t, date)
		if len(rows) >= n || time.Now().After(deadline) {
			if len(rows) != n {
				t.Fatalf("%d rows, want %d: %+v", len(rows), n, rows)
			}
			return rows
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// toolAnswers answers each tools/call by its tool name.
func toolAnswers(w http.ResponseWriter, r *http.Request, _ int) {
	b, _ := io.ReadAll(r.Body)
	var m struct {
		ID     json.RawMessage `json:"id"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	_ = json.Unmarshal(b, &m)
	id := string(m.ID)
	switch m.Params.Name {
	case "ok":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{"content":[]}}`)
	case "tool_error":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{"isError":true,"content":[]}}`)
	case "rpc_error":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"error":{"code":-32602,"message":"no"}}`)
	case "sse":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+id+",\"result\":{\"isError\":true}}\n\n")
	case "sse_cut":
		// Ends without the call's response: the relay appends an error.
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": nothing\n\n")
	case "http500":
		http.Error(w, "boom", http.StatusInternalServerError)
	case "gzip":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = io.WriteString(w, "not really gzip")
	case "gone":
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{}}`)
	}
}

func TestRelayLogsEachCountedToolCallWithItsOutcome(t *testing.T) {
	up := newUpstream(t, toolAnswers)
	e := newRelayEnv(t, up)
	cases := []struct{ tool, outcome string }{
		{"ok", outcomeOK},
		{"tool_error", outcomeToolError},
		{"rpc_error", outcomeRPCError},
		{"sse", outcomeToolError},
		{"sse_cut", outcomeUpstreamError},
		{"http500", outcomeUpstreamError},
		{"gzip", outcomeUnknown},
		{"gone", outcomeUpstreamError},
	}
	for i, c := range cases {
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(i+1, c.tool)),
			map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
		// The test client inflates a gzip answer, and this one is not gzip: errors are expected.
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	// Not tool calls: never logged.
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","id":90,"method":"tools/list"}`), nil))
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(`[`+toolCallBody(91, "x")+`]`), nil))

	date := openDate(t)
	rows := waitLogRows(t, date, len(cases))
	got := map[string]meterLogRow{}
	for _, r := range rows {
		got[r.Tool] = r
	}
	for _, c := range cases {
		r, ok := got[c.tool]
		if !ok {
			t.Errorf("%s: no row", c.tool)
			continue
		}
		if r.Outcome != c.outcome || r.Date != date || r.Def != relayTestID || r.Origin != OriginUser || r.Time.IsZero() {
			t.Errorf("%s: %+v, want outcome %s", c.tool, r, c.outcome)
		}
		if r.Assumed != (c.tool == "gone") {
			t.Errorf("%s: assumed %v", c.tool, r.Assumed)
		}
		if r.Caller != "" || r.Session != "" {
			t.Errorf("%s: attributed with no way to look the caller up: %+v", c.tool, r)
		}
	}
	if dd := relayMeterDef(t); dd.Sent != int64(len(cases)) || dd.LogOmitted != 0 {
		t.Fatalf("the log explains the count: %+v", dd)
	}
}

func TestRelayDoesNotLogACallThatWasNotSent(t *testing.T) {
	up := newUpstream(t, toolAnswers)
	e := newRelayEnv(t, up)
	e.refuseUpstream() // connection refused: released, not counted
	wantUnreachable(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "ok")), nil))
	time.Sleep(50 * time.Millisecond)
	if rows := readLogRows(t, openDate(t)); len(rows) != 0 {
		t.Fatalf("a released call was logged: %+v", rows)
	}
}

func TestRelayLogsTheCaller(t *testing.T) {
	up := newUpstream(t, toolAnswers)
	e := newRelayEnv(t, up)
	fakeCaller(t, 99, "AF_SESSION_NAME=fix-mail\x00")
	oldHolds := SessionHoldsPID
	cleanupAfterRelays(t, func() { SessionHoldsPID = oldHolds })
	var verified atomic.Bool
	verified.Store(true)
	SessionHoldsPID = func(name string, _ CallerProc) bool { return verified.Load() && name == "fix-mail" }

	date := openDate(t)
	post := func(path string, id int) {
		t.Helper()
		readAll(t, e.do(http.MethodPost, path, strings.NewReader(toolCallBody(id, "ok")), nil))
		// The row follows the answer: wait for it, so the next call's lookup is its own.
		waitLogRows(t, date, id)
	}
	post(relayPath(), 1)
	verified.Store(false)
	post(relayPath(), 2)
	post(relayPath()+"?via=assistant", 3)
	post(relayPath()+"?via=watch", 4)
	post(relayPath()+"?via=other", 5)

	rows := readLogRows(t, date)
	want := []meterLogRow{
		{Caller: callerSessionKind, Session: "fix-mail"},
		{Caller: callerSessionKind, Session: "fix-mail", Unverified: true},
		{Caller: callerAssistant},
		{Caller: callerWatch},
		{Caller: callerSessionKind, Session: "fix-mail", Unverified: true}, // an unknown via is no claim
	}
	for i, w := range want {
		r := rows[i]
		if r.Caller != w.Caller || r.Session != w.Session || r.Unverified != w.Unverified {
			t.Errorf("row %d: %+v, want caller %+v", i, r, w)
		}
	}
}

func TestRelayViaIsWrittenForTheAssistantAndTheWatchEngine(t *testing.T) {
	up := newUpstream(t, toolAnswers)
	e := newRelayEnv(t, up)
	d := ServerDef{ID: relayTestID, Auth: AuthOAuth, Transport: TransportHTTP, URL: up.srv.URL + "/mcp?tenant=a"}
	for via, want := range map[string]string{"": e.base + relayPath(), callerAssistant: e.base + relayPath() + "?via=assistant", callerWatch: e.base + relayPath() + "?via=watch"} {
		got, ok := relayDefFor(d, via)
		if !ok || got.URL != want {
			t.Errorf("via %q: %q %v, want %q", via, got.URL, ok, want)
		}
	}
	// The via parameter never reaches the server.
	readAll(t, e.do(http.MethodPost, relayPath()+"?via=assistant", strings.NewReader(toolCallBody(1, "ok")), nil))
	if uri := up.at(0).URI; uri != "/mcp?tenant=a" {
		t.Fatalf("forwarded to %q", uri)
	}
}

func TestRelayLogsAHeldCallAsDeclinedOrByItsAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		decline bool
		want    string
	}{{"accepted", false, outcomeOK}, {"declined", true, outcomeDeclined}} {
		t.Run(tc.name, func(t *testing.T) {
			resetElicitations(t)
			setElicitTimes(t, time.Hour, time.Hour)
			up := newUpstream(t, jsonAnswer(func(n int, id string) string {
				if n == 0 {
					return googleInputRequired(id)
				}
				// The server's answer to a decline is a plain result: the log still says declined.
				return completeFor(id)
			}))
			e := newRelayEnv(t, up)
			flagElicitation(t, ElicitationRelay)
			ch := e.startCall(elicitCallBody, sseHeaders)
			p := waitPending(t, 1)[0]
			ans := allowOnce
			if tc.decline {
				ans = ElicitAnswer{Decline: true}
			}
			if _, err := AnswerElicitation(p.ID, ans); err != nil {
				t.Fatal(err)
			}
			waitCall(t, ch)
			rows := waitLogRows(t, openDate(t), 1)
			if r := rows[0]; r.Outcome != tc.want || r.Tool != "send_mail" {
				t.Fatalf("%+v, want %s", r, tc.want)
			}
			if dd := relayMeterDef(t); dd.Sent != 1 {
				t.Fatalf("the held loop is one call: %+v", dd)
			}
		})
	}
}

func TestMeterLogCapsAndBounds(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	oldRows, oldBytes, oldMax, oldPer := meterLogMaxRows, meterLogMaxBytes, meterLogToolMax, meterLogToolsPerDef
	t.Cleanup(func() {
		meterLogMaxRows, meterLogMaxBytes, meterLogToolMax, meterLogToolsPerDef = oldRows, oldBytes, oldMax, oldPer
	})
	meterLogMaxRows, meterLogToolMax, meterLogToolsPerDef = 5, 8, 2
	m := startMeter()
	date := "2026-12-01"
	row := func(tool string) meterLogRow {
		return meterLogRow{Time: time.Now(), Date: date, Def: "d1", Origin: OriginUser, Tool: tool, Outcome: outcomeOK}
	}
	m.logCall(row("aaaaaaaaaaaa")) // cut to 8 bytes
	m.logCall(row("é" + strings.Repeat("b", 7)))
	m.logCall(row("third")) // a third distinct name of d1: folded
	m.logCall(row("aaaaaaaaZZ"))
	m.stop()

	// A new run goes on from what the file holds.
	m = startMeter()
	m.logCall(row("third"))
	m.logCall(row("x")) // past five rows: left out
	m.logCall(row("x"))
	rows := readLogRows(t, date)
	if len(rows) != 5 {
		t.Fatalf("%d rows, want the cap of 5: %+v", len(rows), rows)
	}
	wantTools := []string{"aaaaaaaa", "é" + strings.Repeat("b", 6), "", "aaaaaaaa", ""}
	for i, r := range rows {
		if r.Tool != wantTools[i] || r.Folded != (wantTools[i] == "") {
			t.Errorf("row %d: tool %q folded %v, want %q", i, r.Tool, r.Folded, wantTools[i])
		}
	}
	if dd := diskDef(t, date, "d1"); dd.LogOmitted != 2 {
		t.Fatalf("rows left out are counted on the record: %+v", dd)
	}
	m.stop()

	// The byte cap, and a last line cut short by a crash: it is not a row and is dropped, even
	// when the cut fell just before its line break, so the next row cannot complete it.
	meterLogMaxRows = 100
	for _, cut := range []string{`{"def":"d1","tool":"half`, `{"def":"d1","tool":"whole","outcome":"ok"}`} {
		date = map[string]string{`{"def":"d1","tool":"half`: "2026-12-02"}[cut]
		if date == "" {
			date = "2026-12-03"
		}
		f := filepath.Join(meterLogDir(), date+".jsonl")
		kept := `{"def":"d1","tool":"kept","outcome":"ok"}` + "\n"
		if err := os.WriteFile(f, []byte(kept+cut), 0o600); err != nil {
			t.Fatal(err)
		}
		m.close()
		m = startMeter()
		r := row("x")
		r.Date = date
		r.Time = time.Time{}
		full, _ := json.Marshal(r)
		meterLogMaxBytes = int64(len(kept)) + int64(len(full)) + 1
		m.logCall(r)
		m.logCall(r) // past the byte cap
		b, _ := os.ReadFile(f)
		if want := kept + string(full) + "\n"; string(b) != want {
			t.Fatalf("file %q, want %q", b, want)
		}
		if dd := diskDef(t, date, "d1"); dd.LogOmitted != 1 {
			t.Fatalf("a row past the byte cap is counted: %+v", dd)
		}
		meterLogMaxBytes = oldBytes
	}
	m.close()
}

func TestMeterLogFailedAppendIsCountedAndSealedStoreWritesNothing(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	// A directory where the day's file should be: the append fails.
	if err := os.MkdirAll(filepath.Join(meterLogDir(), "2026-12-01.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	m.logCall(meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK})
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("a failed append is counted: %+v", dd)
	}
	m.close()
	m.logCall(meterLogRow{Date: "2026-12-01", Def: "d2", Outcome: outcomeOK})
	if dd := diskDef(t, "2026-12-01", "d2"); dd.LogOmitted != 0 {
		t.Fatalf("a sealed store wrote: %+v", dd)
	}
}

func TestMeterLogIsPrunedWithTheRecords(t *testing.T) {
	clock := withMeterHome(t, at("2026-01-01", "10:00"))
	m := startMeter()
	m.logCall(meterLogRow{Date: "2026-01-01", Def: "d1", Outcome: outcomeOK})
	if len(readLogRows(t, "2026-01-01")) != 1 {
		t.Fatal("no row")
	}
	// The window moves between a call's admission and its row: the row is judged against the
	// window as it is when it is appended, and the file it would have gone to is pruned by then.
	clock.set(at(dateAdd("2026-01-01", meterRetention+1), "10:00"))
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()
	m.logCall(meterLogRow{Date: "2026-01-01", Def: "d1", Outcome: outcomeOK})
	if _, err := os.Stat(filepath.Join(meterLogDir(), "2026-01-01.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("a row past the window was written: %v", err)
	}
	m.close()
}

func TestAnswerOutcome(t *testing.T) {
	for _, c := range []struct{ result, err, want string }{
		{`{}`, ``, outcomeOK},
		{`{"resultType":"complete","content":[]}`, ``, outcomeOK},
		{`{"isError":true}`, ``, outcomeToolError},
		{`{"isError":"yes"}`, ``, outcomeUpstreamError},
		{`{"isError":null}`, ``, outcomeUpstreamError},
		{`{"isError":false}`, ``, outcomeOK},
		{`{"resultType":"input_required"}`, ``, outcomeUnknown},
		{`{"isError":true,"IsError":false}`, ``, outcomeUpstreamError},
		{``, `{"code":1,"message":"x"}`, outcomeRPCError},
		{``, `null`, outcomeUpstreamError},
		{``, `{"code":"1","message":"x"}`, outcomeUpstreamError},
		{`{}`, `{"code":1,"message":"x"}`, outcomeUpstreamError},
		{`1`, ``, outcomeUpstreamError},
	} {
		if got := answerOutcome(json.RawMessage(c.result), json.RawMessage(c.err)); got != c.want {
			t.Errorf("result %s error %s: %s, want %s", c.result, c.err, got, c.want)
		}
	}
}

func TestOpenCodeIDOf(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x","_meta":{"ai.opencode/sessionID":"ses_1"}}}`
	if got := openCodeIDOf([]byte(body)); got != "ses_1" {
		t.Fatalf("%q", got)
	}
	if got := openCodeIDOf([]byte(toolCallBody(1, "x"))); got != "" {
		t.Fatalf("%q", got)
	}
}

// A flagged definition's call is attributed by the held path's own lookup when it is held (one
// scan, after its slot), and looked up when it is over when it is not.
func TestRelayAttributesAFlaggedCallOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		held bool
	}{{"held", true}, {"not held", false}} {
		t.Run(tc.name, func(t *testing.T) {
			resetElicitations(t)
			setElicitTimes(t, time.Hour, time.Hour)
			up := newUpstream(t, jsonAnswer(func(n int, id string) string {
				if tc.held && n == 0 {
					return googleInputRequired(id)
				}
				return completeFor(id)
			}))
			e := newRelayEnv(t, up)
			flagElicitation(t, ElicitationRelay)
			fakeCaller(t, 77, "AF_SESSION_NAME=fix-mail\x00")
			var lookups atomic.Int32
			inner := CallerPID
			CallerPID = func(l, r *net.TCPAddr) (CallerProc, bool) { lookups.Add(1); return inner(l, r) }
			ch := e.startCall(elicitCallBody, sseHeaders)
			if tc.held {
				p := waitPending(t, 1)[0]
				if _, err := AnswerElicitation(p.ID, allowOnce); err != nil {
					t.Fatal(err)
				}
			}
			waitCall(t, ch)
			rows := waitLogRows(t, openDate(t), 1)
			if r := rows[0]; r.Caller != callerSessionKind || r.Session != "fix-mail" || r.Outcome != outcomeOK {
				t.Fatalf("%+v", r)
			}
			if n := lookups.Load(); n != 1 {
				t.Fatalf("%d lookups, want 1", n)
			}
		})
	}
}

// A count held only in memory (the counter's directory cannot be written, the log's can) gets no
// row: a restart could lose the count and leave the row above it. The row is counted as left out
// on the record, which says so once it is written.
func TestRelayLogsNoRowForACountNotWritten(t *testing.T) {
	up := newUpstream(t, toolAnswers)
	e := newRelayEnv(t, up)
	date := openDate(t)
	if err := os.MkdirAll(meterLogDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700) })
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "ok")), nil))
	if err := os.Chmod(meterDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(2, "ok")), nil))
	rows := waitLogRows(t, date, 1)
	time.Sleep(50 * time.Millisecond)
	if rows = readLogRows(t, date); len(rows) != 1 {
		t.Fatalf("%d rows, want only the call whose count was written: %+v", len(rows), rows)
	}
	if dd := relayMeterDef(t); dd.Sent != 2 || dd.LogOmitted != 1 || !dd.Partial {
		t.Fatalf("the record explains the missing row: %+v", dd)
	}
}

// A row left out and its count are one step: a close that comes after the append failed still
// finds the count written.
func TestMeterCloseWaitsForARowLeftOut(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	m.logMu.Lock() // an append under way
	closed := make(chan struct{})
	go func() { m.close(); close(closed) }()
	time.Sleep(50 * time.Millisecond)
	m.mu.Lock()
	sealed := m.sealed
	m.mu.Unlock()
	if sealed {
		m.logMu.Unlock()
		t.Fatal("the store was sealed with an append under way")
	}
	m.mu.Lock() // the append's failure, under logMu
	m.rowDoneLocked("2026-12-01", "d1", OriginUser, false)
	m.mu.Unlock()
	m.logMu.Unlock()
	<-closed
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("the count of a row left out was lost to the close: %+v", dd)
	}
}

// The CLI's answer ends when the server's does, whatever the row is still waiting for: net/http
// ends an answer without a declared length only when the handler returns.
func TestRelayAnswerDoesNotWaitForTheRow(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		id := reqID(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,`)
		http.NewResponseController(w).Flush() // chunked: no Content-Length
		_, _ = io.WriteString(w, `"result":{}}`)
	})
	e := newRelayEnv(t, up)
	started, release := blockedLookup(t)
	req, _ := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(toolCallBody(1, "x")))
	req.Header.Set(RelayKeyHeader, e.key)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.ContentLength != -1 || !strings.Contains(body, `"result"`) {
		t.Fatalf("answer %d %q", resp.ContentLength, body)
	}
	select {
	case <-started:
	default:
		t.Fatal("no lookup was started")
	}
	if rows := readLogRows(t, openDate(t)); len(rows) != 0 {
		t.Fatal("the row was written before its lookup ended")
	}
	release()
	if r := waitLogRows(t, openDate(t), 1)[0]; r.Outcome != outcomeOK || r.Caller != "" {
		t.Fatalf("%+v", r)
	}
}

// Only a regular file is a day's log: a FIFO does not block the log, and a link is not followed.
func TestMeterLogRefusesAnythingButARegularFile(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	if err := os.MkdirAll(meterLogDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(meterLogDir(), "2026-12-01.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		m.logCall(meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a FIFO blocked the log")
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(meterLogDir(), "2026-12-02.jsonl")); err != nil {
		t.Fatal(err)
	}
	clockless := meterLogRow{Date: "2026-12-02", Def: "d1", Outcome: outcomeOK}
	m.logCall(clockless)
	if b, _ := os.ReadFile(other); string(b) != "keep\n" {
		t.Fatalf("a link was followed: %q", b)
	}
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("FIFO: %+v", dd)
	}
	if dd := diskDef(t, "2026-12-02", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("link: %+v", dd)
	}
}

// A file that cannot be read is not taken as empty: nothing is appended to it until it can be
// read, and then its rows still count against the cap.
func TestMeterLogDoesNotAppendToAFileItCannotRead(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	old := meterLogMaxRows
	t.Cleanup(func() { meterLogMaxRows = old })
	meterLogMaxRows = 2
	m := startMeter()
	defer m.close()
	if err := os.MkdirAll(meterLogDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(meterLogDir(), "2026-12-01.jsonl")
	two := `{"def":"d1","outcome":"ok"}` + "\n" + `{"def":"d1","outcome":"ok"}` + "\n"
	if err := os.WriteFile(f, []byte(two), 0o200); err != nil {
		t.Fatal(err)
	}
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK}
	m.logCall(row)
	if err := os.Chmod(f, 0o600); err != nil {
		t.Fatal(err)
	}
	m.logCall(row) // readable now: the file is at its cap
	if b, _ := os.ReadFile(f); string(b) != two {
		t.Fatalf("file %q", b)
	}
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 2 {
		t.Fatalf("%+v", dd)
	}
}

// The HTTP status comes before what the body says, and a whole answer that is not the call's
// response is the server's failure; a broken stream is unknown.
func TestRelayLogsTheStatusBeforeTheBody(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		b, _ := io.ReadAll(r.Body)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(b, &m)
		id := string(m.ID)
		w.Header().Set("Content-Type", "application/json")
		switch m.Params.Name {
		case "500_result":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{}}`)
		case "500_rpc_error":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"error":{"code":-32602,"message":"no"}}`)
		case "500_null_error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"error":null}`)
		case "other_id":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"someone-else","result":{}}`)
		case "broken":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":")
			http.NewResponseController(w).Flush()
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	})
	e := newRelayEnv(t, up)
	want := map[string]string{"500_result": outcomeUpstreamError, "500_rpc_error": outcomeRPCError, "500_null_error": outcomeUpstreamError, "other_id": outcomeUpstreamError, "broken": outcomeUnknown}
	i := 0
	for tool := range want {
		i++
		req, _ := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(toolCallBody(i, tool)))
		req.Header.Set(RelayKeyHeader, e.key)
		req.Header.Set("Accept", "application/json, text/event-stream")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
	for _, r := range waitLogRows(t, openDate(t), len(want)) {
		if r.Outcome != want[r.Tool] {
			t.Errorf("%s: %s, want %s", r.Tool, r.Outcome, want[r.Tool])
		}
	}
}

// On the held path an answer the relay cannot read is unknown, and a confirmation it cannot ask
// is declined, as a full list or a time-out is.
func TestRelayLogsTheHeldPathsUnreadableAndUnaskable(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    func(w http.ResponseWriter, r *http.Request, n int)
		want string
	}{
		{"compressed", func(w http.ResponseWriter, r *http.Request, _ int) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "x")
		}, outcomeUnknown},
		{"url mode", jsonAnswer(func(_ int, id string) string {
			return `{"jsonrpc":"2.0","id":` + id + `,"result":{"resultType":"input_required","inputRequests":{"k":{"method":"elicitation/create","params":{"mode":"url","message":"m","url":"https://x.example"}}}}}`
		}), outcomeDeclined},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetElicitations(t)
			setElicitTimes(t, time.Hour, time.Hour)
			up := newUpstream(t, tc.h)
			e := newRelayEnv(t, up)
			flagElicitation(t, ElicitationRelay)
			waitCall(t, e.startCall(elicitCallBody, sseHeaders))
			if r := waitLogRows(t, openDate(t), 1)[0]; r.Outcome != tc.want {
				t.Fatalf("%+v, want %s", r, tc.want)
			}
		})
	}
	t.Run("time limit", func(t *testing.T) {
		resetElicitations(t)
		setElicitTimes(t, 100*time.Millisecond, time.Hour)
		up := newUpstream(t, jsonAnswer(askThenComplete))
		e := newRelayEnv(t, up)
		flagElicitation(t, ElicitationRelay)
		waitCall(t, e.startCall(elicitCallBody, sseHeaders))
		if r := waitLogRows(t, openDate(t), 1)[0]; r.Outcome != outcomeDeclined {
			t.Fatalf("%+v", r)
		}
	})
}

// A second hold that finds the list full keeps the first hold's attribution.
func TestRelayKeepsTheFirstHoldsAttribution(t *testing.T) {
	resetElicitations(t)
	setElicitTimes(t, time.Hour, time.Hour)
	retried, fill := make(chan struct{}), make(chan struct{})
	answers := jsonAnswer(func(n int, id string) string {
		if n < 2 {
			return googleInputRequired(id)
		}
		return completeFor(id)
	})
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			// The retry: its first hold has left the list. Wait while the test fills it.
			close(retried)
			<-fill
		}
		answers(w, r, n)
	})
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	fakeCaller(t, 77, "AF_SESSION_NAME=fix-mail\x00")
	ch := e.startCall(elicitCallBody, sseHeaders)
	p := waitPending(t, 1)[0]
	ir := inputRequired{inputs: []ElicitInput{{Key: "a"}}}
	for i := 0; i < elicitMaxPending-1; i++ {
		if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", elicitCall{params: map[string]json.RawMessage{}}, ir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := AnswerElicitation(p.ID, allowOnce); err != nil {
		t.Fatal(err)
	}
	<-retried
	if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", elicitCall{params: map[string]json.RawMessage{}}, ir); err != nil {
		t.Fatal(err)
	}
	close(fill)
	waitCall(t, ch)
	r := waitLogRows(t, openDate(t), 1)[0]
	if r.Outcome != outcomeDeclined || r.Session != "fix-mail" {
		t.Fatalf("%+v", r)
	}
}

// A relay stopped while a counted call still streams: the row it will never get is counted as
// left out before the store seals, so the next start reads Sent = rows + LogOmitted.
func TestRelayStopWithACallUnderWayKeepsRowsAndCountTogether(t *testing.T) {
	hold := make(chan struct{})
	var holdOnce sync.Once
	release := func() { holdOnce.Do(func() { close(hold) }) }
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		<-hold
	})
	t.Cleanup(release) // before the upstream's Close (cleanups run last first)
	e := newRelayEnv(t, up)
	date := openDate(t)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(toolCallBody(1, "x")))
		req.Header.Set(RelayKeyHeader, e.key)
		req.Header.Set("Accept", "application/json, text/event-stream")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for relayMeterDef(t).Sent != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the call was never counted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.stop()
	release()
	m := startMeter() // the next start
	defer m.close()
	dd := diskDef(t, date, relayTestID)
	// The handler may end (its CLI cut off by the stop) and queue its row before the store closes,
	// or not: either way the row or its count of left out is there.
	if rows := len(readLogRows(t, date)); dd.Sent != 1 || dd.Sent != int64(rows)+dd.LogOmitted {
		t.Fatalf("sent %d, rows %d, left out %d", dd.Sent, rows, dd.LogOmitted)
	}
}

// A call whose count is written and whose row is still to come when the store closes is counted as
// left out before the seal; its row, made later, is never written.
func TestMeterCloseCountsARowStillToComeAsLeftOut(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	if !m.settle(r, true, false) {
		t.Fatal("the count was not written")
	}
	m.close()
	m.finishRowForTest(meterLogRow{Date: "2026-12-01", Def: "d1", Origin: OriginUser, Outcome: outcomeOK})
	if dd := diskDef(t, "2026-12-01", "d1"); dd.Sent != 1 || dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
	if rows := readLogRows(t, "2026-12-01"); len(rows) != 0 {
		t.Fatalf("%+v", rows)
	}
}

// finishRowForTest is what meterCall.finish hands over, for a call over after the close.
func (m *meterStore) finishRowForTest(row meterLogRow) { m.enqueueRow(rowJob{row: row}) }

// A reservation the next start recovers as assumed sent never had a row: it is counted as left out.
func TestMeterRecoveredCallIsCountedAsLeftOut(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	reserve(t, m, "d1", OriginUser) // writing when the run ends
	m.seal()
	m2 := startMeter()
	defer m2.close()
	if dd := diskDef(t, "2026-12-01", "d1"); dd.Sent != 1 || dd.Assumed != 1 || dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
}

// pendingRow is a settled call waiting for its row, as settle leaves it.
func pendingRow(m *meterStore, row meterLogRow) {
	m.mu.Lock()
	m.rowPendingLocked(row.Date, row.Def, row.Origin)
	m.mu.Unlock()
}

// The rows waiting for the worker are bounded: past the queue a row is left out at once.
func TestMeterLogQueueIsBounded(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	old := meterLogQueue
	t.Cleanup(func() { meterLogQueue = old })
	meterLogQueue = 1
	m := startMeter()
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Origin: OriginUser, Outcome: outcomeOK}
	m.logMu.Lock() // a slow append: the worker waits here with the first row
	enqueue := func() { pendingRow(m, row); m.enqueueRow(rowJob{row: row}) }
	enqueue()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.rowsMu.Lock()
		taken := len(m.rowQ) == 0
		m.rowsMu.Unlock()
		if taken || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	enqueue() // queued
	enqueue() // past the queue: left out in memory, nothing written on the caller's way out
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 0 {
		m.logMu.Unlock()
		t.Fatalf("a full queue wrote the record on the caller's way: %+v", dd)
	}
	m.logMu.Unlock()
	for diskDef(t, "2026-12-01", "d1").LogOmitted != 1 { // the worker writes it
		if time.Now().After(deadline) {
			t.Fatal("the row left out was never written")
		}
		time.Sleep(time.Millisecond)
	}
	m.close()
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
	if rows := readLogRows(t, "2026-12-01"); len(rows) != 2 {
		t.Fatalf("%d rows, want the two queued", len(rows))
	}
}

// The log's directory is not followed when it is a link: nothing is written or deleted there.
func TestMeterLogDoesNotFollowALinkedDirectory(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	elsewhere := t.TempDir()
	old := filepath.Join(elsewhere, "2025-01-01.jsonl")
	if err := os.WriteFile(old, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(meterLogDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, meterLogDir()); err != nil {
		t.Fatal(err)
	}
	m.logCall(meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK})
	ents, _ := os.ReadDir(elsewhere)
	if len(ents) != 1 {
		t.Fatalf("the linked directory was written to or pruned: %v", ents)
	}
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
}

// A file replaced or grown meanwhile is read again before the next row, so its caps hold.
func TestMeterLogReadsAReplacedFileAgain(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	old := meterLogMaxRows
	t.Cleanup(func() { meterLogMaxRows = old })
	meterLogMaxRows = 2
	m := startMeter()
	defer m.close()
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK}
	m.logCall(row)
	f := filepath.Join(meterLogDir(), "2026-12-01.jsonl")
	full := `{"def":"d1","outcome":"ok"}` + "\n" + `{"def":"d1","outcome":"ok"}` + "\n"
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, f); err != nil {
		t.Fatal(err)
	}
	m.logCall(row)
	if b, _ := os.ReadFile(f); string(b) != full {
		t.Fatalf("a row went past the replaced file's cap: %q", b)
	}
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
}

// A name whose row was not written does not take one of the day's names.
func TestMeterLogNameCountsOnlyOnceWritten(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	oldPer, oldBytes, oldMax := meterLogToolsPerDef, meterLogMaxBytes, meterLogToolMax
	t.Cleanup(func() { meterLogToolsPerDef, meterLogMaxBytes, meterLogToolMax = oldPer, oldBytes, oldMax })
	meterLogToolsPerDef, meterLogToolMax = 1, 1000
	short := meterLogRow{Date: "2026-12-01", Def: "d1", Tool: "s", Outcome: outcomeOK}
	line, _ := json.Marshal(short)
	meterLogMaxBytes = int64(len(line)) + 1
	m := startMeter()
	defer m.close()
	long := short
	long.Tool = strings.Repeat("l", 200) // does not fit
	m.logCall(long)
	m.logCall(short)
	rows := readLogRows(t, "2026-12-01")
	if len(rows) != 1 || rows[0].Tool != "s" || rows[0].Folded {
		t.Fatalf("%+v", rows)
	}
}

// A write-back error reported only at close is a row not written: taken back and counted.
func TestMeterLogLateWriteErrorIsTakenBack(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK}
	t.Cleanup(func() { logFileClose = (*os.File).Close })
	logFileClose = func(f *os.File) error { _ = f.Close(); return errors.New("write-back failed") }
	m.logCall(row)
	logFileClose = (*os.File).Close
	if rows := readLogRows(t, "2026-12-01"); len(rows) != 0 {
		t.Fatalf("a row whose write-back failed is still there: %+v", rows)
	}
	m.logCall(row)
	if rows := readLogRows(t, "2026-12-01"); len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
	if dd := diskDef(t, "2026-12-01", "d1"); dd.LogOmitted != 1 {
		t.Fatalf("%+v", dd)
	}
}

// A failure to write only the count of rows left out keeps it to be written again, and never
// makes the date partial: Sent is whole.
func TestMeterLeftOutWriteFailureIsNotPartial(t *testing.T) {
	clock := withMeterHome(t, at("2026-11-30", "10:00"))
	old := meterLogMaxRows
	t.Cleanup(func() { meterLogMaxRows = old })
	meterLogMaxRows = 0  // every row is left out
	startMeter().close() // a first start makes its own date partial; the next date is clean
	clock.set(at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	r := reserve(t, m, "d1", OriginUser)
	if !m.settle(r, true, false) {
		t.Fatal("the count was not written")
	}
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700) })
	m.logCall(meterLogRow{Date: "2026-12-01", Def: "d1", Origin: OriginUser, Outcome: outcomeOK})
	if err := os.Chmod(meterDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	m.stop() // writes what is dirty
	d := diskDay(t, "2026-12-01")
	if dd := d.Defs["d1"]; dd == nil || dd.Sent != 1 || dd.LogOmitted != 1 || dd.Partial || d.PartialAll {
		t.Fatalf("%+v %+v", d, dd)
	}
}

// A store that is closing admits nothing: a reservation behind the end marks would be reopened by
// nobody and never get its row.
func TestMeterClosingRefusesReservations(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	if a := m.reserveWriting("d1", OriginUser); a.verdict == meterAdmitted {
		t.Fatal("a closing store took a reservation")
	}
}

// close waits for every caller lookup it started, those of calls that get no row included, and
// starts none once it is closing.
func TestMeterCloseWaitsForItsLookups(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	started, release := blockedLookup(t)
	m := startMeter()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}))
	if m.startCallerLookup(r, "") == nil {
		t.Fatal("no lookup started")
	}
	<-started
	closed := make(chan struct{})
	go func() { m.close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("close returned with a lookup under way")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	<-closed
	if m.startCallerLookup(r, "") != nil {
		t.Fatal("a closed store started a lookup")
	}
}

// A row past a full queue while the store closes is counted once, whichever comes first: close
// counting the calls still to come, or the full queue handing the row over.
func TestMeterFullQueueAndCloseCountARowOnce(t *testing.T) {
	for _, closeFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("closeFirst=", closeFirst), func(t *testing.T) {
			withMeterHome(t, at("2026-12-01", "10:00"))
			m := startMeter()
			r := reserve(t, m, "d1", OriginUser)
			if !m.settle(r, true, false) {
				t.Fatal("the count was not written")
			}
			m.rowsMu.Lock()
			m.rowQ = make(chan rowJob) // full: nobody takes from it
			m.rowsMu.Unlock()
			if closeFirst {
				m.mu.Lock()
				m.closing = true
				m.leaveOutPendingLocked()
				m.mu.Unlock()
			}
			m.enqueueRow(rowJob{row: meterLogRow{Date: "2026-12-01", Def: "d1", Origin: OriginUser, Outcome: outcomeOK}})
			m.close()
			if dd := diskDef(t, "2026-12-01", "d1"); dd.Sent != 1 || dd.LogOmitted != 1 {
				t.Fatalf("%+v", dd)
			}
		})
	}
}

// A full queue hands its row over without mu, which the worker holds while it writes a record:
// the CLI's answer never waits on that write.
func TestMeterFullQueueDoesNotWaitForTheCounter(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Origin: OriginUser, Outcome: outcomeOK}
	pendingRow(m, row)
	m.rowsMu.Lock()
	q := make(chan rowJob) // full: nobody takes from it
	m.rowQ = q
	m.rowsMu.Unlock()
	t.Cleanup(func() {
		m.rowsMu.Lock()
		if m.rowQ == q {
			m.rowQ = nil
		}
		m.rowsMu.Unlock()
	})
	m.mu.Lock() // a slow counter write
	done := make(chan struct{})
	go func() { m.enqueueRow(rowJob{row: row}); close(done) }()
	select {
	case <-done:
		m.mu.Unlock()
	case <-time.After(2 * time.Second):
		m.mu.Unlock()
		<-done
		t.Fatal("a full queue waited for the counter's lock")
	}
	m.pendMu.Lock()
	moved := m.leftOut[pendingKey{"2026-12-01", "d1"}]
	m.pendMu.Unlock()
	if moved == nil || moved.n != 1 {
		t.Fatalf("%+v", moved)
	}
}

// A queued row holds a bounded copy of the tool name, not a slice of the client's body.
func TestMeterQueuedRowHoldsABoundedCopy(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	m.rowsMu.Lock()
	q := make(chan rowJob, 1)
	m.rowQ = q
	m.rowsMu.Unlock()
	body := strings.Repeat("t", 1<<16)
	c := &meterCall{m: m, def: "d1", origin: OriginUser, tool: body, toolCall: true, logRow: true, via: callerWatch}
	c.resv.date = "2026-12-01"
	c.finish()
	j := <-q
	m.rowsMu.Lock()
	m.rowQ = nil
	m.rowsMu.Unlock()
	if len(j.row.Tool) != meterLogToolMax || unsafe.StringData(j.row.Tool) == unsafe.StringData(body) {
		t.Fatalf("a %d-byte name sharing the body: %v", len(j.row.Tool), unsafe.StringData(j.row.Tool) == unsafe.StringData(body))
	}
}

// Taking back a failed row never cuts a file put in its place meanwhile.
func TestMeterLogTakesBackOnlyTheFileItWrote(t *testing.T) {
	withMeterHome(t, at("2026-12-01", "10:00"))
	m := startMeter()
	defer m.close()
	row := meterLogRow{Date: "2026-12-01", Def: "d1", Outcome: outcomeOK}
	m.logCall(row)
	f := filepath.Join(meterLogDir(), "2026-12-01.jsonl")
	other := strings.Repeat(`{"def":"x","outcome":"ok"}`+"\n", 4)
	t.Cleanup(func() { logFileClose = (*os.File).Close })
	logFileClose = func(fl *os.File) error {
		_ = fl.Close()
		tmp := f + ".tmp"
		if err := os.WriteFile(tmp, []byte(other), 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(tmp, f); err != nil {
			t.Error(err)
		}
		return errors.New("write-back failed")
	}
	m.logCall(row)
	logFileClose = (*os.File).Close
	if b, _ := os.ReadFile(f); string(b) != other {
		t.Fatalf("the file put in its place was cut: %q", b)
	}
}
