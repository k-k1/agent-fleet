package assistsrc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// planner is a fake model: it answers reply and keeps what it was given.
type planner struct {
	reply  string
	inputs []string
	during func()
}

func (p *planner) write(_ context.Context, _, input string) (string, error) {
	p.inputs = append(p.inputs, input)
	if p.during != nil {
		p.during()
	}
	return p.reply, nil
}

const (
	searchTool = `{"name":"find","description":"finds events","annotations":{"readOnlyHint":true},` +
		`"inputSchema":{"type":"object","properties":{"since":{"type":"string"},"max":{"type":"integer"},"box":{"type":"string","enum":["in","out"]}},"required":["since"]}}`
	goodPlan = `{"calls":[{"tool":"find","args":{"since":"{{today-1:start}}","max":5},"note":"events\nsince yesterday"}]}`
)

func planEnv(t *testing.T) (*env, *planner) {
	t.Helper()
	e := newEnv(t)
	e.fake.set(func() { e.fake.tools = []string{searchTool, plainTool, writeTool} })
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	return e, &planner{reply: goodPlan}
}

func (e *env) plan(p *planner, byMember bool) (PlanOutcome, error) {
	return e.Plan(context.Background(), PlanRequest{ServerID: "cal", ByMember: byMember, Write: p.write})
}

func (e *env) stored(t *testing.T) ServerPlan {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	f, err := e.loadPlansLocked()
	if err != nil {
		t.Fatal(err)
	}
	return f.Servers["cal"]
}

func TestPlanGivesTheModelOnlyTheUsableToolsAndTheWords(t *testing.T) {
	e, p := planEnv(t)
	if err := e.SetWords("cal", "standups"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.plan(p, true); err != nil || got != PlanMade {
		t.Fatalf("plan: %v, %v", got, err)
	}
	var in planInput
	if err := json.Unmarshal([]byte(p.inputs[0]), &in); err != nil {
		t.Fatal(err)
	}
	if in.Words != "standups" || len(in.Tools) != 1 || in.Tools[0].Name != "find" {
		t.Errorf("input = %s", p.inputs[0])
	}
	calls := e.stored(t).Calls
	if len(calls) != 1 || string(calls[0].Args) != `{"max":5,"since":"{{today-1:start}}"}` ||
		calls[0].Note != "events since yesterday" || calls[0].ReadOnly {
		t.Errorf("calls = %+v", calls)
	}
	if len(e.fake.called()) != 0 {
		t.Errorf("a tool was called: %v", e.fake.called())
	}
}

func TestPlanTakesOnlyCallsThatFit(t *testing.T) {
	e, p := planEnv(t)
	p.reply = "```json\n" + `{"calls":[
		{"tool":"send","args":{}},
		{"tool":"search","args":{}},
		{"tool":"find","args":{}},
		{"tool":"find","args":{"since":1}},
		{"tool":"find","args":{"since":"a","max":1.5}},
		{"tool":"find","args":{"since":"a","box":"spam"}},
		{"tool":"find","args":{"since":"a","to":"x"}},
		{"tool":"find","args":{"since":"SECRET-MARK"}},
		{"tool":"find","args":{"since":"{{today+x}}"}},
		{"tool":"find","args":{"since":"a","box":"in"}},
		{"tool":"find","args":{"since":"a","box":"in"}},
		{"tool":"find","args":{"since":"b"}},
		{"tool":"find","args":{"since":"c"}},
		{"tool":"find","args":{"since":"d"}}]}` + "\n```"
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range e.stored(t).Calls {
		got = append(got, string(c.Args))
	}
	want := `{"box":"in","since":"a"} {"since":"b"} {"since":"c"}`
	if strings.Join(got, " ") != want {
		t.Errorf("calls = %v", got)
	}
}

func TestAnAllowedUndeclaredToolIsPlanned(t *testing.T) {
	e, p := planEnv(t)
	if err := e.Allow(context.Background(), "cal", "search", true, e.listedTool(t, "search")); err != nil {
		t.Fatal(err)
	}
	p.reply = `{"calls":[{"tool":"search","args":{}}]}`
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if calls := e.stored(t).Calls; len(calls) != 1 || !calls[0].ReadOnly {
		t.Errorf("calls = %+v", calls)
	}
}

func TestPlanCallsOnlyForAChangeAndKeepsTheUnchangedCall(t *testing.T) {
	e, p := planEnv(t)
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	first := e.stored(t).Calls[0].PlannedAt
	if got, err := e.plan(p, true); err != nil || got != PlanKept || len(p.inputs) != 1 {
		t.Fatalf("unchanged: %v, %v, %d calls", got, err, len(p.inputs))
	}
	e.later()
	if err := e.SetWords("cal", "more"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.plan(p, false); err != nil || got != PlanMade {
		t.Fatalf("after words: %v, %v", got, err)
	}
	if now := e.stored(t); now.Calls[0].PlannedAt != first {
		t.Errorf("the same call got a new time: %d, %d", now.Calls[0].PlannedAt, first)
	}
	// By itself once a day; the member's changes are not counted against that.
	if err := e.SetWords("cal", "again"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.plan(p, false); err != nil || got != PlanDone {
		t.Errorf("a second time by itself: %v, %v", got, err)
	}
	if got, err := e.plan(p, true); err != nil || got != PlanMade {
		t.Errorf("by the member: %v, %v", got, err)
	}
}

func TestPlanStopsAtTheGuardAndKeepsTheOldPlan(t *testing.T) {
	e, p := planEnv(t)
	for i := range maxPlansADay {
		if err := e.SetWords("cal", strings.Repeat("a", i%5+1)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.plan(p, true); err != nil {
			t.Fatal(err)
		}
	}
	was := e.stored(t)
	if err := e.SetWords("cal", "one more"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.plan(p, true); err != nil || got != PlanLate || e.stored(t).Key != was.Key {
		t.Errorf("at the guard: %v, %v", got, err)
	}
	e.change(func() { e.at = e.at.Add(24 * time.Hour) })
	if got, err := e.plan(p, true); err != nil || got != PlanMade {
		t.Errorf("the next day: %v, %v", got, err)
	}
}

// A consent, words or server that changed during the call leaves the old plan.
func TestPlanIsNotKeptOverAChange(t *testing.T) {
	for name, change := range map[string]func(e *env){
		"off":    func(e *env) { _ = e.Switch("cal", false, "") },
		"words":  func(e *env) { _ = e.SetWords("cal", "else") },
		"server": func(e *env) { e.change(func() { e.urlPath = "/moved" }) },
		"tenant": func(e *env) { e.change(func() { e.on = false }) },
	} {
		e, p := planEnv(t)
		p.during = func() { change(e) }
		if _, err := e.plan(p, true); err == nil {
			t.Errorf("%s: kept", name)
		}
		if got := e.stored(t); got.Key != "" {
			t.Errorf("%s: stored %+v", name, got)
		}
	}
}

func TestPlanNeedsTheConsentAndHonoursThePause(t *testing.T) {
	e, p := planEnv(t)
	req := PlanRequest{ServerID: "cal", Write: p.write, Paused: func() bool { return true }}
	if _, err := e.Plan(context.Background(), req); reason(err) != ReasonDailyPaused {
		t.Errorf("paused: %v", err)
	}
	if err := e.Switch("cal", false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.plan(p, true); !errors.Is(err, ErrNotOn) {
		t.Errorf("off: %v", err)
	}
	if len(p.inputs) != 0 {
		t.Errorf("the model was asked: %v", p.inputs)
	}
}

// No usable tool, no call; a reply that is no plan keeps the old one.
func TestPlanWithNothingToSay(t *testing.T) {
	e, p := planEnv(t)
	e.fake.set(func() { e.fake.tools = []string{writeTool} })
	if got, err := e.plan(p, true); err != nil || got != PlanMade || len(p.inputs) != 0 {
		t.Fatalf("no usable tool: %v, %v, %d", got, err, len(p.inputs))
	}
	e.fake.set(func() { e.fake.tools = []string{searchTool} })
	p.reply = "I would rather not."
	if _, err := e.plan(p, true); !errors.Is(err, errPlanReply) {
		t.Errorf("no plan: %v", err)
	}
	if err := os.WriteFile(e.planPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.plan(p, true); err == nil || len(p.inputs) != 1 {
		t.Errorf("an unreadable file: %v, %d calls", err, len(p.inputs))
	}
}
