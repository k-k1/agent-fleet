package assistmain

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
)

// testdata/todo_count.json is read by the Console's test too: both must count alike.
func TestTheCountOfWhatWaits(t *testing.T) {
	b, err := os.ReadFile("testdata/todo_count.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name  string
		Count int
		Facts []struct {
			Kind    string
			Reasons []string
			Started bool
			Times   int
		}
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases: %v", len(cases), err)
	}
	for _, c := range cases {
		var facts []Fact
		for _, s := range c.Facts {
			for range max(s.Times, 1) {
				var f Fact
				f.Kind, f.Reasons = s.Kind, s.Reasons
				if s.Started {
					f.Started = []Started{{Session: "x"}}
				}
				facts = append(facts, f)
			}
		}
		if got := counted(facts); got != c.Count {
			t.Errorf("%s: %d, want %d", c.Name, got, c.Count)
		}
	}
}

func TestASummaryNamesTheBacklogLast(t *testing.T) {
	since := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	fact := func(key, kind, reason, first string) (f Fact) {
		f.Key, f.Kind, f.Reasons, f.Since = key, kind, []string{reason}, first
		return f
	}
	old := func(key string) Fact { return fact(key, kindWorkItem, "open", "2026-12-01T00:00:00Z") }
	fresh := func(key, at string) Fact { return fact(key, kindWorkItem, "open", at) }
	keys := func(facts []Fact) string {
		var out []string
		for _, f := range facts {
			out = append(out, f.Key)
		}
		return strings.Join(out, " ")
	}
	var copies []Fact
	for i := range 5 {
		copies = append(copies, fact("c"+strconv.Itoa(i), "working_copy", "uncommitted", ""))
	}
	for name, c := range map[string]struct {
		all    []Fact
		since  time.Time
		want   string
		beyond int
	}{
		"nothing else waits":        {[]Fact{old("a"), old("b"), old("c"), old("d")}, since, "a b c", 0},
		"one thing waits":           {[]Fact{fact("s", "session", "question", ""), old("a")}, since, "s", 0},
		"newly opened, at most one": {[]Fact{fact("s", "session", "question", ""), fresh("a", "2026-12-21T00:00:00Z"), fresh("b", "2026-12-22T00:00:00Z"), old("c")}, since, "s b", 0},
		"no summary before":         {[]Fact{fact("s", "session", "question", ""), fresh("a", "2026-12-21T00:00:00Z")}, time.Time{}, "s", 0},
		"one working copy":          {append(copies[:5:5], fact("w", kindWorkItem, "in_progress", ""), old("a")), since, "c0 w", 0},
		"the rest is counted":       {append(copies[:5:5], fact("w", kindWorkItem, "in_progress", ""), fact("x", kindWorkItem, "in_progress", ""), fact("y", kindWorkItem, "in_progress", "")), since, "c0 w x", 1},
	} {
		got := named(c.all, c.since)
		if keys(got) != c.want || beyond(c.all, got) != c.beyond {
			t.Errorf("%s: %q and %d more, want %q and %d", name, keys(got), beyond(c.all, got), c.want, c.beyond)
		}
	}
}

// The model is not given the backlog while something waits, and one working copy it chose is enough.
func TestAModelsSummaryKeepsTheSameRule(t *testing.T) {
	f, calls := speaking(t, `{"opening":"o","proposals":[{"id":"f1"},{"id":"f2"},{"id":"f3"}]}`)
	a, b := fact("working_copy", "uncommitted"), fact("working_copy", "unpushed")
	f.own.Facts = []assistfacts.Fact{a, b}
	v := f.open(Fact{Fact: fact("schedule", "failed")}, Fact{Fact: fact("work_item", "open")})
	f.k.writes.Wait()
	if m := v.Messages[0]; keys(m.Facts) != "schedule:failed working_copy:uncommitted" || m.More != 0 {
		t.Errorf("fixed wording: %q and %d more", keys(m.Facts), m.More)
	}
	if len(*calls) != 1 || strings.Contains((*calls)[0].prompt, `"work_item"`) {
		t.Fatalf("calls %+v", *calls)
	}
	if m := f.last(); keys(m.Facts) != "schedule:failed working_copy:uncommitted" || m.More != 0 {
		t.Errorf("the model's: %q and %d more", keys(m.Facts), m.More)
	}
}

// Many working copies take one place of what a model is given, not all of them.
func TestManyWorkingCopiesLeaveTheModelRoom(t *testing.T) {
	f, calls := speaking(t, `{"opening":"o","proposals":[{"id":"f1"},{"id":"f2"}]}`)
	f.own.Facts = nil
	for i := range maxTold + 5 {
		c := fact("working_copy", "uncommitted")
		c.Key += strconv.Itoa(i)
		f.own.Facts = append(f.own.Facts, c)
	}
	f.open(Fact{Fact: fact("work_item", "in_progress")})
	f.k.writes.Wait()
	if len(*calls) != 1 || strings.Count((*calls)[0].prompt, `"kind":"working_copy"`) != 1 || !strings.Contains((*calls)[0].prompt, `"kind":"work_item"`) || strings.Contains((*calls)[0].prompt, `"factsNotListed"`) {
		t.Fatalf("calls %+v", *calls)
	}
	if m := f.last(); keys(m.Facts) != "working_copy:uncommitted0 work_item:in_progress" || m.More != 0 {
		t.Errorf("%q and %d more", keys(m.Facts), m.More)
	}
}

// A source that is off is told where nothing waits, the backlog notwithstanding.
func TestOnlyTheBacklogStillTellsWhatIsOff(t *testing.T) {
	f := setup(t)
	f.own.Sources = []assistfacts.Source{{Name: assistfacts.SourceSessions, Read: true}}
	f.source(assistfacts.SourceSessions, true)
	v := f.open(Fact{Fact: fact("work_item", "open")})
	if m := v.Messages[0]; len(m.Facts) != 1 || len(m.Unsure) != 1 {
		t.Errorf("%+v", m)
	}
}

// A model told of the backlog alone does not get to say that something waits.
func TestAModelsOpeningIsLeftOutWhereOnlyTheBacklogIsNamed(t *testing.T) {
	f, calls := speaking(t, `{"opening":"1 item is waiting.","proposals":[{"id":"f1","opinion":"Start it."}]}`)
	f.own.Facts = nil
	f.open(Fact{Fact: fact("work_item", "open")})
	f.k.writes.Wait()
	if m := f.last(); len(*calls) != 1 || m.Said == nil || m.Said.Opening != "" || len(m.Said.Proposals) != 1 || m.Said.Proposals[0].Opinion != "Start it." {
		t.Errorf("%d calls, %+v", len(*calls), m.Said)
	}
}
