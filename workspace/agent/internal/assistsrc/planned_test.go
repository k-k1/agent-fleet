package assistsrc

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// readEnv is planEnv with the planner wired in, as the Agent has it.
func readEnv(t *testing.T) (*env, *planner) {
	t.Helper()
	was := joinEdits
	joinEdits = time.Hour // the tests make the plans themselves
	t.Cleanup(func() { joinEdits = was })
	e, p := planEnv(t)
	e.Write = func(bool) ModelCall { return p.write }
	return e, p
}

func (e *env) items(t *testing.T) []Item {
	t.Helper()
	items, err := e.Items(1000)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestAReadFollowsThePlan(t *testing.T) {
	e, p := readEnv(t)
	out := e.refresh(t)
	if len(out) != 1 || out[0].Status != StatusRead || out[0].Tool != "find" || len(p.inputs) != 1 {
		t.Fatalf("outcomes = %+v, %d calls", out, len(p.inputs))
	}
	if len(e.items(t)) == 0 {
		t.Error("no records")
	}
	if list, err := e.List(); err != nil || len(list) != 0 {
		t.Errorf("the list of hand sources = %+v, %v", list, err)
	}
	views, err := e.Switches()
	if err != nil || len(views) != 1 || len(views[0].Calls) != 1 {
		t.Fatalf("views = %+v, %v", views, err)
	}
	if c := views[0].Calls[0]; c.Tool != "find" || c.Note != "events since yesterday" || c.LastRun == 0 || c.Waiting || !strings.Contains(c.ArgsText, "{{today-1:start}}") {
		t.Errorf("call = %+v", c)
	}
	// The same plan again keeps the source: no call to the model, the same save.
	id := out[0].SourceID
	e.later()
	if out = e.refresh(t); len(out) != 1 || out[0].SourceID != id || len(p.inputs) != 1 {
		t.Errorf("again: %+v, %d calls", out, len(p.inputs))
	}
}

// Nothing of a server is read or used once the consent to it is gone.
func TestAPlanStandsOnlyOnItsConsent(t *testing.T) {
	for name, withdraw := range map[string]func(e *env) error{
		"off":     func(e *env) error { return e.Switch("cal", false, "") },
		"stopped": func(e *env) error { return e.StopTool("cal", "find", true) },
		"vendor":  func(e *env) error { e.change(func() { e.vendor.Route = "elsewhere" }); return nil },
		"server":  func(e *env) error { e.change(func() { e.urlPath = "/moved" }); return nil },
		"tenant":  func(e *env) error { e.change(func() { e.on = false }); return nil },
	} {
		e, _ := readEnv(t)
		e.refresh(t)
		if err := withdraw(e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if items := e.items(t); len(items) != 0 {
			t.Errorf("%s: %d records stay", name, len(items))
		}
		if ids, err := e.Readable(); err != nil || len(ids) != 0 {
			t.Errorf("%s: readable = %v, %v", name, ids, err)
		}
		e.later()
		before := len(e.fake.called())
		e.refresh(t)
		if got := len(e.fake.called()); got != before {
			t.Errorf("%s: %d calls after", name, got-before)
		}
	}
}

func TestAStoppedToolIsNotPlannedUntilAllowed(t *testing.T) {
	e, p := readEnv(t)
	e.refresh(t)
	if err := e.StopTool("cal", "find", true); err != nil {
		t.Fatal(err)
	}
	e.later()
	e.refresh(t)
	if len(p.inputs) != 1 { // no usable tool is left: no call
		t.Fatalf("%d calls: %s", len(p.inputs), p.inputs[len(p.inputs)-1])
	}
	if err := e.StopTool("cal", "find", false); err != nil {
		t.Fatal(err)
	}
	e.change(func() { e.at = e.at.Add(48 * time.Hour) })
	if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusRead {
		t.Errorf("after allowing it again: %+v", out)
	}
}

func TestTenCallsInAll(t *testing.T) {
	var f file
	e, _ := readEnv(t)
	var switches switchFile
	switches.Servers = map[string]switchEntry{}
	for i := range 5 {
		id := "s" + strconv.Itoa(i)
		switches.Servers[id] = switchEntry{On: true, ServerHash: "h", Vendor: testVendor}
		for o := range maxPlanCalls {
			f.Sources = append(f.Sources, Source{ID: id + "." + strconv.Itoa(o), ServerID: id, ServerHash: "h", Planned: true, Order: o})
		}
	}
	if err := writeJSONFile(e.switchPath(), switches); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	vendor := e.vendor
	e.mu.Unlock()
	e.Vendor = func() (Vendor, bool) { return vendor, true }
	ok, err := e.standingLocked(f)
	if err != nil || len(ok) != maxPlannedCalls {
		t.Fatalf("standing = %d, %v", len(ok), err)
	}
	// Every server's first two before any third.
	for i := range 5 {
		if id := "s" + strconv.Itoa(i); !ok[id+".0"] || !ok[id+".1"] || ok[id+".2"] {
			t.Errorf("%s: %v", id, ok)
		}
	}
}

func TestTheSwitchNamesTheVendor(t *testing.T) {
	e := newEnv(t)
	e.fake.set(func() { e.fake.tools = []string{searchTool} })
	other := Vendor{Kind: "claude", Route: "elsewhere"}
	if err := e.Service.Switch("cal", true, e.server1(t).Listed, other); !errors.Is(err, ErrVendor) {
		t.Errorf("another vendor: %v", err)
	}
	e.Vendor = nil
	if err := e.Service.Switch("cal", true, e.server1(t).Listed, testVendor); !errors.Is(err, ErrVendor) {
		t.Errorf("no vendor: %v", err)
	}
}

// Changes made one after another make one call.
func TestEditsAreJoined(t *testing.T) {
	was := joinEdits
	joinEdits = 100 * time.Millisecond
	t.Cleanup(func() { joinEdits = was })
	e := newEnv(t)
	e.fake.set(func() { e.fake.tools = []string{searchTool} })
	made := make(chan string, 8)
	e.Write = func(bool) ModelCall {
		return func(_ context.Context, _ Vendor, _, input string, _ func() error) (string, error) {
			made <- input
			return goodPlan, nil
		}
	}
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"a", "b", "the last"} {
		if err := e.SetWords("cal", words); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case in := <-made:
		if !strings.Contains(in, "the last") {
			t.Errorf("input = %s", in)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no plan")
	}
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		views, err := e.Switches()
		if err != nil {
			t.Fatal(err)
		}
		if len(views[0].Calls) == 1 && views[0].Plan == "" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("view = %+v", views[0])
		}
	}
	if len(made) != 0 {
		t.Errorf("%d more calls", len(made))
	}
}

// A server that is read only on Refresh is not even started by the daily run.
func TestTheDailyRunDoesNotPlanARefreshOnlyServer(t *testing.T) {
	e := newEnv(t)
	e.headers = map[string]string{"Authorization": "x"}
	e.fake.set(func() { e.fake.tools = []string{searchTool} })
	e.Write = func(bool) ModelCall {
		t.Error("a plan was asked for")
		return nil
	}
	was := joinEdits
	joinEdits = time.Hour
	t.Cleanup(func() { joinEdits = was })
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	if out, err := e.Daily(context.Background(), nil); err != nil || len(out) != 0 {
		t.Errorf("daily = %+v, %v", out, err)
	}
}

// Dates that fitted the schema when planned are checked again with the day of the read.
func TestAPlannedCallIsCheckedWithTheDaysDates(t *testing.T) {
	e, p := readEnv(t)
	e.fake.set(func() {
		e.fake.tools = []string{strings.Replace(searchTool, `"since":{"type":"string"}`, `"since":{"type":"string","pattern":"^2027-03-(09|10)"}`, 1)}
	})
	if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusRead {
		t.Fatalf("on the day of the plan: %+v, %d calls", out, len(p.inputs))
	}
	e.change(func() { e.at = e.at.Add(72 * time.Hour) })
	before := len(e.fake.called())
	if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusFailed || len(e.fake.called()) != before {
		t.Errorf("three days on: %+v", out)
	}
}
