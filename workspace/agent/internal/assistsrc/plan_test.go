package assistsrc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// planner is a fake model: it answers reply and keeps what it was given.
type planner struct {
	reply  string
	inputs []string
	during func()
}

func (p *planner) write(_ context.Context, _ Vendor, _, input string, allowed func() error) (string, error) {
	// As the real call does right before the text leaves.
	if err := allowed(); err != nil {
		return "", err
	}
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

// A change while the tools are listed sends nothing.
func TestNothingIsSentAfterAChangeDuringTheList(t *testing.T) {
	for name, change := range map[string]func(e *env) error{
		"off":     func(e *env) error { return e.Switch("cal", false, "") },
		"words":   func(e *env) error { return e.SetWords("cal", "else") },
		"revoked": func(e *env) error { return e.Allow(context.Background(), "cal", "search", false, "") },
		"sign-in": func(e *env) error { e.change(func() { e.signIn = "another" }); return nil },
		"moved and on again": func(e *env) error {
			e.change(func() { e.urlPath = "/moved" })
			return e.Switch("cal", true, e.server1(t).Listed)
		},
	} {
		e, p := planEnv(t)
		if err := e.Allow(context.Background(), "cal", "search", true, e.listedTool(t, "search")); err != nil {
			t.Fatal(err)
		}
		var once sync.Once
		e.fake.set(func() {
			e.fake.onList = func() {
				once.Do(func() {
					if err := change(e); err != nil {
						t.Errorf("%s: %v", name, err)
					}
				})
			}
		})
		if _, err := e.plan(p, true); err == nil {
			t.Errorf("%s: kept", name)
		}
		if len(p.inputs) != 0 {
			t.Errorf("%s: sent %s", name, p.inputs[0])
		}
	}
}

func TestNoSecretOfAServersTextReachesTheModel(t *testing.T) {
	e, p := planEnv(t)
	named := strings.Replace(searchTool, `"find"`, `"SECRET-MARK"`, 1)
	// The mark straddles the cut of the description.
	long := strings.Replace(strings.Replace(searchTool, `"find"`, `"long"`, 1), "finds events", strings.Repeat("a", maxDescription-4)+"SECRET-MARK", 1)
	e.fake.set(func() { e.fake.tools = []string{searchTool, named, long} })
	p.reply = `{"calls":[{"tool":"find","args":{"since":"a"},"note":"` + strings.Repeat("a", maxNote-4) + `SECRET-MARK"}]}`
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if in := p.inputs[0]; strings.Contains(in, "SECR") || strings.Contains(in, `"long"`) {
		t.Errorf("input = %s", in)
	}
	if note := e.stored(t).Calls[0].Note; note != "" {
		t.Errorf("note = %q", note)
	}
}

func TestPlanHoldsTheWholeSchema(t *testing.T) {
	e, p := planEnv(t)
	tool := `{"name":"find","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{` +
		`"ids":{"type":"array","maxItems":1},"max":{"type":"integer","maximum":10},` +
		`"o":{"type":"object","additionalProperties":false},"day":{"type":"string","pattern":"^2027-[0-9-]+$"}}}}`
	// A reference outside the schema leaves the tool out: nothing is loaded for it.
	outside := `{"name":"outside","annotations":{"readOnlyHint":true},"inputSchema":{"$ref":"file:///etc/hostname"}}`
	e.fake.set(func() { e.fake.tools = []string{tool, outside} })
	p.reply = `{"calls":[{"tool":"find","args":{"ids":[1,2]}},{"tool":"find","args":{"max":100}},` +
		`{"tool":"find","args":{"o":{"x":1}}},{"tool":"find","args":{"day":"{{today}}","max":10}}]}`
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.inputs[0], "outside") {
		t.Errorf("input = %s", p.inputs[0])
	}
	if calls := e.stored(t).Calls; len(calls) != 1 || string(calls[0].Args) != `{"day":"{{today}}","max":10}` {
		t.Errorf("calls = %+v", calls)
	}
}

func TestPlanLanguageAndRefusedProposals(t *testing.T) {
	e, p := planEnv(t)
	in := func(language string) (PlanOutcome, error) {
		return e.Plan(context.Background(), PlanRequest{ServerID: "cal", ByMember: true, Language: language, Write: p.write})
	}
	for _, step := range []struct {
		language string
		want     PlanOutcome
	}{{"", PlanMade}, {"English", PlanKept}, {"Japanese", PlanMade}} {
		if got, err := in(step.language); err != nil || got != step.want {
			t.Errorf("language %q: %v, %v", step.language, got, err)
		}
	}
	was := e.stored(t)
	p.reply = `{"calls":[{"tool":"send","args":{}}]}`
	if err := e.SetWords("cal", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := in("Japanese"); !errors.Is(err, errPlanReply) || e.stored(t).Key != was.Key {
		t.Errorf("only refused calls: %v", err)
	}
	p.reply = `{"calls":[]}`
	if got, err := in("Japanese"); err != nil || got != PlanMade || len(e.stored(t).Calls) != 0 {
		t.Errorf("an empty plan: %v, %v", got, err)
	}
}

// The tenant switch and the consent are looked at after whatever the last look waits for.
func TestTheLastLookBeforeTheCall(t *testing.T) {
	for name, want := range map[string]string{"tenant off during the registry": ReasonTenantOff, "off during the pause": ""} {
		e, p := planEnv(t)
		servers, looks, pauses := e.Servers, 0, 0
		// The third look at the registry and the third pause are those right before the call.
		e.Servers = func() (map[string]mcpreg.SourceServer, error) {
			all, err := servers()
			if looks++; looks == 3 && want != "" {
				e.change(func() { e.on = false })
			}
			return all, err
		}
		_, err := e.Plan(context.Background(), PlanRequest{ServerID: "cal", Write: p.write, Paused: func() bool {
			if pauses++; pauses == 3 && want == "" {
				e.Servers = servers
				if err := e.Switch("cal", false, ""); err != nil {
					t.Error(err)
				}
			}
			return false
		}})
		if err == nil || reason(err) != want && want != "" || len(p.inputs) != 0 {
			t.Errorf("%s: %v, %d calls (looks %d, pauses %d)", name, err, len(p.inputs), looks, pauses)
		}
	}
}

// A call that is known not to be made does not use up the Assistant's one a day.
func TestARefusedPlanKeepsTheDaysClaim(t *testing.T) {
	e, p := planEnv(t)
	var once sync.Once
	e.fake.set(func() {
		e.fake.onList = func() {
			once.Do(func() {
				if err := e.SetWords("cal", "else"); err != nil {
					t.Error(err)
				}
			})
		}
	})
	if _, err := e.plan(p, false); !errors.Is(err, ErrStale) {
		t.Fatalf("changed during the list: %v", err)
	}
	if got, err := e.plan(p, false); err != nil || got != PlanMade {
		t.Errorf("the next one: %v, %v", got, err)
	}
}

// A list the server calls changed is fetched again before it is used.
func TestPlanFetchesAChangedListAgain(t *testing.T) {
	e, p := planEnv(t)
	var once sync.Once
	e.fake.set(func() {
		e.fake.announceList = func() (changed bool) {
			once.Do(func() {
				changed, e.fake.tools = true, []string{strings.Replace(searchTool, "finds events", "newer", 1)}
			})
			return changed
		}
	})
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if in := p.inputs[0]; !strings.Contains(in, "newer") {
		t.Errorf("input = %s", in)
	}
}

// A server that says its list changed and then answers no more does not hold the planning: the
// fetch again ends on time, or when the tenant switch goes off.
func TestAHungReloadEnds(t *testing.T) {
	was, poll := callTimeout, switchPoll
	t.Cleanup(func() { callTimeout, switchPoll = was, poll })
	for want, setup := range map[string]func(e *env){
		ReasonTimeout:   func(*env) { callTimeout = 200 * time.Millisecond },
		ReasonTenantOff: func(e *env) { callTimeout, switchPoll = time.Minute, 10*time.Millisecond },
	} {
		e, p := planEnv(t)
		setup(e)
		hung := make(chan struct{})
		lists := 0
		e.fake.set(func() {
			e.fake.announceList = func() bool { lists++; return lists == 1 }
			e.fake.onList = func() {
				if lists == 0 {
					return
				}
				if want == ReasonTenantOff {
					e.change(func() { e.on = false })
				}
				<-hung
			}
		})
		start := time.Now()
		_, err := e.plan(p, true)
		close(hung)
		if reason(err) != want || time.Since(start) > 30*time.Second || len(p.inputs) != 0 {
			t.Errorf("%s: %v after %v, %d calls", want, err, time.Since(start), len(p.inputs))
		}
		callTimeout, switchPoll = was, poll
	}
}
