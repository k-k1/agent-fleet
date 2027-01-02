package assistmain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
)

func TestTheModelsLinesSortTheRecords(t *testing.T) {
	f, m, _ := sourcing(t)
	item := func(key, subject string) assistsrc.Item {
		raw := `{"id":"` + key + `","subject":"` + subject + `"}`
		return assistsrc.Item{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: key, Version: "v1",
			Text: "title: " + subject, Raw: raw, Plain: assistsrc.Plainly(raw), Words: "返信が要るメール"}
	}
	m.items = []assistsrc.Item{item("k1", "Newsletter"), item("k2", "返信のお願い"), item("k3", "Build failed"), item("k4", "Left out")}
	var told string
	f.ask = func(_ context.Context, _ chatx.Destination, _, persona, prompt string) (string, error) {
		if persona != SourcePersona("ja") && persona != SourcePersona("en") {
			return factReply, nil
		}
		told = prompt
		// The records come closest to the member's words first, so r1 is the one that asks for a reply.
		return `{"proposals":[{"id":"r2","title":"Answer it","prompt":"Write back about Newsletter"}],` +
			`"lines":[{"id":"r1","line":"Sato asks for a reply.","matters":true,"you":true},{"id":"r3","line":"A build failed."},{"id":"r9","line":"no such"}]}`, nil
	}
	f.refresh("press-1")
	got := f.last().Found
	if !strings.Contains(told, `"wishes":[{"server":"mail","wants":"返信が要るメール"}]`) {
		t.Errorf("the words: %s", told)
	}
	keys := func(records []FoundRecord) (out string) {
		for _, r := range records {
			out += r.Key + " "
		}
		return out
	}
	if len(got.Proposals) != 1 || got.Proposals[0].Key != "k1" || keys(got.Listed) != "k2 " || keys(got.Others) != "k3 k4 " {
		t.Fatalf("proposals %d listed %s others %s", len(got.Proposals), keys(got.Listed), keys(got.Others))
	}
	if r := got.Listed[0]; r.Line != "Sato asks for a reply." || !r.You || r.Plain == nil || r.Plain.Title != "返信のお願い" {
		t.Errorf("%+v", r)
	}
	if got.Others[0].Line != "A build failed." || got.Others[1].Line != "" {
		t.Errorf("%+v", got.Others)
	}
}

// A summary stored before records had a readable form gets one from what was stored.
func TestAnOlderSummarysRecordsAreShownReadably(t *testing.T) {
	cut := `{"id":"18c2a9f0d1e4","messageCount":1,"messages":[{"addressDisplayNames":[{"displayName":`
	whole := `{"id":"e1","summary":"Design review"}`
	got := lapse(Found{State: SaidDone, Others: []FoundRecord{{Key: "a", Version: "1", Quote: cut}, {Key: "b", Version: "1", Quote: whole}}}, nil, nil, hides{}, time.Now())
	if got.Others[0].Plain.Readable() || got.Others[1].Plain.Title != "Design review" {
		t.Errorf("%+v %+v", got.Others[0].Plain, got.Others[1].Plain)
	}
}

// A line may say something of any record of its call, so it goes when one of their sources does.
func TestALineGoesWithAnySourceOfItsCall(t *testing.T) {
	of := map[string]int64{"a": 1, "b": 1}
	stored := Found{State: SaidDone, Listed: []FoundRecord{{Key: "k", Version: "1", Quote: "x", Line: "said", Matters: true, LineOf: of}}}
	both := map[string]bool{sourceIdent("a", 1): true, sourceIdent("b", 1): true}
	if got := lapse(stored, both, nil, hides{}, time.Now()); got.Listed[0].Line != "said" {
		t.Errorf("%+v", got.Listed[0])
	}
	delete(both, sourceIdent("b", 1))
	stored.Listed[0].Line, stored.Listed[0].LineOf = "said", of
	if got := lapse(stored, both, nil, hides{}, time.Now()); got.Listed[0].Line != "" || got.Listed[0].Matters {
		t.Errorf("%+v", got.Listed[0])
	}
}

func TestLinesGoWhenTheRecordsMayNoLongerGoToAModel(t *testing.T) {
	f, _, _ := sourcing(t)
	f.ask = func(_ context.Context, _ chatx.Destination, _, persona, _ string) (string, error) {
		if persona != SourcePersona("ja") && persona != SourcePersona("en") {
			return factReply, nil
		}
		return `{"proposals":[],"lines":[{"id":"r1","line":"Said.","matters":true}]}`, nil
	}
	f.refresh("press-1")
	if got := f.last().Found; len(got.Listed) != 1 || got.Listed[0].Line != "Said." {
		t.Fatalf("%+v", got)
	}
	// The calls go elsewhere now, which the member was not told about.
	f.to = chatx.Destination{Kind: "claude", Route: "anthropic-api"}
	if got := f.last().Found; got.Listed[0].Line != "" {
		t.Errorf("%+v", got.Listed[0])
	}
}

// No value of a record reaches a first prompt, whatever the model writes: the Agent's wording is all
// of it but the link.
func TestNoValueOfARecordReachesAFirstPrompt(t *testing.T) {
	for name, leaf := range map[string]string{
		"comma":        "Parker, Alex",
		"quotes":       `"Bo" Li`,
		"brackets":     "[ops] Max (Ito)",
		"full width":   "ＡＢ　商事",
		"name order":   "Alex Parker",
		"local part":   "a.parker",
		"short number": "4821",
	} {
		f, m, _ := sourcing(t)
		b, _ := json.Marshal(map[string]string{"from": leaf, "id": "k1"})
		m.items[0].Raw, m.items[0].Text, m.items[0].Plain = string(b), "from: "+leaf, assistsrc.Plainly(string(b))
		f.ask = func(_ context.Context, _ chatx.Destination, _, persona, _ string) (string, error) {
			if persona != SourcePersona("ja") && persona != SourcePersona("en") {
				return factReply, nil
			}
			said, _ := json.Marshal("Write to " + leaf)
			return `{"proposals":[{"id":"r1","title":"x","prompt":` + string(said) + `}]}`, nil
		}
		f.refresh("press-1")
		got := f.last()
		if got.Found == nil || len(got.Found.Proposals) != 1 {
			t.Fatalf("%s: %+v", name, got.Found)
		}
		d, err := f.k.Draft(got.ID, "k1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := recordTask(f.k.Lang()) + "\n\n"; !strings.HasPrefix(d.Prompt, want) || strings.Contains(d.Prompt, leaf) {
			t.Errorf("%s: %q", name, d.Prompt)
		}
	}
}
