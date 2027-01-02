package assistmain

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
)

// A thread as the Gmail server shapes it, and what an earlier Agent stored of one: the first 200
// characters, with no readable form and no link.
const (
	thread = `{"id":"18c2a9f0d1e4b7a3","messageCount":1,"viewUrl":"https://mail.example.com/mail/#all/18c2a9f0d1e4b7a3","messages":[{"addressDisplayNames":[{"displayName":"Sato Example","email":"sato@example.com"}],"date":"2026-12-30T09:15:00+09:00","id":"18c2a9f0d1e4b7a3","sender":"sato@example.com","snippet":"Could you send the estimate by Friday?","subject":"Estimate for March"}]}`
	stub   = `{"id":"18c2a9f0d1e4b7a3","messageCount":1,"messages":[{"addressDisplayNames":[{"displayName":"Sato Example","email":"sato@example.com"}],"date":"2026-12-30T09:15:00+09:00","id":"18c2a9f0d1e4b7a3","sen`
)

func TestRecordsStoredAsStubsAreReadFromTheStoredResult(t *testing.T) {
	f, m, _ := sourcing(t)
	m.items = []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Server: "google-gmail", Tool: "search_threads", Key: "k1", Version: "v1",
		Raw: stub, Plain: assistsrc.Plainly(thread), Link: "https://mail.example.com/mail/#all/18c2a9f0d1e4b7a3"}}
	old := func(key, version, quote string) FoundRecord {
		return FoundRecord{SourceID: "s1", SavedAt: 1, Server: "google-gmail", Tool: "search_threads", Key: key, Version: version, Quote: quote, Cut: true}
	}
	unlinked := old("k1", "v1", stub)
	plain := assistsrc.Plainly(thread)
	unlinked.Plain = &plain
	// A former Agent took a cut JSON string for prose.
	asText := old("k9", "v1", "")
	asText.Plain = &assistsrc.Plain{Text: `"{\n  \"id\": \"r1\",\n  \"summ`}
	stored := []Message{{ID: "m1", At: f.now.Format("2006-01-02T15:04:05Z07:00"), Found: &Found{State: SaidDone,
		Others: []FoundRecord{
			old("k1", "v1", stub),
			old("k2", "v1", stub), // the stored result does not hold it any more
			old("k1", "v0", stub), // nor this version of it
			old("k3", "v1", ""),
			asText,
		},
		// Nothing but a line, which a model that may not be given the records any more takes away.
		Listed: []FoundRecord{unlinked, {SourceID: "s1", SavedAt: 1, Server: "google-gmail", Key: "k4", Version: "v1", Line: "said", LineOf: map[string]int64{"gone": 1}}},
	}}}

	got := f.k.shown(stored)[0].Found
	if len(got.Others) != 1 || len(got.Listed) != 1 {
		t.Fatalf("others %+v listed %+v", got.Others, got.Listed)
	}
	for _, r := range []FoundRecord{got.Others[0], got.Listed[0]} {
		if r.Plain == nil || r.Plain.Title != "Estimate for March" || r.Plain.Who != "Sato Example" ||
			r.Plain.Text != "Could you send the estimate by Friday?" || r.Link != m.items[0].Link {
			t.Errorf("%+v %+v", r, r.Plain)
		}
	}

	// With the source's records not to be had, no row is left that says only where it came from.
	m.items = nil
	if got := f.k.shown(stored)[0].Found; len(got.Others) != 0 || len(got.Listed) != 1 {
		t.Errorf("others %+v listed %+v", got.Others, got.Listed)
	}
}
