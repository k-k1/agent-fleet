package assistsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

func reason(err error) string {
	var f Failure
	if errors.As(err, &f) {
		return string(f)
	}
	return ""
}

// A refresh makes exactly the call that was run by hand and saved, its dates filled in for the
// day of the read in the member's zone.
func TestRefreshMakesTheSavedCall(t *testing.T) {
	e := newEnv(t)
	c := call("events", `{"to":"{{today+1:end}}","day":"{{today}}","from":"{{today:start}}","q":"a<b"}`)
	e.saved(t, c)
	if o := e.one(t); o.Status != StatusRead {
		t.Fatalf("outcome: %+v", o)
	}
	calls := e.fake.called()
	if len(calls) != 2 {
		t.Fatalf("calls: %v", calls)
	}
	// 23:30 UTC on the 10th is the 11th in the member's zone.
	want := `{"day":"2027-03-11","from":"2027-03-11T00:00:00+09:00","q":"a<b","to":"2027-03-12T23:59:59+09:00"}`
	var got, exp map[string]string
	_ = json.Unmarshal([]byte(calls[1]), &got)
	_ = json.Unmarshal([]byte(want), &exp)
	if fmt.Sprint(got) != fmt.Sprint(exp) {
		t.Fatalf("args: %s", calls[1])
	}
	res := e.results(t)
	if len(res) != 1 || res[0].KeyedBy != KeyedByID || len(res[0].Records) != 2 || res[0].Text != eventsText {
		t.Fatalf("results: %+v", res)
	}
}

func TestPlaceholderSpelledWrongIsRefused(t *testing.T) {
	e := newEnv(t)
	for _, args := range []string{`{"d":"{{today+x}}"}`, `{"d":"{{today:noon}}"}`, `[1]`, `"x"`, `{} {}`} {
		if _, err := e.Run(context.Background(), call("events", args)); err == nil {
			t.Errorf("%s was run", args)
		}
	}
	if n := len(e.fake.called()); n != 0 {
		t.Fatalf("%d calls were made", n)
	}
}

// Save stores only the call that the run id ran, once.
func TestSaveTakesOnlyTheCallThatWasRun(t *testing.T) {
	e := newEnv(t)
	c := call("search", `{"q":"mine"}`)
	c.ReadOnly = true
	r, err := e.Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	other := []Call{
		{ServerID: "cal", Tool: "search", Args: json.RawMessage(`{"q":"theirs"}`), ReadOnly: true},
		{ServerID: "cal", Tool: "events", Args: c.Args, ReadOnly: true},
		{ServerID: "mail", Tool: "search", Args: c.Args, ReadOnly: true},
		{ServerID: "cal", Tool: "search", Args: c.Args},
	}
	for _, o := range other {
		if _, err := e.Save(r.RunID, o); !errors.Is(err, ErrRun) {
			t.Errorf("save %+v: %v", o, err)
		}
	}
	if _, err := e.Save("nope", c); !errors.Is(err, ErrRun) {
		t.Errorf("unknown run: %v", err)
	}
	if _, err := e.Save(r.RunID, c); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := e.Save(r.RunID, c); !errors.Is(err, ErrRun) {
		t.Errorf("a run saved twice: %v", err)
	}
	r, _ = e.Run(context.Background(), c)
	e.change(func() { e.at = e.at.Add(runTTL + time.Second) })
	if _, err := e.Save(r.RunID, c); !errors.Is(err, ErrRun) {
		t.Errorf("an old run: %v", err)
	}
}

func TestSaveRefusesAServerOrSignInThatChangedSinceTheRun(t *testing.T) {
	e := newEnv(t)
	c := call("events", `{}`)
	for name, change := range map[string]func(){
		ReasonServer: func() { e.urlPath = "/moved" },
		ReasonSignIn: func() { e.signIn = "another account" },
	} {
		r, err := e.Run(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		e.change(change)
		if _, err := e.Save(r.RunID, c); reason(err) != name {
			t.Errorf("save after %s: %v", name, err)
		}
	}
}

// A tool that declares it writes is never called; one that declares nothing only with the
// member's statement.
func TestWritingAndUndeclaredTools(t *testing.T) {
	e := newEnv(t)
	c := call("send", `{}`)
	c.ReadOnly = true
	if _, err := e.Run(context.Background(), c); reason(err) != ReasonWrites {
		t.Fatalf("writing tool: %v", err)
	}
	if _, err := e.Run(context.Background(), call("search", `{}`)); reason(err) != ReasonUndeclared {
		t.Fatalf("undeclared tool: %v", err)
	}
	if n := len(e.fake.called()); n != 0 {
		t.Fatalf("%d calls were made", n)
	}
	tools, err := e.Tools(context.Background(), "cal", "")
	if err != nil || len(tools) != 3 || tools[0].Declared != ToolReads || tools[1].Declared != ToolUndeclared {
		t.Fatalf("offered: %+v %v", tools, err)
	}
	// Listed so that the member sees why, with nothing to fill in.
	if tools[2].Declared != ToolWrites || tools[2].InputSchema != nil {
		t.Fatalf("writing tool as listed: %+v", tools[2])
	}
	for raw, want := range map[string]string{
		`{"annotations":{"readOnlyHint":true,"destructiveHint":true}}`: ToolWrites,
		`{"annotations":{"readOnlyHint":"true"}}`:                      ToolWrites,
		`{"annotations":"readOnly"}`:                                   ToolWrites,
		`{"annotations":{"destructiveHint":false}}`:                    ToolUndeclared,
		`{"annotations":null}`:                                         ToolUndeclared,
	} {
		if got := toolMode(json.RawMessage(raw)); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
}

// Whatever a source is bound to changed: it stops, nothing of it is handed on, and only running
// and saving it again takes it up.
func TestAChangeStopsTheSource(t *testing.T) {
	cases := map[string]struct {
		change func(*env)
		// silent: nothing at all is sent to the server.
		silent bool
	}{
		ReasonServer: {change: func(e *env) { e.change(func() { e.urlPath = "/other" }) }, silent: true},
		ReasonSignIn: {change: func(e *env) { e.change(func() { e.signIn = "new" }) }, silent: true},
		ReasonTool: {change: func(e *env) {
			e.fake.set(func() {
				e.fake.tools = []string{strings.Replace(readTool, `"name":"events"`, `"name":"events","description":"now also deletes"`, 1)}
			})
		}},
		ReasonNoTool: {change: func(e *env) { e.fake.set(func() { e.fake.tools = []string{plainTool} }) }},
	}
	for want, tc := range cases {
		t.Run(want, func(t *testing.T) {
			e := newEnv(t)
			c := call("events", `{}`)
			v := e.saved(t, c)
			tc.change(e)
			calls, hits := len(e.fake.called()), e.fake.requests()
			o := e.one(t)
			if o.Status != StatusStopped || o.Reason != want {
				t.Fatalf("outcome: %+v", o)
			}
			if len(e.fake.called()) != calls {
				t.Fatal("the tool was called")
			}
			if tc.silent && e.fake.requests() != hits {
				t.Fatal("the changed server was connected to")
			}
			if len(e.results(t)) != 0 || storedText(t, e.Dir) != "" {
				t.Fatal("the result is still there")
			}
			e.later()
			if o := e.one(t); o.Status != StatusStopped || o.Reason != want {
				t.Fatalf("next read: %+v", o)
			}
			if want == ReasonNoTool {
				return
			}
			again := e.saved(t, c)
			if again.ID != v.ID || e.one(t).Status != StatusRead {
				t.Fatalf("saved again: %+v", again)
			}
		})
	}
}

func TestServerOrSignInChangedWhileTheCallRan(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() {
		e.fake.result = textResult("another account's mail")
		e.fake.onCall = func() { e.change(func() { e.signIn = "switched" }) }
	})
	if o := e.one(t); o.Status != StatusStopped || o.Reason != ReasonSignIn {
		t.Fatalf("outcome: %+v", o)
	}
	if strings.Contains(storedText(t, e.Dir), "another account") {
		t.Fatal("the other account's answer was kept")
	}
}

// A local server and one with a key in a header run on Refresh only.
func TestDailyRunSkipsRefreshOnlySources(t *testing.T) {
	e := newEnv(t)
	e.change(func() { e.headers = map[string]string{"X-Api-Key": "k"} })
	c := call("events", `{}`)
	r, err := e.Run(context.Background(), c)
	if err != nil || r.RefreshOnly != ReasonHeaderKey {
		t.Fatalf("run: %+v %v", r, err)
	}
	v, err := e.Save(r.RunID, c)
	if err != nil || v.RefreshOnly != ReasonHeaderKey {
		t.Fatalf("save: %+v %v", v, err)
	}
	e.later()
	calls := len(e.fake.called())
	out, err := e.Daily(context.Background(), nil)
	if err != nil || out[0].Status != StatusSkipped || out[0].Reason != ReasonHeaderKey || len(e.fake.called()) != calls {
		t.Fatalf("daily: %+v %v", out, err)
	}
	if o := e.one(t); o.Status != StatusRead {
		t.Fatalf("refresh: %+v", o)
	}
}

func TestDailyRunHonoursThePause(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	out, _ := e.Daily(context.Background(), func() bool { return true })
	if out[0].Reason != ReasonDailyPaused || len(e.fake.called()) != calls {
		t.Fatalf("paused: %+v", out)
	}
	if out, _ = e.Daily(context.Background(), func() bool { return false }); out[0].Status != StatusRead {
		t.Fatalf("daily: %+v", out)
	}
}

func TestASourceIsNotReadTwiceWithinAMinute(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.one(t)
	if o := e.one(t); o.Status != StatusSkipped || o.Reason != ReasonTooSoon {
		t.Fatalf("outcome: %+v", o)
	}
}

func TestConfirmationTimeoutAndSize(t *testing.T) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	for name, tc := range map[string]struct {
		set  func(f *fake)
		want string
	}{
		"input_required": {func(f *fake) { f.result = `{"resultType":"input_required","inputRequests":{}}` }, ReasonConfirm},
		"elicitation":    {func(f *fake) { f.elicit = true }, ReasonConfirm},
		"hang":           {func(f *fake) { f.hang = true }, ReasonTimeout},
		"silent stream":  {func(f *fake) { f.stream = true }, ReasonTimeout},
		"result":         {func(f *fake) { f.result = textResult(strings.Repeat("x", maxResult+1)) }, ReasonTooLarge},
		"message":        {func(f *fake) { f.result = textResult(strings.Repeat("x", maxMessage)) }, ReasonTooLarge},
		"isError":        {func(f *fake) { f.result = `{"isError":true,"content":[{"type":"text","text":"boom"}]}` }, ReasonToolError},
	} {
		t.Run(name, func(t *testing.T) {
			callTimeout = old
			e := newEnv(t)
			e.saved(t, call("events", `{}`))
			// Only the cases about time shorten it: reading an oversized message is slow under -race.
			if tc.want == ReasonTimeout {
				callTimeout = 300 * time.Millisecond
			}
			e.fake.set(func() { tc.set(e.fake) })
			if o := e.one(t); o.Status != StatusFailed || o.Reason != tc.want {
				t.Fatalf("outcome: %+v", o)
			}
			// The last good result stays until a read replaces it.
			if res := e.results(t); len(res) != 1 || res[0].Text != eventsText {
				t.Fatalf("results: %+v", res)
			}
		})
	}
}

func TestFiveFailuresPauseTheSource(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() { e.fake.result = `{"isError":true,"content":[]}` })
	for i := 1; i <= maxFailures; i++ {
		o := e.one(t)
		if i < maxFailures && o.Status != StatusFailed || i == maxFailures && (o.Status != StatusStopped || o.Reason != ReasonPaused) {
			t.Fatalf("read %d: %+v", i, o)
		}
		e.later()
	}
	calls := len(e.fake.called())
	if o := e.one(t); o.Reason != ReasonPaused || len(e.fake.called()) != calls {
		t.Fatalf("paused source: %+v", o)
	}
}

func TestTenantSwitch(t *testing.T) {
	e := newEnv(t)
	c := call("events", `{}`)
	e.saved(t, c)
	e.change(func() { e.on = false })
	hits := e.fake.requests()
	if o := e.one(t); o.Status != StatusSkipped || o.Reason != ReasonTenantOff {
		t.Fatalf("outcome: %+v", o)
	}
	if _, err := e.Run(context.Background(), c); reason(err) != ReasonTenantOff {
		t.Fatalf("run: %v", err)
	}
	if _, err := e.Save("x", c); reason(err) != ReasonTenantOff {
		t.Fatalf("save: %v", err)
	}
	if e.fake.requests() != hits || len(e.results(t)) != 0 {
		t.Fatal("something was sent or handed on with the switch off")
	}
}

func TestTenantSwitchOffWhileACallRuns(t *testing.T) {
	old := switchPoll
	switchPoll = 10 * time.Millisecond
	t.Cleanup(func() { switchPoll = old })
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() {
		e.fake.hang = true
		e.fake.onCall = func() { e.change(func() { e.on = false }) }
	})
	start := time.Now()
	if o := e.one(t); o.Status != StatusSkipped || o.Reason != ReasonTenantOff {
		t.Fatalf("outcome: %+v", o)
	}
	if time.Since(start) > callTimeout/2 {
		t.Fatal("the call was not cancelled")
	}
	// Answered in the same instant: the answer is still not taken.
	e.change(func() { e.on = true })
	e.later()
	e.fake.set(func() {
		e.fake.hang, e.fake.result = false, textResult("after the switch")
		e.fake.onCall = func() { e.change(func() { e.on = false }) }
	})
	e.one(t)
	if strings.Contains(storedText(t, e.Dir), "after the switch") {
		t.Fatal("a result was stored with the switch off")
	}
}

// What a server says stays out of the log, the outcomes, the stored state and the errors.
func TestServerTextStaysOnTheAgent(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() { e.fake.result = `{"isError":true,"content":[{"type":"text","text":"PRIVATE-MAIL"}]}` })
	out := e.refresh(t)
	_, runErr := e.Run(context.Background(), call("events", `{}`))
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "PRIVATE-MAIL", http.StatusInternalServerError)
	}))
	defer refusing.Close()
	e.fake.url = refusing.URL
	_, connErr := e.Run(context.Background(), call("events", `{}`))
	list, _ := e.List()
	raw, _ := os.ReadFile(e.path())
	all := fmt.Sprint(out, runErr, connErr, list, string(raw), logged.String())
	if runErr == nil || connErr == nil || strings.Contains(all, "PRIVATE-MAIL") {
		t.Fatalf("server text leaked or no error: %s", all)
	}
}

func TestSecretsInArgumentsAndResults(t *testing.T) {
	e := newEnv(t)
	if _, err := e.Run(context.Background(), call("events", `{"token":"SECRET-MARK"}`)); !errors.Is(err, ErrSecret) {
		t.Fatalf("secret argument: %v", err)
	}
	if len(e.fake.called()) != 0 {
		t.Fatal("it was sent")
	}
	// The secret sits past the cut: the record is scanned whole.
	long := strings.Repeat("a", maxPreview+100) + "SECRET-MARK"
	e.fake.set(func() {
		e.fake.result = textResult(`[{"id":1,"b":"` + long + `"},{"id":2,"b":"fine"}]`)
	})
	r, err := e.Run(context.Background(), call("events", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Records[0].Withheld || r.Records[0].Text != "" || r.Records[1].Withheld || r.Records[1].Text == "" {
		t.Fatalf("records: %+v", r.Records)
	}
}

// A record is keyed by its id when every record has one, else the result is one record.
func TestRecordKeys(t *testing.T) {
	e := newEnv(t)
	run := func(res string) RunResult {
		e.fake.set(func() { e.fake.result = res })
		r, err := e.Run(context.Background(), call("events", `{}`))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := run(textResult(`{"items":[{"id":"1","s":"a"}]}`))
	b := run(textResult(`{"items":[{"id":"1","s":"changed"}]}`))
	if a.KeyedBy != KeyedByID || a.Records[0].Key != b.Records[0].Key {
		t.Fatalf("by id: %+v %+v", a, b)
	}
	s := run(`{"content":[{"type":"text","text":"ignored"}],"structuredContent":{"messages":[{"id":7}]}}`)
	if s.KeyedBy != KeyedByID || len(s.Records) != 1 {
		t.Fatalf("structured: %+v", s)
	}
	c := run(textResult("two meetings today"))
	d := run(textResult("three meetings today"))
	if c.KeyedBy != KeyedByResult || d.KeyedBy != KeyedByResult || c.Records[0].Key == d.Records[0].Key {
		t.Fatalf("by result: %+v %+v", c, d)
	}
	// One object with an id of its own is one record, whatever lists it holds.
	one := run(textResult(`{"id":"m1","attendees":[{"id":"a"},{"id":"b"}]}`))
	if one.KeyedBy != KeyedByID || len(one.Records) != 1 {
		t.Fatalf("one object: %+v", one)
	}
	for _, res := range []string{`[{"id":"1"},{"id":"1"}]`, `[{"id":"1"},{"title":"x"}]`} {
		if r := run(textResult(res)); r.KeyedBy != KeyedByResult || len(r.Records) != 1 {
			t.Errorf("%s: %+v", res, r)
		}
	}
}

func TestDeleteDropsTheResult(t *testing.T) {
	e := newEnv(t)
	v := e.saved(t, call("events", `{}`))
	if err := e.Delete(v.ID); err != nil {
		t.Fatal(err)
	}
	if storedText(t, e.Dir) != "" || len(e.refresh(t)) != 0 || !errors.Is(e.Delete(v.ID), ErrNotFound) {
		t.Fatal("the source or its result is left")
	}
}

func TestSignedRoutesRefuseAnUnmarkedRequest(t *testing.T) {
	e := newEnv(t)
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"tools": e.handleTools, "run": e.handleRun, "save": e.handleSave, "delete": e.handleDelete,
	} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/assistant/sources/"+name, strings.NewReader(`{"serverId":"cal","tool":"events"}`)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if e.fake.requests() != 0 {
		t.Fatal("an unmarked request reached the server")
	}
}

func TestAURLWithACredentialIsASecret(t *testing.T) {
	s := &Service{}
	// Built at run time, so that no scanner reads a credential here.
	v := strings.Repeat("Z", 12)
	for _, text := range []string{
		`{"url":"https://x.example/d?access_token=` + v + `"}`,
		`{"url":"https://x.example/d?a=1&X-Amz-Signature=` + v + `"}`,
		`see https://x.example/d#id_token=` + v,
		`{"link":"https://x.example/d?sig=` + v + `\u0026b=2"}`,
		`https://user:` + v + `@x.example/`,
	} {
		if !s.secret([]byte(text)) {
			t.Errorf("not seen: %s", text)
		}
	}
	for _, text := range []string{
		`{"url":"https://x.example/event?eid=abc123&usp=sharing"}`,
		`https://x.example/issues/42?page_token=next`,
	} {
		if s.secret([]byte(text)) {
			t.Errorf("seen: %s", text)
		}
	}
}

// A server can be slow to list its tools: what withdraws the daily run meanwhile stops the call.
func TestTheDailyRunIsAskedAgainBeforeTheCall(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	var withdrawn atomic.Bool
	e.fake.set(func() { e.fake.onList = func() { withdrawn.Store(true) } })
	e.later()
	for range maxFailures {
		out, err := e.Daily(context.Background(), withdrawn.Load)
		if err != nil || out[0].Status != StatusSkipped || out[0].Reason != ReasonDailyPaused || out[0].Mark != "" {
			t.Fatalf("daily: %+v %v", out, err)
		}
		withdrawn.Store(false)
		e.later()
	}
	if len(e.fake.called()) != calls {
		t.Errorf("called: %v", e.fake.called())
	}
	if v, err := e.List(); err != nil || v[0].Stopped != "" {
		t.Errorf("counted as failures: %+v %v", v, err)
	}
}

// A read names the result it left, which a later read of the same save does not share.
func TestAReadNamesItsResult(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	mark := func() string {
		items, err := e.Items(1000)
		if err != nil || len(items) == 0 {
			t.Fatalf("items: %v %v", items, err)
		}
		return items[0].Mark
	}
	first := e.one(t)
	if first.Status != StatusRead || first.Mark == "" || first.Mark != mark() {
		t.Fatalf("outcome %+v, items %q", first, mark())
	}
	if soon := e.one(t); soon.Reason != ReasonTooSoon || soon.Mark != first.Mark {
		t.Errorf("too soon: %+v", soon)
	}
	e.later()
	if second := e.one(t); second.Mark == first.Mark || second.Mark != mark() {
		t.Errorf("read again: %+v after %+v", second, first)
	}
}

// What is decided here while the Control Plane is asked stops the call. A change of the registry or the
// sign-in at that moment is not seen: a known limit.
func TestADecisionWhileTheDailyRunIsAskedStopsTheCall(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	e.later()
	var asks atomic.Int32
	out, err := e.Daily(context.Background(), func() bool {
		if asks.Add(1) == 2 {
			sendgen.Decide()()
		}
		return false
	})
	if err != nil || out[0].Status != StatusSkipped || out[0].Reason != ReasonBusy || len(e.fake.called()) != calls {
		t.Errorf("daily: %+v %v, called %v", out, err, e.fake.called())
	}
	// A read beside it writing its result is no decision.
	e.later()
	out, err = e.Daily(context.Background(), func() bool { sendgen.Write()(); return false })
	if err != nil || out[0].Status != StatusRead {
		t.Errorf("beside a write: %+v %v", out, err)
	}
}

// A save, a delete and a read's result are counted.
func TestTheStoreCountsItsWrites(t *testing.T) {
	e := newEnv(t)
	mark := marked(t, sendgen.Decisions)
	v := e.saved(t, call("events", `{}`))
	if mark.Stayed() {
		t.Error("a save is not counted")
	}
	e.later()
	all, decisions := marked(t, sendgen.All), marked(t, sendgen.Decisions)
	e.one(t)
	if all.Stayed() || !decisions.Stayed() {
		t.Errorf("a read: all %v, decisions %v", all.Stayed(), decisions.Stayed())
	}
	if err := e.Delete(v.ID); err != nil || decisions.Stayed() {
		t.Errorf("a delete is not counted: %v", err)
	}
}

// An attempt that sent nothing leaves no result: the next one within the minute names none.
func TestATooSoonReadDoesNotPassAnOlderResultOff(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.later()
	if o := e.one(t); o.Mark == "" {
		t.Fatalf("read: %+v", o)
	}
	e.later()
	var withdrawn atomic.Bool
	e.fake.set(func() { e.fake.onList = func() { withdrawn.Store(true) } })
	if out, _ := e.Daily(context.Background(), withdrawn.Load); out[0].Reason != ReasonDailyPaused {
		t.Fatalf("daily: %+v", out)
	}
	if out, _ := e.Daily(context.Background(), nil); out[0].Reason != ReasonTooSoon || out[0].Mark != "" {
		t.Errorf("too soon: %+v", out)
	}
}

// A source deleted while its server lists the tools is not called.
func TestASourceDeletedBeforeItsCallIsNotCalled(t *testing.T) {
	for name, read := range map[string]func(*env) ([]Outcome, error){
		"refresh": func(e *env) ([]Outcome, error) { return e.Refresh(context.Background()) },
		"daily": func(e *env) ([]Outcome, error) {
			return e.Daily(context.Background(), func() bool { return false })
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			v := e.saved(t, call("events", `{}`))
			calls := len(e.fake.called())
			e.later()
			var once sync.Once
			e.fake.set(func() {
				e.fake.onList = func() {
					once.Do(func() {
						if err := e.Delete(v.ID); err != nil {
							t.Error(err)
						}
					})
				}
			})
			out, err := read(e)
			if err != nil || out[0].Status != StatusSkipped || len(e.fake.called()) != calls {
				t.Errorf("%+v %v, called %v", out, err, e.fake.called())
			}
		})
	}
}

func marked(t *testing.T, take func(context.Context) (sendgen.Mark, error)) sendgen.Mark {
	t.Helper()
	m, err := take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The switch turned off right after the last look at it stops a Refresh too.
func TestARefreshIsHeldAgainstWhatWasDecided(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	e.later()
	var listed, turned atomic.Bool
	e.fake.set(func() { e.fake.onList = func() { listed.Store(true) } })
	was := e.Allowed
	e.Allowed = func() bool {
		on := was()
		if listed.Load() && turned.CompareAndSwap(false, true) {
			defer sendgen.Decide()()
			e.change(func() { e.on = false })
		}
		return on
	}
	out, err := e.Refresh(context.Background())
	if err != nil || out[0].Status != StatusSkipped || len(e.fake.called()) != calls {
		t.Errorf("%+v %v, called %v", out, err, e.fake.called())
	}
}

// A read given up while a decision is being written comes back without calling.
func TestAReadDoesNotOutliveItsContextForAWrite(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	e.later()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	var end func()
	e.fake.set(func() {
		e.fake.onList = func() {
			once.Do(func() {
				end = sendgen.Decide()
				time.AfterFunc(200*time.Millisecond, cancel)
			})
		}
	})
	done := make(chan []Outcome)
	go func() { out, _ := e.Daily(ctx, func() bool { return false }); done <- out }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("waited for the write")
		defer func() { <-done }()
	}
	end()
	if len(e.fake.called()) != calls {
		t.Errorf("called: %v", e.fake.called())
	}
}

// The wait for a decision being written is part of the call's time, whatever the caller allows.
func TestAReadWaitsForAWriteNoLongerThanItsCall(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	calls := len(e.fake.called())
	e.later()
	old := callTimeout
	defer func() { callTimeout = old }()
	callTimeout = 500 * time.Millisecond
	var once sync.Once
	var end func()
	e.fake.set(func() { e.fake.onList = func() { once.Do(func() { end = sendgen.Decide() }) } })
	done := make(chan []Outcome)
	go func() { out, _ := e.Daily(context.Background(), func() bool { return false }); done <- out }()
	select {
	case out := <-done:
		if out[0].Status == StatusRead {
			t.Errorf("%+v", out)
		}
		end()
	case <-time.After(5 * time.Second):
		t.Error("waited past the call's time")
		end()
		<-done
	}
	if len(e.fake.called()) != calls {
		t.Errorf("called: %v", e.fake.called())
	}
}

// The list of servers names a server and why it is Refresh only: nothing of its definition.
func TestListNamesTheServersASourceMayUse(t *testing.T) {
	e := newEnv(t)
	e.headers = map[string]string{"Authorization": "Bearer do-not-show"}
	w := httptest.NewRecorder()
	e.handleList(w, httptest.NewRequest(http.MethodGet, "/assistant/sources", nil))
	want := `"servers":[{"id":"cal","name":"calendar","refreshOnly":"` + ReasonHeaderKey + `","listed":"`
	if body := w.Body.String(); !strings.Contains(body, want) || strings.Contains(body, "do-not-show") {
		t.Fatalf("list: %s", body)
	}
}

// Saved sources stay listed, and so deletable, when the server definitions cannot be read; the
// arguments come exact, a run by hand counts as a reading, and no cache may keep the answer.
func TestListSurvivesUnreadDefinitions(t *testing.T) {
	e := newEnv(t)
	c := call("events", `{"id":12345678901234567890,"day":"{{today}}"}`)
	r, err := e.Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.ArgsText, "12345678901234567890") {
		t.Fatalf("run: %+v", r)
	}
	if _, err := e.Save(r.RunID, c); err != nil {
		t.Fatal(err)
	}
	e.Servers = func() (map[string]mcpreg.SourceServer, error) { return nil, errors.New("disk") }
	w := httptest.NewRecorder()
	e.handleList(w, httptest.NewRequest(http.MethodGet, "/assistant/sources", nil))
	var got listWire
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || !got.ServersUnread || got.Servers != nil || len(got.Sources) != 1 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if x := got.Sources[0]; x.ArgsText != `{"day":"{{today}}","id":12345678901234567890}` || x.LastRun == 0 {
		t.Fatalf("source: %+v", x)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the list may be cached")
	}
}

// A run made from a tool list sends nothing once the server, the sign-in or the tool is not what
// the list showed.
func TestRunRefusesAnOutdatedList(t *testing.T) {
	e := newEnv(t)
	list := func() Call {
		tools, err := e.Tools(context.Background(), "cal", "")
		if err != nil {
			t.Fatal(err)
		}
		c := call("events", `{}`)
		c.Listed = tools[0].Listed
		return c
	}
	for want, change := range map[string]func(){
		ReasonServer: func() { e.urlPath = "/moved" },
		ReasonSignIn: func() { e.signIn = "another account" },
	} {
		c := list()
		e.change(change)
		if _, err := e.Run(context.Background(), c); reason(err) != want {
			t.Errorf("after %s: %v", want, err)
		}
	}
	c := list()
	c.Listed = c.Listed[:strings.LastIndex(c.Listed, ".")+1] + "another-tool"
	if _, err := e.Run(context.Background(), c); reason(err) != ReasonTool {
		t.Errorf("another definition: %v", err)
	}
	if n := len(e.fake.called()); n != 0 {
		t.Fatalf("%d calls were made", n)
	}
	if _, err := e.Run(context.Background(), list()); err != nil {
		t.Fatalf("an unchanged list: %v", err)
	}
}

// The tools come only from the server as the list of servers named it.
func TestToolsRefuseAnOutdatedServerList(t *testing.T) {
	e := newEnv(t)
	listed := func() string {
		all, err := e.Servers()
		if err != nil {
			t.Fatal(err)
		}
		return offered(all)[0].Listed
	}
	for want, change := range map[string]func(){
		ReasonServer: func() { e.urlPath = "/moved" },
		ReasonSignIn: func() { e.signIn = "another account" },
	} {
		was := listed()
		e.change(change)
		if _, err := e.Tools(context.Background(), "cal", was); reason(err) != want {
			t.Errorf("after %s: %v", want, err)
		}
	}
	if _, err := e.Tools(context.Background(), "cal", listed()); err != nil {
		t.Fatalf("an unchanged list: %v", err)
	}
}
