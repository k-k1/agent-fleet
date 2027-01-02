package assistmain

import (
	"context"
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
	// r2 (the newsletter) was proposed with a prompt that copies it: no proposal, but still picked out.
	if len(got.Proposals) != 0 || keys(got.Listed) != "k1 k2 " || keys(got.Others) != "k3 k4 " {
		t.Fatalf("proposals %d listed %s others %s", len(got.Proposals), keys(got.Listed), keys(got.Others))
	}
	if r := got.Listed[1]; r.Line != "Sato asks for a reply." || !r.You || r.Plain == nil || r.Plain.Title != "返信のお願い" {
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
	got := lapse(Found{State: SaidDone, Others: []FoundRecord{{Key: "a", Version: "1", Quote: cut}, {Key: "b", Version: "1", Quote: whole}}}, nil, hides{}, time.Now())
	if got.Others[0].Plain.Readable() || got.Others[1].Plain.Title != "Design review" {
		t.Errorf("%+v %+v", got.Others[0].Plain, got.Others[1].Plain)
	}
}
