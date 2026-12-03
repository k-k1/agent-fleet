package mcpreg

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	up.srv.Close() // connection refused: released, not counted
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "ok")), nil))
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
	t.Cleanup(func() { SessionHoldsPID = oldHolds })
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

	// The byte cap, and a line cut short by a crash: the next row starts on a line of its own.
	meterLogMaxRows = 100
	date = "2026-12-02"
	f := filepath.Join(meterLogDir(), date+".jsonl")
	if err := os.WriteFile(f, []byte(`{"def":"d1","tool":"half`), 0o600); err != nil {
		t.Fatal(err)
	}
	m = startMeter()
	full, _ := json.Marshal(row("x"))
	meterLogMaxBytes = int64(len(`{"def":"d1","tool":"half`)) + 1 + int64(len(full)) + 1
	r := row("x")
	r.Date = date
	r.Time = time.Time{}
	m.logCall(r)
	m.logCall(r)
	b, _ := os.ReadFile(f)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 2 || lines[0] != `{"def":"d1","tool":"half` {
		t.Fatalf("file %q", b)
	}
	var back meterLogRow
	if err := json.Unmarshal([]byte(lines[1]), &back); err != nil || back.Tool != "x" {
		t.Fatalf("the row after a cut line: %q %v", lines[1], err)
	}
	if dd := diskDef(t, date, "d1"); dd.LogOmitted != 1 {
		t.Fatalf("a row past the byte cap is counted: %+v", dd)
	}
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
	clock.set(at(dateAdd("2026-01-01", meterRetention+1), "10:00"))
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()
	if _, err := os.Stat(filepath.Join(meterLogDir(), "2026-01-01.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the log past the window is kept: %v", err)
	}
	// A row for a date past the window is not written.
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
		{`{"isError":false}`, ``, outcomeOK},
		{`{"isError":true}`, ``, outcomeToolError},
		{`{"isError":"yes"}`, ``, outcomeUnknown},
		{`{"resultType":"input_required"}`, ``, outcomeUnknown},
		{`{"isError":true,"IsError":false}`, ``, outcomeUnknown},
		{``, `{"code":1,"message":"x"}`, outcomeRPCError},
		{`1`, ``, outcomeUnknown},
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
