package assistsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// searchTool with a schema the size of a real mail search: a query whose description is the
// operator syntax, beside enum texts under an x- key and an argument that is named "description".
func mailTool(queryBytes int) string {
	syntax := "Operators: `from:`, `to:`, `newer_than:7d`, `is:unread`, `in:inbox`. " + strings.Repeat("More about the syntax. ", queryBytes/23)
	return `{"name":"search_threads","description":"Searches threads","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{` +
		`"query":{"type":"string","description":` + quoted(syntax) + `},` +
		`"description":{"type":"string"},` +
		`"view":{"type":"string","enum":["a","b"],"x-google-enum-descriptions":["first","second"]},` +
		`"pageSize":{"type":"integer","maximum":50}},"required":["query"]}}`
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func shownSchema(t *testing.T, input string) (name, schema string) {
	t.Helper()
	var in struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil || len(in.Tools) != 1 {
		t.Fatalf("input: %v, %s", err, input)
	}
	return in.Tools[0].Name, string(in.Tools[0].InputSchema)
}

// A large schema does not drop its tool: a real one of this size is given whole but for its x- keys,
// a larger one with its texts cut, and the arguments are held to the full one either way.
func TestPlanKeepsAToolWithALargeSchema(t *testing.T) {
	for _, size := range []int{4800, 20000} {
		e, p := planEnv(t)
		e.fake.set(func() { e.fake.tools = []string{mailTool(size)} })
		p.reply = `{"calls":[{"tool":"search_threads","args":{"query":"newer_than:7d","pageSize":20}},{"tool":"search_threads","args":{"query":"x","pageSize":99}}]}`
		if _, err := e.plan(p, true); err != nil {
			t.Fatal(err)
		}
		_, schema := shownSchema(t, p.inputs[0])
		if len(schema) > maxShownSchema || strings.Contains(schema, "x-google") {
			t.Errorf("%d: %d bytes given: %.200s", size, len(schema), schema)
		}
		for _, want := range []string{"newer_than:7d", `"description":{"type":"string"}`, `"enum":["a","b"]`, `"required":["query"]`} {
			if !strings.Contains(schema, want) {
				t.Errorf("%d: %s is gone", size, want)
			}
		}
		if whole := strings.Count(schema, "More about the syntax. ") == size/23; whole != (size < maxShownSchema) {
			t.Errorf("%d: whole = %v", size, whole)
		}
		if plan := e.stored(t); len(plan.Calls) != 1 || plan.Rejected != 1 || plan.Unusable != 0 {
			t.Errorf("%d: %+v", size, plan)
		}
	}
}

func TestPlanToolsOfOneServerFitTheirBound(t *testing.T) {
	e, p := planEnv(t)
	var tools []string
	for i := range 20 {
		tools = append(tools, strings.Replace(mailTool(6000), "search_threads", "search_"+string(rune('a'+i)), 1))
	}
	e.fake.set(func() { e.fake.tools = tools })
	p.reply = `{"calls":[]}`
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if n := len(p.inputs[0]); n > maxShownTools+4<<10 {
		t.Errorf("input of %d bytes", n)
	}
	if plan := e.stored(t); plan.Usable != 20 || plan.Unusable != 0 {
		t.Errorf("%+v", plan)
	}
}

// A plan that reads nothing says why.
func TestAnEmptyPlanSaysWhy(t *testing.T) {
	huge := `{"name":"huge","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"a":{"type":"string","enum":[` +
		quoted(strings.Repeat("a", maxShownSchema)) + `]}}}}`
	for name, c := range map[string]struct {
		tools    []string
		empty    string
		unusable int
	}{
		"the model chose nothing": {[]string{searchTool}, EmptyChoseNone, 0},
		"nothing that only reads": {[]string{writeTool, plainTool}, EmptyNoReadTool, 0},
		"a tool that cannot fit":  {[]string{huge, writeTool}, EmptyUnusable, 1},
	} {
		e, p := planEnv(t)
		e.fake.set(func() { e.fake.tools = c.tools })
		p.reply = `{"calls":[]}`
		if _, err := e.plan(p, true); err != nil {
			t.Fatal(err)
		}
		views, err := e.Switches()
		if err != nil {
			t.Fatal(err)
		}
		var got SwitchView
		for _, v := range views {
			if v.ID == "cal" {
				got = v
			}
		}
		if got.PlanEmpty != c.empty || got.PlanUnusable != c.unusable {
			t.Errorf("%s: %q, %d", name, got.PlanEmpty, got.PlanUnusable)
		}
	}
}

// An empty plan is made again when the member chooses again, not by a later read of the same rule.
func TestAnEmptyPlanIsMadeAgainForTheMember(t *testing.T) {
	e, p := readEnv(t)
	p.reply = `{"calls":[]}`
	e.refresh(t)
	e.refresh(t)
	if len(p.inputs) != 1 {
		t.Fatalf("%d calls", len(p.inputs))
	}
	e.mu.Lock()
	e.at = e.at.Add(time.Minute)
	asked := e.at.UnixNano()
	e.mu.Unlock()
	again := PlanRequest{ServerID: "cal", ByMember: true, Asked: asked, Write: p.write}
	p.reply = goodPlan
	if got, err := e.Plan(context.Background(), again); err != nil || got != PlanMade || len(e.stored(t).Calls) != 1 {
		t.Fatalf("choose again: %v, %v", got, err)
	}
	if got, err := e.Plan(context.Background(), again); err != nil || got != PlanKept {
		t.Errorf("a plan with calls: %v, %v", got, err)
	}
}

// An empty plan stored by an earlier rule does not stay: "Read now" makes it again and reads, also
// after the Assistant's one plan of the day.
func TestReadNowRemakesAnOlderEmptyPlan(t *testing.T) {
	e, p := readEnv(t)
	if _, err := e.Daily(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	f, err := e.loadPlansLocked()
	if err == nil {
		old := f.Servers["cal"]
		old.Calls, old.Rule, old.Key = []PlannedCall{}, 0, "earlier"
		f.Servers["cal"] = old
		err = writeJSONFile(e.planPath(), f)
	}
	e.at = e.at.Add(time.Hour) // past the pause between two reads of one source
	e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if out := e.refresh(t); len(out) != 1 || out[0].Status != StatusRead || len(p.inputs) != 2 {
		t.Errorf("%+v, %d calls", out, len(p.inputs))
	}
}

// A turn that can shorten nothing must not be taken again: descriptions at their floor beside
// schemas with nothing to cut.
func TestFitToolsEndsWhenNothingCanBeCut(t *testing.T) {
	var tools []planTool
	for range 7 {
		schema := json.RawMessage(`{"type":"object","properties":{"a":{"enum":["` + strings.Repeat("a", 7500) + `"]}}}`)
		tools = append(tools, planTool{full: schema, InputSchema: schema})
	}
	small := json.RawMessage(`{"type":"object"}`)
	tools = append(tools, planTool{Description: strings.Repeat("d", minDescription), full: small, InputSchema: small})
	done := make(chan int, 1)
	go func() { _, dropped := fitTools(tools); done <- dropped }()
	select {
	case dropped := <-done:
		if dropped == 0 {
			t.Error("nothing was left out")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("fitTools does not end")
	}
}

// A tool that cannot be given takes none of the places.
func TestAToolThatCannotFitTakesNoPlace(t *testing.T) {
	e, p := planEnv(t)
	var tools []string
	for i := range maxPlanTools {
		tools = append(tools, `{"name":"a`+strconv.Itoa(i)+`","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object","properties":{"a":{"enum":["`+strings.Repeat("a", maxShownSchema)+`"]}}}}`)
	}
	e.fake.set(func() { e.fake.tools = append(tools, searchTool) })
	p.reply = goodPlan
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	if plan := e.stored(t); len(plan.Calls) != 1 || plan.Unusable != maxPlanTools {
		t.Errorf("%+v", plan)
	}
}

// The keys under dependentRequired and dependencies are property names.
func TestShrinkKeepsDependentNames(t *testing.T) {
	got := string(shrink(json.RawMessage(`{"dependentRequired":{"x-mode":["query"]},"dependencies":{"x-a":["b"],"title":{"description":"long text"}}}`), 4))
	for _, want := range []string{`"x-mode":["query"]`, `"x-a":["b"]`, `"title":{"description":"long"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not in %s", want, got)
		}
	}
}

// A press while the member's change is still waiting makes the one choice: the waiting one keeps it.
func TestAPressAndTheWaitingChangeChooseOnce(t *testing.T) {
	e, p := readEnv(t) // the timer is an hour
	p.reply = `{"calls":[]}`
	e.mu.Lock()
	asked := e.at.UnixNano()
	e.at = e.at.Add(time.Second)
	e.mu.Unlock()
	e.refresh(t)
	e.planNow(context.Background(), "cal", true, asked, nil) // what the timer does
	if len(p.inputs) != 1 {
		t.Errorf("%d calls", len(p.inputs))
	}
}

// The definition of Gmail's search as its server gave it, 7.4 KB of schema: given whole but for
// its x- keys, with the syntax a query needs.
func TestPlanKeepsTheRealMailSearch(t *testing.T) {
	def, err := os.ReadFile("testdata/gmail_search_threads.json")
	if err != nil {
		t.Fatal(err)
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, def); err != nil {
		t.Fatal(err)
	}
	e, p := planEnv(t)
	e.fake.set(func() { e.fake.tools = []string{compacted.String()} })
	p.reply = `{"calls":[{"tool":"search_threads","args":{"query":"newer_than:7d is:unread","pageSize":20,"view":"THREAD_VIEW_MINIMAL"}}]}`
	if _, err := e.plan(p, true); err != nil {
		t.Fatal(err)
	}
	_, schema := shownSchema(t, p.inputs[0])
	for _, want := range []string{"newer_than:DURATION", "after:YYYY/MM/DD", "is:STATUS", "list_labels", "THREAD_VIEW_METADATA_ONLY"} {
		if !strings.Contains(schema, want) {
			t.Errorf("%s is gone", want)
		}
	}
	if plan := e.stored(t); len(plan.Calls) != 1 || plan.Unusable != 0 {
		t.Errorf("%+v", plan)
	}
}

// Choosing again while the model is being asked is not answered by that call.
func TestChoosingAgainDuringTheCallChoosesOnceMore(t *testing.T) {
	e, p := planEnv(t)
	p.reply = `{"calls":[]}`
	tick := func() int64 {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.at = e.at.Add(time.Second)
		return e.at.UnixNano()
	}
	var asked int64
	during := func(ctx context.Context, v Vendor, system, input string, ok func() error) (string, error) {
		asked = tick()
		tick()
		return p.write(ctx, v, system, input, ok)
	}
	if _, err := e.Plan(context.Background(), PlanRequest{ServerID: "cal", ByMember: true, Write: during}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Plan(context.Background(), PlanRequest{ServerID: "cal", ByMember: true, Asked: asked, Write: p.write}); err != nil {
		t.Fatal(err)
	}
	if len(p.inputs) != 2 {
		t.Errorf("%d calls", len(p.inputs))
	}
}
