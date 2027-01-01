package assistsrc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
)

// changeAfter makes the registry move right after its next look: what was true when a call was
// checked is not when its outcome is about to be used.
func (e *env) changeAfter(move func()) {
	next := e.Servers
	var armed atomic.Bool
	armed.Store(true)
	e.Servers = func() (map[string]mcpreg.SourceServer, error) {
		out, err := next()
		if armed.Swap(false) {
			e.change(move)
		}
		return out, err
	}
}

func TestNothingIsSentOnceTheSignInMovedAfterTheList(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	sent := len(e.fake.called())
	e.fake.set(func() { e.fake.onList = func() { e.change(func() { e.signIn = "another" }) } })
	if o := e.one(t); o.Status != StatusStopped || o.Reason != ReasonSignIn {
		t.Fatalf("outcome: %+v", o)
	}
	e.fake.set(func() { e.fake.onList = func() { e.change(func() { e.signIn = "a third" }) } })
	if _, err := e.Run(context.Background(), call("events", `{}`)); !errors.Is(err, Failure(ReasonSignIn)) {
		t.Fatalf("run: %v", err)
	}
	if got := len(e.fake.called()); got != sent {
		t.Fatalf("%d calls were sent after the sign-in moved", got-sent)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer other.Close()
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() { e.fake.redirect = other.URL })
	if o := e.one(t); o.Status != StatusFailed {
		t.Fatalf("outcome: %+v", o)
	}
	if _, err := e.Run(context.Background(), call("events", `{}`)); err == nil || reached.Load() != 0 {
		t.Fatalf("err %v, the other address was reached %d times", err, reached.Load())
	}
}

func TestNothingIsShownSavedOrGivenOutOnceSomethingMoved(t *testing.T) {
	signIn := func(e *env) func() { return func() { e.signIn = "another" } }
	off := func(e *env) func() { return func() { e.on = false } }
	for name, move := range map[string]func(*env) func(){"sign-in": signIn, "switch": off} {
		t.Run(name, func(t *testing.T) {
			// A run: moved while the records are being scanned.
			e := newEnv(t)
			problem := e.Problem
			e.Problem = func(s string) string {
				if strings.Contains(s, "standup") {
					e.change(move(e))
				}
				return problem(s)
			}
			if r, err := e.Run(context.Background(), call("events", `{}`)); err == nil {
				t.Fatalf("a preview was shown: %+v", r)
			}
			// A save: moved after its first look.
			e = newEnv(t)
			r, err := e.Run(context.Background(), call("events", `{}`))
			if err != nil {
				t.Fatal(err)
			}
			if name == "sign-in" {
				e.changeAfter(move(e))
			} else {
				allowed := e.Allowed
				var asked atomic.Int32
				e.Allowed = func() bool { return asked.Add(1) == 1 && allowed() }
			}
			if _, err := e.Save(r.RunID, call("events", `{}`)); err == nil {
				t.Fatal("saved")
			}
			if list, _ := e.List(); len(list) != 0 {
				t.Fatalf("sources: %+v", list)
			}
			// The results: moved after the first look.
			e = newEnv(t)
			e.saved(t, call("events", `{}`))
			if name == "sign-in" {
				e.changeAfter(move(e))
			} else {
				allowed := e.Allowed
				var asked atomic.Int32
				e.Allowed = func() bool { return asked.Add(1) == 1 && allowed() }
			}
			if got, err := e.Results(); err != nil || len(got) != 0 {
				t.Fatalf("results: %+v %v", got, err)
			}
			// A read: moved after the look that follows its answer.
			e = newEnv(t)
			e.saved(t, call("events", `{}`))
			e.fake.set(func() {
				e.fake.result = textResult("after the change")
				e.fake.onCall = func() {
					if name == "sign-in" {
						e.changeAfter(move(e))
						return
					}
					allowed := e.Allowed
					var asked atomic.Int32
					// read asks once with the answer in hand; the commit asks again.
					e.Allowed = func() bool { return asked.Add(1) == 1 && allowed() }
				}
			})
			e.one(t)
			if strings.Contains(storedText(t, e.Dir), "after the change") {
				t.Fatal("the answer was stored")
			}
		})
	}
}

// The production scanner does not see a secret behind a quoted JSON name: members are judged.
func TestSecretsInJSONAreFound(t *testing.T) {
	e := newEnv(t)
	e.Problem = memoryx.ReviewTextProblem
	value := strings.Repeat("h7Qz", 6)
	for _, args := range []string{
		`{"password":"` + value + `"}`,
		`{"auth":{"api_key":"` + value + `"}}`,
		`{"list":[{"Client-Secret":"` + value + `"}]}`,
		`{"body":"{\"password\":\"` + value + `\"}"}`,
		`{"token":"` + value + `"}`,
	} {
		if _, err := e.Run(context.Background(), call("events", args)); !errors.Is(err, ErrSecret) {
			t.Errorf("%s: %v", args, err)
		}
	}
	if n := len(e.fake.called()); n != 0 {
		t.Fatalf("%d calls carried a secret", n)
	}
	e.fake.set(func() {
		e.fake.result = textResult(`{"items":[{"id":"a","password":"` + value + `"},{"id":"b","pageToken":"` + value + `"}]}`)
	})
	r, err := e.Run(context.Background(), call("events", `{"pageToken":"`+value+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Records) != 2 || !r.Records[0].Withheld || r.Records[1].Withheld {
		t.Fatalf("records: %+v", r.Records)
	}
	e.fake.set(func() { e.fake.result = textResult(`note: {"password":"` + value + `"} trailing`) })
	if r, err = e.Run(context.Background(), call("events", `{}`)); err != nil || !r.Records[0].Withheld {
		t.Fatalf("text that does not parse: %+v %v", r, err)
	}
}

func TestTheResultLimitCoversTextAndStructuredTogether(t *testing.T) {
	e := newEnv(t)
	part := strings.Repeat("x", 200<<10)
	e.fake.set(func() {
		e.fake.result = `{"content":[{"type":"text","text":"` + part + `"}],"structuredContent":{"v":"` + part + `"}}`
	})
	if _, err := e.Run(context.Background(), call("events", `{}`)); !errors.Is(err, Failure(ReasonTooLarge)) {
		t.Fatalf("run: %v", err)
	}
}

func TestKeysBelongToOneSavedCallAndOneKeying(t *testing.T) {
	answer := mcpc.Answer{Text: `[{"id":"1"}]`}
	_, a, _ := records(identity("cal", "events", []byte(`{"calendar":"home"}`)), answer)
	_, b, _ := records(identity("cal", "events", []byte(`{"calendar":"work"}`)), answer)
	if a[0].Key == b[0].Key {
		t.Fatal("two calls share a key")
	}
	source := identity("cal", "events", []byte(`{}`))
	_, byID, _ := records(source, mcpc.Answer{Text: `{"id":"1"}`})
	_, whole, _ := records(source, mcpc.Answer{Text: "s1"})
	if byID[0].Key == whole[0].Key {
		t.Fatal("a text and an id share a key")
	}
	_, x, _ := records(source, mcpc.Answer{Text: "a\n{}"})
	_, y, _ := records(source, mcpc.Answer{Text: "a", Structured: []byte(`{}`)})
	if x[0].Key == y[0].Key {
		t.Fatal("text and structured form run together")
	}
}

func TestADayThatStartsLateOrNotAtAll(t *testing.T) {
	fill := func(zone, day, args string) (string, error) {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		now, err := time.ParseInLocation("2006-01-02 15:04", day+" 12:00", loc)
		if err != nil {
			t.Fatal(err)
		}
		b, err := dated([]byte(args), now, loc)
		return string(b), err
	}
	// Summer time starts at midnight there: 00:00 does not exist on the 6th.
	got, err := fill("America/Santiago", "2026-09-06", `{"a":"{{today}}","b":"{{today:start}}","c":"{{today-1:end}}","d":"{{today:end}}"}`)
	want := `{"a":"2026-09-06","b":"2026-09-06T01:00:00-03:00","c":"2026-09-05T23:59:59-04:00","d":"2026-09-06T23:59:59-03:00"}`
	if err != nil || got != want {
		t.Fatalf("%s %v", got, err)
	}
	// Samoa skipped the 30th of December 2011 whole.
	if got, err := fill("Pacific/Apia", "2011-12-29", `{"a":"{{today+1:start}}"}`); !errors.Is(err, errNoDay) {
		t.Fatalf("%s %v", got, err)
	}
}

func TestASaveThatCannotWriteKeepsTheEarlierResult(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() { e.fake.result = textResult("newer") })
	r, err := e.Run(context.Background(), call("events", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	// The results folder stays writable, the folder of sources.json does not.
	if err := os.Chmod(e.Dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.Dir, 0o700) })
	if _, err := e.Save(r.RunID, call("events", `{}`)); err == nil {
		t.Skip("the folder is writable all the same (root)")
	}
	files, _ := filepath.Glob(filepath.Join(e.Dir, "results", "*"))
	if got := e.results(t); len(got) != 1 || got[0].Text != eventsText || len(files) != 1 {
		t.Fatalf("results %+v, files %v", got, files)
	}
	if err := os.Chmod(e.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Save(r.RunID, call("events", `{}`)); err != nil {
		t.Fatalf("again: %v", err)
	}
	files, _ = filepath.Glob(filepath.Join(e.Dir, "results", "*"))
	if got := e.results(t); len(got) != 1 || got[0].Text != "newer" || len(files) != 1 {
		t.Fatalf("results %+v, files %v", got, files)
	}
}

func TestAToolThatChangedDuringARunByHandGivesNoRun(t *testing.T) {
	e := newEnv(t)
	changed := strings.Replace(readTool, `"type":"object"`, `"type":"object","title":"v2"`, 1)
	e.fake.set(func() {
		e.fake.announce = true
		e.fake.onCall = func() { e.fake.set(func() { e.fake.tools = []string{changed} }) }
	})
	if r, err := e.Run(context.Background(), call("events", `{}`)); !errors.Is(err, Failure(ReasonTool)) {
		t.Fatalf("run: %+v %v", r, err)
	}
	// Announced and unchanged: the answer counts.
	e.fake.set(func() { e.fake.tools, e.fake.onCall = []string{readTool}, nil })
	e.saved(t, call("events", `{}`))
	if o := e.one(t); o.Status != StatusRead {
		t.Fatalf("outcome: %+v", o)
	}
}

func TestTheStructuredFormIsScannedWithoutTheText(t *testing.T) {
	e := newEnv(t)
	e.Problem = memoryx.ReviewTextProblem
	e.fake.set(func() {
		e.fake.result = `{"content":[{"type":"text","text":"Result summary"}],"structuredContent":{"cookie":"` +
			strings.Repeat("h7Qz", 6) + `"}}`
	})
	r, err := e.Run(context.Background(), call("events", `{}`))
	if err != nil || len(r.Records) != 1 || !r.Records[0].Withheld || r.Records[0].Text != "" {
		t.Fatalf("%+v %v", r, err)
	}
}

// The switch going off at any of the registry looks of a save or a read stops what follows it.
func TestNothingIsPublishedAfterTheLastLookAtTheSwitch(t *testing.T) {
	offAt := func(e *env, n int32) {
		next := e.Servers
		var looks atomic.Int32
		e.Servers = func() (map[string]mcpreg.SourceServer, error) {
			out, err := next()
			if looks.Add(1) == n {
				e.change(func() { e.on = false })
			}
			return out, err
		}
	}
	for n := int32(1); n <= 2; n++ {
		e := newEnv(t)
		r, err := e.Run(context.Background(), call("events", `{}`))
		if err != nil {
			t.Fatal(err)
		}
		offAt(e, n)
		if _, err := e.Save(r.RunID, call("events", `{}`)); err == nil {
			t.Fatalf("saved, off at look %d", n)
		}
		files, _ := filepath.Glob(filepath.Join(e.Dir, "results", "*"))
		if list, _ := e.List(); len(list) != 0 || len(files) != 0 {
			t.Fatalf("look %d left %+v %v", n, list, files)
		}
	}
	for n := int32(1); n <= 4; n++ {
		e := newEnv(t)
		e.saved(t, call("events", `{}`))
		e.fake.set(func() { e.fake.result = textResult("after the switch") })
		offAt(e, n)
		e.one(t)
		if strings.Contains(storedText(t, e.Dir), "after the switch") {
			t.Fatalf("stored, off at look %d", n)
		}
	}
}

func TestResultsNothingNamesAreSwept(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	kept, _ := filepath.Glob(filepath.Join(e.Dir, "results", "*"))
	left := []string{filepath.Join(e.Dir, "results", "gone.1.json"), filepath.Join(e.Dir, "results", ".x.af-123")}
	leave := func() {
		for _, p := range left {
			if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A new process over the same folder.
	restart := func() *Service {
		return &Service{Dir: e.Dir, Now: e.Now, Allowed: e.Allowed, Servers: e.Servers, Problem: e.Problem, Zone: e.Zone}
	}
	leave()
	good, _ := os.ReadFile(filepath.Join(e.Dir, "sources.json"))
	_ = os.WriteFile(filepath.Join(e.Dir, "sources.json"), []byte("{broken"), 0o600)
	if _, err := restart().List(); err == nil {
		t.Fatal("a broken file was read")
	}
	if files, _ := filepath.Glob(filepath.Join(e.Dir, "results", "gone.*")); len(files) != 1 {
		t.Fatal("swept without a readable list")
	}
	_ = os.WriteFile(filepath.Join(e.Dir, "sources.json"), good, 0o600)
	if _, err := restart().List(); err != nil {
		t.Fatal(err)
	}
	for _, p := range left {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left", p)
		}
	}
	if _, err := os.Stat(kept[0]); err != nil {
		t.Fatalf("the named result: %v", err)
	}
}

func TestAnEmptyAnswerIsNotASuccessAndEscapesAreNotTooLarge(t *testing.T) {
	e := newEnv(t)
	e.saved(t, call("events", `{}`))
	e.fake.set(func() { e.fake.result = `null` })
	if o := e.one(t); o.Status != StatusFailed {
		t.Fatalf("outcome: %+v", o)
	}
	if res := e.results(t); len(res) != 1 || res[0].Text != eventsText {
		t.Fatalf("results: %+v", res)
	}
	if _, err := e.Run(context.Background(), call("events", `{}`)); err == nil {
		t.Fatal("a run with no result")
	}
	// json.Marshal spells each of these as six bytes.
	e.fake.set(func() { e.fake.result = textResult(strings.Repeat("<", maxResult)) })
	if _, err := e.Run(context.Background(), call("events", `{}`)); err != nil {
		t.Fatalf("a result at the limit: %v", err)
	}
}

func TestADayShownTwice(t *testing.T) {
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatal(err)
	}
	// 00:01 on the 1st of November 2009 went back to 23:01 on the 31st.
	got, err := dated([]byte(`{"a":"{{today:start}}","b":"{{today-1:end}}","c":"{{today:end}}"}`),
		time.Date(2009, 11, 1, 12, 0, 0, 0, loc), loc)
	want := `{"a":"2009-11-01T00:00:00-02:30","b":"2009-10-31T23:59:59-03:30","c":"2009-11-01T23:59:59-03:30"}`
	if err != nil || string(got) != want {
		t.Fatalf("%s %v", got, err)
	}
}
