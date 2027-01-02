package assistsrc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// settle drops the plans that wait for the member's changes to end, as if they had been made.
func (e *env) settle() {
	e.mu2(func() {
		for _, j := range e.jobs {
			j.timer.Stop()
		}
		clear(e.jobs)
	})
}

func (e *env) mu2(fn func()) { e.Service.mu.Lock(); defer e.Service.mu.Unlock(); fn() }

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
	e.settle()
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
		e.settle()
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
	if views, err := e.Switches(); err != nil || views[0].StoppedNotes["find"] != "events since yesterday" {
		t.Errorf("the stopped line = %+v, %v", views, err)
	}
	e.settle()
	e.later()
	e.refresh(t)
	if len(p.inputs) != 1 { // no usable tool is left: no call
		t.Fatalf("%d calls: %s", len(p.inputs), p.inputs[len(p.inputs)-1])
	}
	if err := e.StopTool("cal", "find", false); err != nil {
		t.Fatal(err)
	}
	e.settle()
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
	plans := planFile{Servers: map[string]ServerPlan{}}
	for i := range 5 {
		id := "s" + strconv.Itoa(i)
		switches.Servers[id] = switchEntry{On: true, ServerHash: "h", Vendor: testVendor}
		plan := ServerPlan{ServerHash: "h", Vendor: testVendor}
		for o := range maxPlanCalls {
			tool := "t" + strconv.Itoa(o)
			plan.Calls = append(plan.Calls, PlannedCall{Tool: tool, Args: []byte(`{}`)})
			f.Sources = append(f.Sources, Source{ID: id + "." + strconv.Itoa(o), ServerID: id, Tool: tool, Args: []byte(`{}`), ServerHash: "h", Planned: true, Order: o, Vendor: testVendor, Consent: "0.0"})
		}
		plans.Servers[id] = plan
	}
	if err := writeJSONFile(e.planPath(), plans); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFile(e.switchPath(), switches); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	vendor := e.vendor
	e.mu.Unlock()
	e.Vendor = func() (Vendor, bool) { return vendor, true }
	servers := map[string]mcpreg.SourceServer{}
	d := mcpreg.ServerDef{ID: "x"}
	for i := range 5 {
		id := "s" + strconv.Itoa(i)
		servers[id] = mcpreg.SourceServer{Def: d}
	}
	for i := range f.Sources {
		f.Sources[i].ServerHash = serverHash(d)
	}
	for id, plan := range plans.Servers {
		plan.ServerHash = serverHash(d)
		plans.Servers[id] = plan
		sw := switches.Servers[id]
		sw.ServerHash = serverHash(d)
		switches.Servers[id] = sw
	}
	if err := errors.Join(writeJSONFile(e.planPath(), plans), writeJSONFile(e.switchPath(), switches)); err != nil {
		t.Fatal(err)
	}
	// One that is stopped takes no place.
	spare := slices.Clone(f.Sources)
	spare[0].Stopped = ReasonPaused
	if got, err := e.standingLocked(file{Sources: spare}, servers); err != nil || len(got) != maxPlannedCalls+1 {
		t.Fatalf("with one stopped = %d, %v", len(got), err)
	}
	ok, err := e.standingLocked(f, servers)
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

// An answer that arrives after the consent was taken back is not kept, also when it is given again
// before the answer comes.
func TestAnAnswerAfterOffIsDropped(t *testing.T) {
	for name, during := range map[string]func(e *env) error{
		"off and on": func(e *env) error {
			if err := e.Switch("cal", false, ""); err != nil {
				return err
			}
			return e.Switch("cal", true, e.server1(t).Listed)
		},
		"stopped": func(e *env) error { return e.StopTool("cal", "find", true) },
	} {
		e, _ := readEnv(t)
		var once sync.Once
		e.fake.set(func() {
			e.fake.onCall = func() {
				once.Do(func() {
					if err := during(e); err != nil {
						t.Errorf("%s: %v", name, err)
					}
				})
			}
		})
		if out := e.refresh(t); len(out) != 1 || out[0].Status == StatusRead {
			t.Errorf("%s: %+v", name, out)
		}
		if items := e.items(t); len(items) != 0 {
			t.Errorf("%s: %d records", name, len(items))
		}
	}
}

// A plan made for one vendor is not another's, and an unknown vendor reads nothing.
func TestAPlanIsItsVendors(t *testing.T) {
	e, p := readEnv(t)
	e.refresh(t)
	e.Vendor = func() (Vendor, bool) { return Vendor{}, false }
	e.settle()
	e.later()
	before := len(e.fake.called())
	if out := e.refresh(t); len(out) != 0 || len(e.items(t)) != 0 || len(e.fake.called()) != before {
		t.Errorf("unknown vendor: %+v", out)
	}
	other := Vendor{Kind: "claude", Route: "elsewhere"}
	e.Vendor = func() (Vendor, bool) { return other, true }
	if err := e.Service.Switch("cal", true, e.server1(t).Listed, other); err != nil {
		t.Fatal(err)
	}
	if items := e.items(t); len(items) != 0 {
		t.Errorf("%d records of the other vendor's plan", len(items))
	}
	e.settle()
	// Past the day: this plan is the read's own, one a day.
	e.change(func() { e.at = e.at.Add(48 * time.Hour) })
	if out := e.refresh(t); len(out) != 1 || len(p.inputs) != 2 {
		t.Errorf("after agreeing again: %+v, %d calls", out, len(p.inputs))
	}
}

// A hand source stays replaced when its server is turned off again.
func TestAReplacedHandSourceStaysReplaced(t *testing.T) {
	e, _ := readEnv(t)
	e.saved(t, Call{ServerID: "cal", Tool: "find", Args: []byte(`{"since":"x"}`)})
	e.refresh(t)
	if err := e.Switch("cal", false, ""); err != nil {
		t.Fatal(err)
	}
	e.settle()
	e.later()
	if out := e.refresh(t); len(out) != 0 {
		t.Errorf("off: %+v", out)
	}
}

// A planned file left behind the plan is not read, and the next look at the plan repairs it.
func TestAPlannedFileBehindThePlan(t *testing.T) {
	e, p := readEnv(t)
	e.refresh(t)
	old, err := os.ReadFile(e.plannedPath())
	if err != nil {
		t.Fatal(err)
	}
	p.reply = `{"calls":[{"tool":"find","args":{"since":"new"}}]}`
	if err := e.SetWords("cal", "else"); err != nil {
		t.Fatal(err)
	}
	e.settle()
	e.later()
	e.settle()
	e.change(func() { e.at = e.at.Add(48 * time.Hour) })
	e.refresh(t)
	if err := os.WriteFile(e.plannedPath(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if items := e.items(t); len(items) != 0 {
		t.Errorf("%d records of a call that is not in the plan", len(items))
	}
	e.settle()
	e.later()
	calls := len(p.inputs)
	if out := e.refresh(t); len(out) != 1 || len(p.inputs) != calls || !strings.Contains(e.fake.called()[len(e.fake.called())-1], "new") {
		t.Errorf("repaired: %+v, %v", out, e.fake.called())
	}
}

func TestStopKeepsNothingAboutAnUnknownServer(t *testing.T) {
	e := newEnv(t)
	if err := e.StopTool("nobody", "find", true); err == nil {
		t.Error("stopped a server that is none")
	}
	if _, err := os.Stat(e.switchPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("written: %v", err)
	}
}

// The daily run does not plan from settings that are still being changed. A press does not wait
// for them: a server without a plan is planned at once.
func TestAReadWaitsForTheMembersChanges(t *testing.T) {
	e, p := readEnv(t) // the timer is an hour
	if err := e.SetWords("cal", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Daily(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(p.inputs) != 0 {
		t.Errorf("%d calls while a change waits", len(p.inputs))
	}
	e.refresh(t)
	if len(p.inputs) != 1 || !strings.Contains(p.inputs[0], "first") {
		t.Errorf("a press: %q", p.inputs)
	}
}

// A file of planned calls from before the server was turned off does not come back with it.
func TestOldPlannedCallsDoNotReturnWithTheConsent(t *testing.T) {
	e, _ := readEnv(t)
	e.refresh(t)
	old, err := os.ReadFile(e.plannedPath())
	if err != nil {
		t.Fatal(err)
	}
	first := e.items(t)[0].SourceID
	results := filepath.Join(e.Dir, "results")
	kept := map[string][]byte{}
	all, _ := os.ReadDir(results)
	for _, f := range all {
		kept[f.Name()], _ = os.ReadFile(filepath.Join(results, f.Name()))
	}
	if err := e.Switch("cal", false, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.plannedPath(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, b := range kept {
		if err := os.WriteFile(filepath.Join(results, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	if items := e.items(t); len(items) != 0 {
		t.Errorf("%d old records", len(items))
	}
	e.settle()
	e.later()
	if out := e.refresh(t); len(out) != 1 || out[0].SourceID == first {
		t.Errorf("after on again: %+v", out)
	}
}

// What is checked against the schema is what is sent, though the day turns while tools are listed.
func TestTheCheckedDatesAreTheSentOnes(t *testing.T) {
	e, _ := readEnv(t)
	e.fake.set(func() {
		e.fake.tools = []string{strings.Replace(searchTool, `"since":{"type":"string"}`, `"since":{"type":"string","pattern":"^2027-03-(09|10)"}`, 1)}
	})
	e.refresh(t)
	e.later()
	e.Write = nil // the next list is the read's
	var once sync.Once
	e.fake.set(func() {
		e.fake.onList = func() { once.Do(func() { e.change(func() { e.at = e.at.Add(72 * time.Hour) }) }) }
	})
	if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusRead {
		t.Fatalf("outcomes = %+v", out)
	}
	if sent := e.fake.called()[len(e.fake.called())-1]; !strings.Contains(sent, "2027-03-10") {
		t.Errorf("sent %s", sent)
	}
}

// A withdrawal is stored though the files of the calls cannot be read, and nothing comes back when
// they can again.
func TestAWithdrawalStandsThoughTheCallsCannotBeRemoved(t *testing.T) {
	for _, broken := range []string{"sources.json", "planned.json"} {
		e, _ := readEnv(t)
		e.refresh(t)
		path := filepath.Join(e.Dir, broken)
		old, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := e.Switch("cal", false, ""); err != nil {
			t.Fatalf("%s: off: %v", broken, err)
		}
		var err error
		if old == nil {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, old, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if views, err := e.Switches(); err != nil || views[0].On {
			t.Errorf("%s: still on: %v", broken, err)
		}
		if items := e.items(t); len(items) != 0 {
			t.Errorf("%s: %d records", broken, len(items))
		}
		if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
			t.Fatal(err)
		}
		if items := e.items(t); len(items) != 0 {
			t.Errorf("%s: %d old records after on again", broken, len(items))
		}
	}
}

// A call without a place at the start of a read is not sent in it, though one is free by then.
func TestACallWithoutAPlaceIsNotSent(t *testing.T) {
	e, _ := readEnv(t)
	e.refresh(t)
	e.later()
	f, err := e.loadLocked()
	if err != nil || len(f.Sources) != 1 {
		t.Fatalf("%+v, %v", f, err)
	}
	before := len(e.fake.called())
	if status, reason, _ := e.readOne(context.Background(), f.Sources[0], false, nil, false); status != StatusSkipped || reason != ReasonBusy || len(e.fake.called()) != before {
		t.Errorf("without a place: %s %s", status, reason)
	}
}

// An allowance shows as one only for the definition it was given for.
func TestTheToolListSaysWhichDefinitionIsAllowed(t *testing.T) {
	e := newEnv(t)
	e.fake.set(func() { e.fake.tools = []string{plainTool} })
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	if err := e.Allow(context.Background(), "cal", "search", true, e.listedTool(t, "search")); err != nil {
		t.Fatal(err)
	}
	one := func() ToolView {
		tools, err := e.Tools(context.Background(), "cal", "")
		if err != nil || len(tools) != 1 {
			t.Fatalf("%+v, %v", tools, err)
		}
		return tools[0]
	}
	if v := one(); !v.Allowed || v.Outdated {
		t.Errorf("as allowed: %+v", v)
	}
	e.fake.set(func() {
		e.fake.tools = []string{strings.Replace(plainTool, `{"name"`, `{"description":"v2","name"`, 1)}
	})
	if v := one(); v.Allowed || !v.Outdated {
		t.Errorf("changed since: %+v", v)
	}
}

// A consent taken back while the Control Plane is asked about the pause, which is after the last look
// at the consent itself, still holds the call back.
func TestAWithdrawalDuringTheLastLookStopsThePlannedCall(t *testing.T) {
	for name, c := range map[string]struct {
		tool     string
		withdraw func(e *env) error
	}{
		"off":     {readTool, func(e *env) error { return e.Switch("cal", false, "") }},
		"stopped": {readTool, func(e *env) error { return e.StopTool("cal", "find", true) }},
		"disallowed": {plainTool, func(e *env) error {
			return e.Allow(context.Background(), "cal", "search", false, "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e, p := readEnv(t)
			if c.tool == plainTool {
				e.fake.set(func() { e.fake.tools = []string{plainTool} })
				p.reply = `{"calls":[{"tool":"search","arguments":{},"note":"n"}]}`
				if err := e.Allow(context.Background(), "cal", "search", true, e.listedTool(t, "search")); err != nil {
					t.Fatal(err)
				}
				e.settle()
			}
			if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusRead {
				t.Fatalf("before: %+v", out)
			}
			e.later()
			// No planner in this run: it lists the server too, and the list is the read's cue.
			e.Write = nil
			sent := len(e.fake.called())
			var listed atomic.Bool
			var once sync.Once
			e.fake.set(func() { e.fake.onList = func() { listed.Store(true) } })
			_, err := e.Daily(context.Background(), func() bool {
				if listed.Load() {
					once.Do(func() {
						if err := c.withdraw(e); err != nil {
							t.Error(err)
						}
					})
				}
				return false
			})
			if err != nil {
				t.Fatal(err)
			}
			if !listed.Load() {
				t.Fatal("the read never got as far as the server")
			}
			if got := len(e.fake.called()); got != sent {
				t.Errorf("%d calls went out after the withdrawal", got-sent)
			}
		})
	}
}

// The planner sends nothing once what it would send was changed, its words included.
func TestAChangeDuringTheLastLookStopsThePlanner(t *testing.T) {
	for name, change := range map[string]func(e *env) error{
		"off":     func(e *env) error { return e.Switch("cal", false, "") },
		"stopped": func(e *env) error { return e.StopTool("cal", "find", true) },
		"words":   func(e *env) error { return e.SetWords("cal", "something else") },
	} {
		t.Run(name, func(t *testing.T) {
			e, p := readEnv(t)
			// The fourth time the pause is asked is the model call's own last look.
			looks := 0
			_, err := e.Plan(context.Background(), PlanRequest{ServerID: "cal", Language: "English", Write: p.write,
				Paused: func() bool {
					if looks++; looks == 4 {
						if err := change(e); err != nil {
							t.Error(err)
						}
					}
					return false
				}})
			if looks < 4 || err == nil || len(p.inputs) != 0 {
				t.Errorf("err %v, %d calls to the model", err, len(p.inputs))
			}
		})
	}
}
