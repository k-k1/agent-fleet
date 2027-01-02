package assistmain

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

type fakeMCP struct {
	// during happens while the sources are read.
	during func()
	// onItems happens as the records are read back.
	onItems    func()
	onReadable func()
	// sent happens where the call of a source would go out.
	sent     func()
	after    bool
	sources  []assistsrc.View
	items    []assistsrc.Item
	outcomes []assistsrc.Outcome
	refresh  int
	daily    int
	// paused is what the daily run was told.
	paused bool
}

func (m *fakeMCP) HasWork() (bool, error) { return len(m.sources) > 0, nil }
func (m *fakeMCP) Refresh(context.Context) ([]assistsrc.Outcome, error) {
	m.refresh++
	return m.outcomes, nil
}
func (m *fakeMCP) Daily(_ context.Context, paused func() bool) ([]assistsrc.Outcome, error) {
	m.daily++
	m.paused = paused()
	if m.during != nil {
		m.during()
		m.after = paused() // what the next source would be told
		if m.sent != nil {
			m.sent()
		}
	}
	return m.outcomes, nil
}
func (m *fakeMCP) Readable() (map[string]int64, error) {
	if m.onReadable != nil {
		m.onReadable()
	}
	out := map[string]int64{}
	for _, v := range m.sources {
		out[v.ID] = v.SavedAt
	}
	return out, nil
}
func (m *fakeMCP) Items(int) ([]assistsrc.Item, error) {
	if m.onItems != nil {
		m.onItems()
	}
	items := slices.Clone(m.items)
	for i := range items {
		if it := &items[i]; it.Raw == "" {
			it.Raw, it.Plain = it.Text, assistsrc.Plainly(it.Text)
		}
	}
	return items, nil
}

const (
	factReply   = `{"opening":"o","proposals":[{"id":"f1","opinion":"a"},{"id":"f2","opinion":"b"}]}`
	sourceReply = `{"proposals":[{"id":"r9","title":"no such record"},{"id":"r1","title":"Prepare","opinion":"I would","prompt":"Prepare the meeting."}]}`
	mailText    = "MAIL-TEXT-OF-A-SOURCE"
)

// sourcing is a member with one source that answered one record, beside two facts.
func sourcing(t *testing.T) (*fixture, *fakeMCP, *[]asked) {
	f, calls := speaking(t, factReply)
	f.change(VoiceChange{Seen: &home, Terms: sourceTerms})
	m := &fakeMCP{
		sources:  []assistsrc.View{{ID: "s1", SavedAt: 1, Server: "mail", Tool: "list"}},
		items:    []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k1", Version: "v1", Text: mailText, Link: "https://mail.example.com/1"}},
		outcomes: []assistsrc.Outcome{{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusRead, Mark: "r1"}},
	}
	f.k.MCP = m
	f.ask = func(_ context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
		*calls = append(*calls, asked{to, trigger, prompt})
		if persona == SourcePersona("ja") || persona == SourcePersona("en") {
			return sourceReply, nil
		}
		return factReply, nil
	}
	return f, m, calls
}

func TestTheTwoCallsDoNotSeeEachOthersInput(t *testing.T) {
	f, m, calls := sourcing(t)
	f.refresh("press-1")
	got := f.last()
	if len(*calls) != 2 {
		t.Fatalf("calls: %d", len(*calls))
	}
	facts, sources := (*calls)[0].prompt, (*calls)[1].prompt
	if strings.Contains(facts, mailText) {
		t.Error("the first call was given a record")
	}
	if strings.Contains(sources, f.own.Facts[0].Key) || strings.Contains(sources, `"facts"`) || !strings.Contains(sources, mailText) {
		t.Errorf("the second call: %s", sources)
	}
	if m.refresh != 1 || m.daily != 0 {
		t.Errorf("a press reads by Refresh: %d/%d", m.refresh, m.daily)
	}
	if got.Found == nil || got.Found.State != SaidDone || len(got.Found.Proposals) != 1 {
		t.Fatalf("found: %+v", got.Found)
	}
	p := got.Found.Proposals[0]
	if p.Key != "k1" || p.Quote != mailText || !p.Top || p.Lapsed {
		t.Errorf("proposal: %+v", p)
	}
	if len(got.Facts)+1 > maxProposals {
		t.Errorf("%d facts beside a record's proposal", len(got.Facts))
	}
	for _, s := range got.Said.Proposals {
		if !slices.ContainsFunc(got.Facts, func(x Fact) bool { return x.Key == s.Key }) {
			t.Errorf("a proposal without its fact: %+v", s)
		}
	}
	if got.Found.Seen != nil {
		t.Error("what is only kept was shown")
	}
}

func TestOnlyTheDailyRunAndAPressReadTheSources(t *testing.T) {
	f, m, _ := sourcing(t)
	f.refresh("") // the first summary of the day, written for the opened view
	f.last()
	if m.daily != 1 || m.refresh != 0 {
		t.Fatalf("the day's summary reads as the daily run: %d/%d", m.daily, m.refresh)
	}
	f.refresh("") // opening again
	f.last()
	if m.daily != 1 || m.refresh != 0 {
		t.Errorf("opening the view read: %d/%d", m.daily, m.refresh)
	}
}

func TestAPausedMembersSummaryDoesNotReadByItself(t *testing.T) {
	on := true
	f, m, _ := sourcing(t)
	f.change(VoiceChange{Off: &on})
	f.refresh("")
	f.last()
	if m.daily != 0 || m.refresh != 0 {
		t.Fatalf("read while paused: %d/%d", m.daily, m.refresh)
	}
	f.refresh("press-1") // the member asks
	f.last()
	if m.refresh != 1 {
		t.Errorf("a press did not read: %d", m.refresh)
	}
}

func TestASourceThatFailedIsNamedAndItsOldRecordsStayBack(t *testing.T) {
	f, m, calls := sourcing(t)
	m.outcomes[0] = assistsrc.Outcome{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusStopped, Reason: assistsrc.ReasonSignIn}
	f.refresh("press-1")
	got := f.last()
	if len(*calls) != 1 {
		t.Errorf("a second call without a record: %d", len(*calls))
	}
	if got.Found == nil || len(got.Found.Problems) != 1 || got.Found.Problems[0].Reason != assistsrc.ReasonSignIn || len(got.Found.Proposals)+len(got.Found.Listed) != 0 {
		t.Errorf("found: %+v", got.Found)
	}
}

func TestNothingNewMakesNoSecondCall(t *testing.T) {
	f, _, calls := sourcing(t)
	f.refresh("press-1")
	f.last()
	f.refresh("press-2")
	got := f.last()
	if len(*calls) != 3 { // two of the first press, the facts of the second
		t.Errorf("calls: %d", len(*calls))
	}
	if got.Found == nil || got.Found.State != SaidDone || len(got.Found.Proposals) != 0 {
		t.Errorf("found: %+v", got.Found)
	}
}

func TestWithoutARouteTheRecordsAreListedInFixedWording(t *testing.T) {
	f, _, calls := sourcing(t)
	f.to = chatx.Destination{Kind: "claude", Route: "elsewhere"} // not the one the member was told
	f.refresh("press-1")
	got := f.last()
	if len(*calls) != 0 {
		t.Fatalf("calls: %d", len(*calls))
	}
	if got.Found == nil || got.Found.State != SaidDone || len(got.Found.Listed) != 1 || got.Found.Listed[0].Quote != mailText {
		t.Errorf("found: %+v", got.Found)
	}
}

func TestTheSecondCallIsMadeOnceAcrossARestart(t *testing.T) {
	f, _, calls := sourcing(t)
	f.refresh("") // leaves a summary; put it back as if the Agent had ended before the second part
	first := f.last()
	set := func(claimed bool) {
		rec, err := f.k.load()
		if err != nil {
			t.Fatal(err)
		}
		i := len(rec.Messages) - 1
		rec.Messages[i].Found = &Found{State: SaidWriting}
		if err := f.k.save(rec, nil); err != nil {
			t.Fatal(err)
		}
		all, err := f.k.claims()
		if err != nil {
			t.Fatal(err)
		}
		if !claimed {
			all = slices.DeleteFunc(all, func(c claim) bool { return c.Sources })
		}
		if err := f.k.saveClaims(all); err != nil {
			t.Fatal(err)
		}
	}
	made := len(*calls)
	set(true)
	if err := f.k.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); len(*calls) != made || got.ID != first.ID || got.Found.State != SaidFailed {
		t.Fatalf("a claimed call was made again: %d -> %d, %+v", made, len(*calls), got.Found)
	}
	set(false)
	if err := f.k.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); len(*calls) != made+1 || got.Found.State != SaidDone || len(got.Found.Proposals) != 1 {
		t.Errorf("the second call was not made: %d -> %d, %+v", made, len(*calls), got.Found)
	}
}

func TestADraftLapsesWhereTheSessionIsStarted(t *testing.T) {
	f, m, _ := sourcing(t)
	f.refresh("press-1")
	msg := f.last()
	d, err := f.k.Draft(msg.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Prompt, "Prepare the meeting.") || !strings.Contains(d.Prompt, "https://mail.example.com/1") || strings.Contains(d.Prompt, mailText) {
		t.Errorf("the first prompt: %q", d.Prompt)
	}
	if d.Quote != mailText {
		t.Errorf("quote: %q", d.Quote)
	}
	if _, err := f.k.StartingDraft(msg.ID, "k1"); err != nil {
		t.Fatal(err)
	}
	was := m.items
	for name, now := range map[string][]assistsrc.Item{
		"changed": {{SourceID: "s1", SavedAt: 1, Mark: "r1", Key: "k1", Version: "v2", Text: "t"}},
		// The same words under another source, or a later save of it, are another record.
		"another source": {{SourceID: "s2", SavedAt: 1, Mark: "r1", Key: "k1", Version: "v1", Text: mailText}},
		"saved again":    {{SourceID: "s1", SavedAt: 2, Mark: "r1", Key: "k1", Version: "v1", Text: mailText}},
		"gone":           nil,
		"restored":       was,
	} {
		m.items = now
		_, err := f.k.StartingDraft(msg.ID, "k1")
		if name == "restored" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrLapsed) {
			t.Errorf("%s: %v", name, err)
		}
		if p := f.last().Found.Proposals[0]; !p.Lapsed || p.Prompt != "" {
			t.Errorf("%s is shown as %+v", name, p)
		}
	}
	if _, err := f.k.StartingDraft(msg.ID, "other"); !errors.Is(err, ErrUnknownMessage) {
		t.Errorf("an unknown record: %v", err)
	}
}

func TestASessionStartedFromADraftGivesNoExtract(t *testing.T) {
	f, _, _ := sourcing(t)
	f.refresh("press-1")
	msg := f.last()
	started, err := f.k.StartingDraft(msg.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	started("sess-from-mail", "2027-01-01T00:00:00Z")
	threads, err := f.k.loadThreads()
	if err != nil || len(threads) != 1 || threads[0].Session != "sess-from-mail" {
		t.Fatalf("threads: %+v %v", threads, err)
	}
	v, err := f.k.voice()
	if err != nil {
		t.Fatal(err)
	}
	out, _ := v.extracts([]assistfacts.Extract{{Session: "sess-from-mail", Text: "answer"}, {Session: "other", Text: "x"}}, nil, threads, f.k.Now())
	if len(out) != 1 || out[0].Session != "other" {
		t.Errorf("extracts: %+v", out)
	}
}

func TestAHiddenRecordIsNotGivenAgain(t *testing.T) {
	f, m, calls := sourcing(t)
	if _, err := f.k.Hide("k1", "v1", HideChange); err != nil {
		t.Fatal(err)
	}
	f.refresh("press-1")
	f.last()
	if len(*calls) != 1 {
		t.Errorf("a hidden record went to a model: %d calls", len(*calls))
	}
	m.items[0].Version = "v2"
	f.refresh("press-2")
	f.last()
	if len(*calls) != 3 {
		t.Errorf("a changed record stayed hidden: %d calls", len(*calls))
	}
}

// The claim stands in the way also of a caller that did not look first.
func TestAClaimedCallIsRefused(t *testing.T) {
	f, _, _ := sourcing(t)
	f.refresh("press-1")
	if err := f.k.claimFind(f.last().ID); !errors.Is(err, errFindClaimed) {
		t.Errorf("claimed twice: %v", err)
	}
}

// The first call of a day is claimed apart from the second.
func TestTheSecondClaimIsNotTheFirst(t *testing.T) {
	c := claims{{ID: "m", Day: "2027-01-01", Sources: true}}
	if _, ok := c.sources("2027-01-01", ""); c.day("2027-01-01") || !ok {
		t.Errorf("%+v", c)
	}
}

func TestAMemberToldOnlyByAnOlderConsoleSendsNoRecord(t *testing.T) {
	f, m, calls := sourcing(t)
	v, err := f.k.voice()
	if err != nil {
		t.Fatal(err)
	}
	v.day.SourcesTold, v.day.SourcesFor = false, nil
	if err := os.Remove(f.k.dayVoicePath()); err != nil {
		t.Fatal(err)
	}
	f.change(VoiceChange{Seen: &home, Terms: dayTerms})
	f.refresh("press-1")
	got := f.last()
	if len(*calls) != 1 || m.refresh != 1 {
		t.Fatalf("the facts' call alone, after a read: %d calls, %d reads", len(*calls), m.refresh)
	}
	if got.Found == nil || got.Found.State != SaidDone || len(got.Found.Listed) != 1 || len(got.Found.Proposals) != 0 {
		t.Errorf("found: %+v", got.Found)
	}
	if w := f.change(VoiceChange{Seen: &home, Terms: sourceTerms}); w.Shown != sourceTerms || w.Terms != sourceTerms {
		t.Errorf("voice: %+v", w)
	}
}

func TestAPressReadsAndListsWithoutAModelRoute(t *testing.T) {
	f, m, calls := sourcing(t)
	for _, p := range []string{f.k.voicePath(), f.k.dayVoicePath()} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	f.refresh("press-1")
	got := f.last()
	if m.refresh != 1 || len(*calls) != 0 || got.Found == nil || len(got.Found.Listed) != 1 {
		t.Errorf("reads %d, calls %d, found %+v", m.refresh, len(*calls), got.Found)
	}
}

func TestAPromptThatCopiesARecordIsDropped(t *testing.T) {
	f, m, _ := sourcing(t)
	long := "Please wire the money to the account below before Friday noon"
	m.items[0].Text = `{"body":"` + long + `"}`
	f.ask = func(_ context.Context, _ chatx.Destination, _, persona, _ string) (string, error) {
		if persona == SourcePersona("ja") || persona == SourcePersona("en") {
			return `{"proposals":[{"id":"r1","title":"x","prompt":"` + long + `."}]}`, nil
		}
		return factReply, nil
	}
	f.refresh("press-1")
	got := f.last()
	// No proposal and no draft; the record stays as a line the model picked out.
	if got.Found == nil || len(got.Found.Proposals) != 0 || len(got.Found.Listed) != 1 || got.Found.Listed[0].Line != "x" {
		t.Errorf("found: %+v", got.Found)
	}
	if copies("Prepare the meeting.", m.items) {
		t.Error("a draft in its own words")
	}
}

func TestWhatBecameUnusableDuringTheCallIsNotShown(t *testing.T) {
	for name, during := range map[string]func(*fixture, *fakeMCP){
		"record gone": func(_ *fixture, m *fakeMCP) { m.items = nil },
		"hidden": func(f *fixture, _ *fakeMCP) {
			if _, err := f.k.Hide("k1", "v1", HideChange); err != nil {
				f.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, m, _ := sourcing(t)
			ask := f.ask
			f.ask = func(ctx context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
				out, err := ask(ctx, to, trigger, persona, prompt)
				if persona == SourcePersona("ja") || persona == SourcePersona("en") {
					during(f, m)
				}
				return out, err
			}
			f.refresh("press-1")
			got := f.last()
			if got.Found == nil || len(got.Found.Proposals)+len(got.Found.Listed)+len(got.Found.Others) != 0 {
				t.Errorf("found: %+v", got.Found)
			}
		})
	}
}

func TestAHiddenProposalLeavesTheThree(t *testing.T) {
	f, _, _ := sourcing(t)
	f.refresh("press-1")
	f.last()
	if _, err := f.k.Hide("k1", "v1", HideDay); err != nil {
		t.Fatal(err)
	}
	if p := f.last().Found.Proposals[0]; p.Top {
		t.Errorf("proposal: %+v", p)
	}
}

func TestAStartedOverConversationDoesNotCallTheSourcesAgain(t *testing.T) {
	f, _, calls := sourcing(t)
	f.refresh("")
	f.last()
	made := len(*calls)
	if err := os.WriteFile(f.k.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.refresh("")
	got := f.last()
	if len(*calls) != made || got.Found == nil || len(got.Found.Listed) != 1 {
		t.Errorf("calls %d -> %d, found %+v", made, len(*calls), got.Found)
	}
}

func TestResumeReadsWhatWasNeverRead(t *testing.T) {
	f, m, _ := sourcing(t)
	f.refresh("")
	f.last()
	rec, err := f.k.load()
	if err != nil {
		t.Fatal(err)
	}
	rec.Messages[len(rec.Messages)-1].Found = &Found{State: SaidWriting}
	if err := f.k.save(rec, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.k.saveClaims(nil); err != nil {
		t.Fatal(err)
	}
	was := m.daily
	if err := f.k.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.daily != was+1 {
		t.Errorf("the sources were taken for read: %d -> %d", was, m.daily)
	}
}

func TestWhatNoProposalNamesStandsInToDo(t *testing.T) {
	f, m, _ := sourcing(t)
	m.items = append(m.items, assistsrc.Item{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k2", Version: "v1", Text: "other"})
	f.refresh("press-1")
	first := f.last()
	if len(first.Found.Others) != 1 || first.Found.Others[0].Key != "k2" {
		t.Fatalf("others: %+v", first.Found.Others)
	}
	f.refresh("press-2")
	second := f.last()
	if len(second.Found.Others) != 1 || second.Found.Others[0].Key != "k2" {
		t.Errorf("not carried on: %+v", second.Found)
	}
	was, err := f.k.Message(first.ID)
	if err != nil || len(was.Found.Others) != 0 {
		t.Errorf("held twice: %+v %v", was.Found, err)
	}
}

// On a workspace started for the summary, the sources are read and their records sent only while the
// booking stands, judged right before each.
func TestAWithdrawnBookingStopsTheSources(t *testing.T) {
	void := Switches{Held: true, Version: 4, Zone: "Asia/Tokyo"}
	for name, c := range map[string]struct {
		// when the permission is withdrawn: before the read, during it, once the call is claimed, or never.
		when         string
		reads, calls int
	}{
		"standing":              {reads: 1, calls: 2},
		"before the read":       {when: "facts", calls: 1},
		"between read and send": {when: "read", reads: 1, calls: 1},
		"as the records go out": {when: "send", reads: 1, calls: 1},
		"while the records are read back for the send":              {when: "items", reads: 1, calls: 1},
		"a source turned off while the Control Plane is asked last": {when: "off", reads: 1, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			f.change(VoiceChange{Seen: &home, Terms: sourceTerms})
			now := asBooked
			f.k.booked.Store(bookedFrom("2026-12-29/3"))
			f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) { return now, nil }
			m := &fakeMCP{
				sources:  []assistsrc.View{{ID: "s1", SavedAt: 1, Server: "mail", Tool: "list"}},
				items:    []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k1", Version: "v1", Text: mailText}},
				outcomes: []assistsrc.Outcome{{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusRead, Mark: "r1"}},
			}
			f.k.MCP = m
			f.ask = func(_ context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
				*calls = append(*calls, asked{to, trigger, prompt})
				source := persona == SourcePersona("ja") || persona == SourcePersona("en")
				if !source && c.when == "facts" {
					now = void
				}
				if source {
					return sourceReply, nil
				}
				return aboutOne, nil
			}
			if c.when == "read" {
				m.during = func() { now = void }
			}
			if c.when == "send" {
				lang := f.k.Lang
				f.k.Lang = func() string {
					if all, err := f.k.claims(); err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources }) {
						now = void
					}
					return lang()
				}
			}
			if c.when == "items" {
				m.onItems = func() {
					if all, err := f.k.claims(); err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources }) {
						now = void
					}
				}
			}
			if c.when == "off" {
				f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
					if all, err := f.k.claims(); err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources }) {
						sendgen.Decide()() // a source turned off
					}
					return now, nil
				}
			}
			f.morning()
			got := f.last()
			if m.daily != c.reads || len(*calls) != c.calls {
				t.Fatalf("reads %d, calls %d, message %+v", m.daily, len(*calls), got)
			}
			switch c.when {
			case "facts":
				if got.Found != nil {
					t.Errorf("found: %+v", got.Found)
				}
			case "read":
				if !m.after {
					t.Error("a further source would have been read")
				}
				fallthrough
			case "send", "items":
				if got.Said == nil || got.Said.State != SaidDone || got.Found == nil || len(got.Found.Proposals) != 0 {
					t.Errorf("said %+v, found %+v", got.Said, got.Found)
				}
			}
		})
	}
}

// An opened view writing the day's summary is not a press: under a void booking nothing of the sources
// is read or sent.
func TestAnOpenedViewDoesNotLiftAVoidBookingForTheSources(t *testing.T) {
	f, m, calls := sourcing(t)
	f.k.booked.Store(bookedFrom("2026-12-28/3"))
	f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
		return Switches{Held: true, Version: 4, Zone: "Asia/Tokyo"}, nil
	}
	f.refresh("")
	if got := f.last(); m.daily != 0 || m.refresh != 0 || len(*calls) != 1 || got.Found != nil {
		t.Errorf("reads %d/%d, calls %d, found %+v", m.daily, m.refresh, len(*calls), got.Found)
	}
}

func TestAResultWrittenByAnotherReadIsNotTaken(t *testing.T) {
	f, m, calls := sourcing(t)
	m.items[0].Mark = "r2"
	f.refresh("press-1")
	if got := f.last(); len(*calls) != 1 || len(got.Found.Proposals)+len(got.Found.Listed)+len(got.Found.Others) != 0 {
		t.Errorf("calls %d, found %+v", len(*calls), got.Found)
	}
}

func TestAShortRecordIsNotQuotedWhole(t *testing.T) {
	for text, draft := range map[string]string{
		"Salary 9M":                              "Check this: salary 9M.",
		`{"subject":"Salary 9M","state":"open"}`: "Answer the mail about Salary 9M",
		`[{"note":"Buy Initech now"}]`:           "buy initech now",
	} {
		if !copies(draft, []assistsrc.Item{{Raw: text}}) {
			t.Errorf("%q passes %q", draft, text)
		}
	}
	if copies("Look at what is open.", []assistsrc.Item{{Raw: `{"state":"open","subject":"Salary 9M"}`}}) {
		t.Error("a state is not a quote")
	}
}

func TestLaterKeepsWhatStandsInToDo(t *testing.T) {
	f, m, _ := sourcing(t)
	m.items = append(m.items, assistsrc.Item{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k2", Version: "v1", Text: "other"})
	f.refresh("press-1")
	f.last()
	if _, err := f.k.Hide("k2", "v1", HideDay); err != nil {
		t.Fatal(err)
	}
	f.refresh("press-2")
	// Still told, so that "To do" can show what is hidden and bring it back.
	if got := f.last(); len(got.Found.Others) != 1 || got.Found.Others[0].Key != "k2" {
		t.Errorf("others while hidden: %+v", got.Found.Others)
	}
}

func TestAResultThatCannotBeNamedIsAProblem(t *testing.T) {
	f, m, _ := sourcing(t)
	m.outcomes[0] = assistsrc.Outcome{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusSkipped, Reason: assistsrc.ReasonTooSoon}
	f.refresh("press-1")
	if got := f.last(); len(got.Found.Problems) != 1 || len(got.Found.Proposals)+len(got.Found.Listed) != 0 {
		t.Errorf("found: %+v", got.Found)
	}
}

// The draft was made by a call that was given every source's records, whichever one it names.
func TestADraftLapsesWithAnySourceOfItsCall(t *testing.T) {
	two := func(t *testing.T) (*fixture, *fakeMCP) {
		f, m, _ := sourcing(t)
		m.sources = append(m.sources, assistsrc.View{ID: "s2", SavedAt: 1, Server: "cal", Tool: "events"})
		m.items = append(m.items, assistsrc.Item{SourceID: "s2", SavedAt: 1, Mark: "r2", Server: "cal", Tool: "events", Key: "k2", Version: "v1", Text: "other"})
		m.outcomes = append(m.outcomes, assistsrc.Outcome{SourceID: "s2", Server: "cal", Tool: "events", Status: assistsrc.StatusRead, Mark: "r2"})
		return f, m
	}
	t.Run("after it was made", func(t *testing.T) {
		f, m := two(t)
		f.refresh("press-1")
		msg := f.last()
		if _, err := f.k.StartingDraft(msg.ID, "k1"); err != nil {
			t.Fatal(err)
		}
		m.sources, m.items = m.sources[:1], m.items[:1]
		if p := f.last().Found.Proposals[0]; !p.Lapsed || p.Prompt != "" || f.last().Found.Given != nil {
			t.Errorf("shown: %+v", p)
		}
		if _, err := f.k.StartingDraft(msg.ID, "k1"); !errors.Is(err, ErrLapsed) {
			t.Errorf("started: %v", err)
		}
	})
	t.Run("while it was made", func(t *testing.T) {
		f, m := two(t)
		ask := f.ask
		f.ask = func(ctx context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
			out, err := ask(ctx, to, trigger, persona, prompt)
			if persona == SourcePersona("ja") || persona == SourcePersona("en") {
				m.sources, m.items = m.sources[:1], m.items[:1]
			}
			return out, err
		}
		f.refresh("press-1")
		if got := f.last(); len(got.Found.Proposals) != 0 || len(got.Found.Others) != 1 {
			t.Errorf("found: %+v", got.Found)
		}
	})
}

func TestARecordWhoseSourceStoppedBetweenTheTwoLooksIsNotSent(t *testing.T) {
	f, m, calls := sourcing(t)
	m.onItems = func() {
		// The records are still given, and by the next look the source is stopped.
		if all, err := f.k.claims(); err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources }) {
			m.sources = nil
		}
	}
	f.refresh("press-1")
	f.last()
	if len(*calls) != 1 {
		t.Errorf("calls: %d", len(*calls))
	}
}

// Reading the records back can be slow: none of it comes after the Control Plane's answer.
func TestNothingSlowFollowsTheControlPlanesAnswer(t *testing.T) {
	f, calls := atEight(t)
	f.change(VoiceChange{Seen: &home, Terms: sourceTerms})
	f.k.booked.Store(bookedFrom("2026-12-29/3"))
	var order []string
	f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
		order = append(order, "cp")
		return asBooked, nil
	}
	m := &fakeMCP{
		sources:  []assistsrc.View{{ID: "s1", SavedAt: 1, Server: "mail", Tool: "list"}},
		items:    []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k1", Version: "v1", Text: mailText}},
		outcomes: []assistsrc.Outcome{{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusRead, Mark: "r1"}},
	}
	m.onItems = func() { order = append(order, "items") }
	m.onReadable = func() { order = append(order, "sources") }
	f.k.MCP = m
	var atSend []string
	f.ask = func(_ context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
		*calls = append(*calls, asked{to, trigger, prompt})
		if persona == SourcePersona("ja") || persona == SourcePersona("en") {
			atSend = slices.Clone(order)
			return sourceReply, nil
		}
		return aboutOne, nil
	}
	f.morning()
	if len(atSend) == 0 || atSend[len(atSend)-1] != "cp" {
		t.Errorf("order at the send: %v", atSend)
	}
}

// The same for what is listed without a model: a record does not stand without its source.
func TestAListedRecordStandsOnlyWithItsSource(t *testing.T) {
	f, m, _ := sourcing(t)
	for _, p := range []string{f.k.voicePath(), f.k.dayVoicePath()} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	m.onItems = func() { m.sources = nil }
	f.refresh("press-1")
	if got := f.last(); got.Found == nil || len(got.Found.Listed)+len(got.Found.Others) != 0 {
		t.Errorf("found: %+v", got.Found)
	}
}

// A result written while the Control Plane is asked, by another read of the same save, leaves what is
// about to go out behind: nothing is sent, and the call is not made later either.
func TestAWriteWhileTheControlPlaneIsAskedRefusesTheSend(t *testing.T) {
	for name, write := range map[string]func(){
		"another read": func() { sendgen.Write()() },
		"a hide":       func() { sendgen.Decide()() },
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			f.change(VoiceChange{Seen: &home, Terms: sourceTerms})
			f.k.booked.Store(bookedFrom("2026-12-29/3"))
			claimed := func() bool {
				all, err := f.k.claims()
				return err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources })
			}
			f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
				if claimed() {
					write()
				}
				return asBooked, nil
			}
			m := &fakeMCP{
				sources:  []assistsrc.View{{ID: "s1", SavedAt: 1, Server: "mail", Tool: "list"}},
				items:    []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k1", Version: "v1", Text: mailText}},
				outcomes: []assistsrc.Outcome{{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusRead, Mark: "r1"}},
			}
			f.k.MCP = m
			f.ask = func(_ context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
				*calls = append(*calls, asked{to, trigger, prompt})
				return aboutOne, nil
			}
			f.morning()
			got := f.last()
			if len(*calls) != 1 || got.Found == nil || len(got.Found.Proposals) != 0 {
				t.Errorf("calls %d, found %+v", len(*calls), got.Found)
			}
			if err := f.k.Resume(context.Background()); err != nil || len(*calls) != 1 {
				t.Errorf("made later: %d %v", len(*calls), err)
			}
		})
	}
}

// The Control Plane's last answer is acted on at once: the keeper's files are not waited for, neither
// before a source's call nor before the records go to a model.
func TestNothingWaitsAfterTheLastAnswer(t *testing.T) {
	for _, at := range []string{"the source's call", "the records"} {
		t.Run(at, func(t *testing.T) {
			f, calls := atEight(t)
			f.change(VoiceChange{Seen: &home, Terms: sourceTerms})
			f.k.booked.Store(bookedFrom("2026-12-29/3"))
			m := &fakeMCP{
				sources:  []assistsrc.View{{ID: "s1", SavedAt: 1, Server: "mail", Tool: "list"}},
				items:    []assistsrc.Item{{SourceID: "s1", SavedAt: 1, Mark: "r1", Server: "mail", Tool: "list", Key: "k1", Version: "v1", Text: mailText}},
				outcomes: []assistsrc.Outcome{{SourceID: "s1", Server: "mail", Tool: "list", Status: assistsrc.StatusRead, Mark: "r1"}},
			}
			f.k.MCP = m
			// hold takes the keeper's lock, as another request writing would, and gives up in the end.
			var release func()
			var gaveUp atomic.Bool
			hold := false
			held := func() {
				unlock, err := f.k.lock()
				if err != nil {
					t.Error(err)
					return
				}
				var once sync.Once
				timer := time.AfterFunc(3*time.Second, func() { gaveUp.Store(true); once.Do(unlock) })
				release = func() { timer.Stop(); once.Do(unlock) }
			}
			f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
				s := asBooked
				if hold {
					hold = false
					held()
					// A newer hour, which taking the answer over would write down.
					h := 9
					s.Hour = &h
				}
				return s, nil
			}
			after := func() {
				if release == nil {
					t.Error("the Control Plane was not asked last")
					return
				}
				if gaveUp.Load() {
					t.Error("waited for the keeper's lock")
				}
				release()
				release = nil
			}
			claimed := func() bool {
				all, err := f.k.claims()
				return err == nil && slices.ContainsFunc(all, func(x claim) bool { return x.Sources })
			}
			if at == "the source's call" {
				// during runs the daily run's last question, then what it lets go is the call.
				m.during = func() { hold = true }
				m.sent = after
			} else {
				m.onItems = func() {
					if claimed() {
						hold = true
					}
				}
			}
			f.ask = func(_ context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error) {
				*calls = append(*calls, asked{to, trigger, prompt})
				if persona == SourcePersona("ja") || persona == SourcePersona("en") {
					if at == "the records" {
						after()
					}
					return sourceReply, nil
				}
				return aboutOne, nil
			}
			f.morning()
			if gaveUp.Load() || len(*calls) != 2 {
				t.Errorf("waited %v, calls %d", gaveUp.Load(), len(*calls))
			}
		})
	}
}

// The planner's call goes to the vendor it was agreed for, under the planner's own last look.
func TestThePlannersCall(t *testing.T) {
	f, calls := speaking(t, factReply)
	s := &assistsrc.Service{}
	wirePlanner(s, f.k)
	v, ok := s.Vendor()
	if !ok || (chatx.Destination{Kind: v.Kind, Route: v.Route}) != f.to {
		t.Fatalf("vendor = %+v, %v", v, ok)
	}
	refuse := errors.New("no")
	if _, err := s.Write(true)(context.Background(), v, "system", "input", func() error { return refuse }); !errors.Is(err, refuse) {
		t.Errorf("refused: %v", err)
	}
	// The agreed vendor is what the call is bound to, whatever To says by then: the runner refuses
	// any other right before it sends.
	agreed := v
	f.to.Route = "elsewhere"
	if _, err := s.Write(false)(context.Background(), agreed, "system", "input", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].to.Route != agreed.Route {
		t.Errorf("calls = %+v", *calls)
	}
}
