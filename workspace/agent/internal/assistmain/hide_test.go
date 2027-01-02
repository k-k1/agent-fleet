package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

func (f *fixture) hide(x assistfacts.Fact, until string) []Hidden {
	f.Helper()
	h, err := f.k.Hide(x.Key, x.Version, until)
	if err != nil {
		f.Fatal(err)
	}
	return h
}

func (f *fixture) source(name string, off bool) {
	f.Helper()
	v := f.change(VoiceChange{Source: &SourceChange{Name: name, Off: &off}})
	if !slices.Contains(v.Sources, SourceChoice{Name: name, Off: off}) {
		f.Fatalf("sources = %+v", v.Sources)
	}
}

func TestWhatIsHiddenIsInNoSummary(t *testing.T) {
	for name, c := range map[string]struct {
		until    string
		tomorrow bool // it is back the next day
	}{
		"later": {HideDay, true}, "not needed": {HideChange, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			x, y := fact("session", "question"), fact("pull_request", "ready")
			f.own.Facts = []assistfacts.Fact{x, y}
			f.hide(x, c.until)
			v := f.open()
			if m := v.Messages[0]; keys(m.Facts) != y.Key || m.More != 0 {
				t.Errorf("message = %+v", m)
			}
			if len(v.Facts) != 2 || len(v.Hidden) != 1 || v.Hidden[0].Key != x.Key {
				t.Errorf("the view does not tell what is hidden: %+v %+v", v.Facts, v.Hidden)
			}
			f.now = f.now.Add(24 * time.Hour)
			if v := f.open(); strings.Contains(keys(v.Messages[1].Facts), x.Key) != c.tomorrow || (len(v.Hidden) == 0) != c.tomorrow {
				t.Errorf("the next day: %+v %+v", v.Messages[1], v.Hidden)
			}
			f.now = f.now.Add(24 * time.Hour)
			f.hide(x, c.until)
			f.own.Facts[0].Version = "v2"
			if v := f.open(); !strings.Contains(keys(v.Messages[2].Facts), x.Key) || len(v.Hidden) != 0 {
				t.Errorf("its next occurrence: %+v %+v", v.Messages[2], v.Hidden)
			}
		})
	}
}

func TestLaterEndsWithTheMembersDay(t *testing.T) {
	f := setup(t) // 23:30
	x := fact("session", "question")
	f.own.Facts = []assistfacts.Fact{x}
	f.hide(x, HideDay)
	f.now = f.now.Add(29 * time.Minute)
	if v := f.open(); len(v.Hidden) != 1 {
		t.Errorf("before midnight: %+v", v.Hidden)
	}
	f.now = f.now.Add(time.Minute)
	if v := f.open(); len(v.Hidden) != 0 {
		t.Errorf("after midnight: %+v", v.Hidden)
	}
}

func TestShowAgain(t *testing.T) {
	f := setup(t)
	x, y := fact("session", "question"), fact("pull_request", "ready")
	f.hide(y, HideChange)
	if h := f.hide(x, HideDay); len(h) != 2 {
		t.Errorf("hidden = %+v", h)
	}
	if h := f.hide(x, HideNot); len(h) != 1 || h[0].Key != y.Key {
		t.Errorf("hidden = %+v", h)
	}
}

func TestASourceThatIsOff(t *testing.T) {
	f, calls := speaking(t, good)
	f.own.Sources = []assistfacts.Source{{Name: assistfacts.SourceSessions}, {Name: assistfacts.SourcePullRequests, Read: true}}
	f.source(assistfacts.SourceSessions, true)
	v := f.open(Fact{Fact: fact("work_item", "in_progress")})
	if m := v.Messages[0]; keys(m.Facts) != "pull_request:ready work_item:in_progress" || len(m.Unsure) != 0 {
		t.Errorf("message = %+v", m)
	}
	f.k.writes.Wait()
	if len(*calls) != 1 || strings.Contains((*calls)[0].prompt, `"kind":"session"`) || strings.Contains((*calls)[0].prompt, `"notFullyRead":`) || f.extracts.Load() {
		t.Errorf("calls = %+v, extracts %v", *calls, f.extracts.Load())
	}
	f.source(assistfacts.SourcePullRequests, true)
	f.refresh("p1")
	if m := f.last(); len(m.Facts) != 0 || len(m.Unsure) != 2 || m.Unsure[0].Reasons[0] != "off" || len(*calls) != 1 {
		t.Errorf("a quiet day is claimed for sources that are off: %+v", m)
	}
	f.source(assistfacts.SourceSessions, false)
	f.refresh("p2")
	if m := f.last(); keys(m.Facts) != "session:question" {
		t.Errorf("turned on again: %+v", m)
	}
}

func TestADayLeavesOutWhatIsHidden(t *testing.T) {
	for name, hide := range map[string]func(f *fixture, x assistfacts.Fact){
		"later":      func(f *fixture, x assistfacts.Fact) { f.hide(x, HideDay) },
		"not needed": func(f *fixture, x assistfacts.Fact) { f.hide(x, HideChange) },
		"off":        func(f *fixture, _ assistfacts.Fact) { f.source(assistfacts.SourcePullRequests, true) },
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			x := f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)
			f.own.Facts = []assistfacts.Fact{x}
			hide(f, x)
			if ms := f.day(); len(ms) != 0 || len(*calls) != 0 {
				t.Errorf("messages = %+v", ms)
			}
			if b, _ := f.k.dayBook(); b.Used != 0 {
				t.Errorf("it took a place of the day: %+v", b)
			}
		})
		t.Run(name+", as the text goes out", func(t *testing.T) {
			f, calls := byDay(t)
			x, y := f.happened("pull_request", "checks_failed", "v1", 4*time.Minute), f.happened("session", "turn_failed", "v2", 4*time.Minute)
			f.own.Facts = []assistfacts.Fact{x, y}
			f.probe = func() { hide(f, x) }
			if ms := f.day(); len(*calls) != 0 || len(ms) != 1 || keys(ms[0].Facts) != y.Key || ms[0].Said != nil {
				t.Errorf("messages = %+v, %d calls", ms, len(*calls))
			}
		})
		t.Run(name+", during the call", func(t *testing.T) {
			f, _ := byDay(t)
			x, y := f.happened("pull_request", "checks_failed", "v1", 4*time.Minute), f.happened("session", "turn_failed", "v2", 4*time.Minute)
			f.own.Facts = []assistfacts.Fact{x, y}
			f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
				hide(f, x)
				return aboutOne, nil
			}
			if ms := f.day(); len(ms) != 1 || keys(ms[0].Facts) != y.Key || ms[0].Said != nil {
				t.Errorf("messages = %+v", ms)
			}
		})
	}
}

func TestASummaryAsksForWhatIsHiddenAgain(t *testing.T) {
	for name, hide := range map[string]func(f *fixture){
		"hidden": func(f *fixture) { f.hide(f.own.Facts[0], HideChange) },
		"off":    func(f *fixture) { f.source(assistfacts.SourcePullRequests, true) },
	} {
		f, calls := speaking(t, good)
		f.probe = func() { hide(f) }
		f.open()
		if m := f.last(); len(*calls) != 0 || m.Said.State != SaidFailed {
			t.Errorf("%s: %d calls, %+v", name, len(*calls), m.Said)
		}
	}
	f, _ := speaking(t, good)
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		f.source(assistfacts.SourcePullRequests, true)
		return good, nil
	}
	f.open()
	if m := f.last(); m.Said.State != SaidFailed {
		t.Errorf("the text of a source that was turned off during the call: %+v", m.Said)
	}
}

func TestAHiddenChangeDuringTheCollectionCounts(t *testing.T) {
	f := setup(t)
	x := fact("session", "question")
	f.own.Facts = []assistfacts.Fact{x}
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, e bool) (assistfacts.Snapshot, error) {
		f.hide(x, HideChange)
		return collect(ctx, e)
	}
	if v := f.open(); len(v.Messages[0].Facts) != 0 || len(v.Hidden) != 1 {
		t.Errorf("view = %+v", v)
	}
	f.k.Collect = func(ctx context.Context, e bool) (assistfacts.Snapshot, error) {
		f.source(assistfacts.SourceSessions, true)
		return collect(ctx, e)
	}
	if v := f.open(); !slices.Contains(v.Voice.Sources, SourceChoice{Name: assistfacts.SourceSessions, Off: true}) {
		t.Errorf("sources = %+v", v.Voice.Sources)
	}
}

func TestAnExtractOfASessionHiddenDuringTheCollectionStaysBack(t *testing.T) {
	f, calls := speaking(t, good)
	x := fact("session", "question")
	x.Sessions = []assistfacts.SessionRef{{Name: "s1"}}
	f.own.Facts[slices.IndexFunc(f.own.Facts, func(y assistfacts.Fact) bool { return y.Key == x.Key })] = x
	f.own.Extracts = []assistfacts.Extract{{Session: "s1", Kind: "question", Text: "Which plum?"}}
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, e bool) (assistfacts.Snapshot, error) {
		f.hide(x, HideChange)
		return collect(ctx, e)
	}
	f.open()
	f.k.writes.Wait()
	if len(*calls) != 1 || strings.Contains((*calls)[0].prompt, "plum") {
		t.Errorf("calls = %+v", *calls)
	}
}

func TestWhichExtractsGoOut(t *testing.T) {
	about := func(kind, session string) Fact {
		return Fact{Fact: assistfacts.Fact{Key: kind + session, Version: "v", Kind: kind, Sessions: []assistfacts.SessionRef{{Name: session}}}}
	}
	facts := []Fact{about("session", "a"), about("pull_request", "a"), about("session", "b")}
	all := []assistfacts.Extract{{Session: "a", Text: "x"}, {Session: "b", Text: "x"}, {Session: "c", Text: "x"}}
	threads := []Thread{{Session: "c", From: []string{assistfacts.SourcePullRequests, sourceWorkItems}}}
	for name, c := range map[string]struct {
		v    Voice
		want string
	}{
		"nothing hidden":                 {Voice{}, "a b c"},
		"its only fact is hidden":        {Voice{hides: hides{Facts: []Hidden{{Key: "sessionb", Version: "v"}}}}, "a c"},
		"another fact is about it":       {Voice{hides: hides{Facts: []Hidden{{Key: "sessiona", Version: "v"}}}}, "b c"},
		"the thread is made from it":     {Voice{hides: hides{Off: []string{sourceWorkItems}}}, "a b"},
		"the extracts are off":           {Voice{NoExtracts: true}, ""},
		"the sessions are off":           {Voice{hides: hides{Off: []string{assistfacts.SourceSessions}}}, ""},
		"a source that none is made of":  {Voice{hides: hides{Off: []string{sourceQueues}}}, "a b c"},
		"the pull request keeps its own": {Voice{hides: hides{Off: []string{assistfacts.SourcePullRequests}}}, "a b"},
	} {
		got, from := c.v.extracts(all, facts, threads, time.Now())
		var names []string
		for _, e := range got {
			names = append(names, e.Session)
		}
		if strings.Join(names, " ") != c.want || strings.HasSuffix(c.want, "c") != slices.Contains(from, sourceWorkItems) {
			t.Errorf("%s: %v from %v", name, names, from)
		}
	}
	off := Voice{hides: hides{Off: []string{assistfacts.SourcePullRequests}}}
	if got, _ := off.extracts(all[2:], []Fact{about("pull_request", "c")}, nil, time.Now()); len(got) != 0 {
		t.Errorf("a session that only a source that is off tells of: %+v", got)
	}
	// A fact its first prompt told of, which is not about its session.
	aside := Voice{hides: hides{Facts: []Hidden{{Key: "plum", Version: "v"}}}}
	for name, c := range map[string]struct {
		from []string
		stay bool
	}{"of the fact": {[]string{origin("plum", "v")}, true}, "of its next version": {[]string{origin("plum", "w")}, false}, "not known": {everySource(), true}, "an earlier Agent": {nil, true}} {
		one := []Thread{{Session: "c", From: c.from}}
		if got, _ := aside.extracts(all[2:], nil, one, time.Now()); (len(got) == 0) != c.stay {
			t.Errorf("%s: %+v", name, got)
		}
	}
	threads[0].From = nil // of an earlier Agent
	if _, from := (Voice{}).extracts(all, facts, threads, time.Now()); !slices.Contains(from, sourceQueues) {
		t.Errorf("text made with it does not say so: %v", from)
	}
	if got, _ := (Voice{hides: hides{Off: []string{sourceQueues}}}).extracts(all, facts, threads, time.Now()); len(got) != 2 {
		t.Errorf("a thread that does not say what it was made from: %+v", got)
	}
}

// What a model added to a first prompt goes with any source its call was given.
func TestAStartFromASourceThatIsOff(t *testing.T) {
	const advised = `{"opening":"One waits.","proposals":[{"id":"f1","opinion":"I would look.","prompt":"Look at CI first."}]}`
	begin := func(t *testing.T) (*starter, Press) {
		s := starts(t)
		s.to, s.known = home, true
		s.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) { return advised, nil }
		s.change(VoiceChange{Seen: &home})
		s.open(Fact{Fact: fact("work_item", "open")})
		if m := s.last(); m.Said.State != SaidDone || !slices.Contains(m.Said.From, sourceWorkItems) || !slices.Contains(m.Said.From, assistfacts.SourcePullRequests) {
			t.Fatalf("said = %+v", m.Said)
		}
		p := s.press()
		p.Prompt = "Fix it\n\nLook at CI first."
		return s, p
	}
	s, p := begin(t)
	if _, err := s.k.Start(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if v := s.open(); !slices.Contains(v.Threads[0].From, sourceWorkItems) || !slices.Contains(v.Threads[0].From, assistfacts.SourcePullRequests) {
		t.Errorf("thread = %+v", v.Threads[0])
	} else if work := fact("work_item", "open"); !slices.Contains(v.Threads[0].From, origin(work.Key, work.Version)) {
		t.Errorf("the thread does not name the facts: %v", v.Threads[0].From)
	}
	s, p = begin(t)
	s.source(sourceWorkItems, true)
	if got := s.open(Fact{Fact: fact("work_item", "open")}).Messages[0].Said.Proposals[0]; got.Prompt != "" || got.Opinion == "" {
		t.Errorf("the view still offers it: %+v", got)
	}
	s.source(sourceWorkItems, false)
	if got := s.last().Said.Proposals[0]; got.Prompt == "" {
		t.Error("it was taken from the record")
	}
	s.source(sourceWorkItems, true)
	if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrStale) || len(s.created) != 0 {
		t.Errorf("with what the model added: %v", err)
	}
	p.Prompt = "Fix it"
	if _, err := s.k.Start(context.Background(), p); err != nil {
		t.Errorf("without it: %v", err)
	}
	s, p = begin(t)
	s.source(assistfacts.SourcePullRequests, true)
	p.Prompt = "Fix it"
	if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrStale) || len(s.open().Offers) != 0 {
		t.Errorf("of a pull request while they are off: %v", err)
	}
}

func TestADamagedRecordOfWhatIsHidden(t *testing.T) {
	f, calls := speaking(t, good)
	if err := os.WriteFile(f.k.hidesPath(), []byte(`{"off":`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.open()
	if m := f.last(); len(m.Facts) != 0 || len(*calls) != 0 {
		t.Errorf("it is taken for nothing hidden: %+v", m)
	}
	f.source(assistfacts.SourceSessions, false)
	f.refresh("p1")
	if m := f.last(); keys(m.Facts) != "session:question" {
		t.Errorf("one source turned on: %+v", m)
	}
	f, calls = speaking(t, good)
	if err := os.Mkdir(f.k.hidesPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.k.Open(context.Background(), Handed{signed: true}); err == nil || len(*calls) != 0 {
		t.Error("a view although it is not known what is hidden")
	}
	for _, s := range []string{`null`, `{"facts":[{"key":"k","version":"v","until":"soon"}]}`, `{"facts":[{"key":"k"}]}`, `{"off":[null]}`} {
		f := setup(t)
		_ = os.MkdirAll(filepath.Dir(f.k.hidesPath()), 0o700)
		if err := os.WriteFile(f.k.hidesPath(), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if h, err := f.k.readHides(); err != nil || !h.covers(Fact{Fact: fact("later", "x")}, f.now) || !h.covers(Fact{Fact: fact("session", "question")}, f.now) {
			t.Errorf("%s: %+v %v", s, h, err)
		}
	}
}

func TestTheEndOfADay(t *testing.T) {
	for _, c := range []struct{ zone, at, end string }{
		{"Asia/Tokyo", "2026-12-30T23:30:00+09:00", "2026-12-31T00:00:00+09:00"},
		{"America/Havana", "2026-03-07T20:00:00-05:00", "2026-03-08T01:00:00-04:00"}, // midnight is skipped
		{"America/Havana", "2026-10-31T20:00:00-04:00", "2026-11-01T00:00:00-04:00"}, // 00:00 comes twice
		{"Asia/Gaza", "2021-10-28T20:00:00+03:00", "2021-10-29T00:00:00+03:00"},      // twice, east of UTC
	} {
		zone, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		at, _ := time.Parse(time.RFC3339, c.at)
		end, _ := time.Parse(time.RFC3339, c.end)
		if got := nextDay(at.In(zone)); !got.Equal(end) {
			t.Errorf("%s: %v", c.at, got)
		}
	}
}

func TestAnOlderTabDoesNotShowTheNextOccurrence(t *testing.T) {
	f := setup(t)
	x := fact("session", "question")
	next := x
	next.Version = "v2"
	f.hide(next, HideChange)
	if h := f.hide(x, HideNot); len(h) != 1 || h[0].Version != "v2" {
		t.Errorf("hidden = %+v", h)
	}
	if h := f.hide(x, HideDay); len(h) != 2 {
		t.Errorf("hidden = %+v", h)
	}
}

func TestASummaryOfNothingButHiddenSaysSo(t *testing.T) {
	f := setup(t)
	x := fact("session", "question")
	f.own.Facts = []assistfacts.Fact{x}
	f.hide(x, HideChange)
	if m := f.open().Messages[0]; len(m.Facts) != 0 || m.Hidden != 1 {
		t.Errorf("message = %+v", m)
	}
}

func TestAReplyAboutWhatWasHiddenDuringTheCallIsDropped(t *testing.T) {
	f, _ := speaking(t, good)
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		f.hide(f.own.Facts[0], HideDay)
		return good, nil
	}
	f.open()
	if m := f.last(); m.Said.State != SaidFailed || len(m.Facts) != 1 || m.Facts[0].Key == f.own.Facts[0].Key || m.More != 0 {
		t.Errorf("message = %+v, said = %+v", m, m.Said)
	}
}

// A link between a session and a fact can come during the call, which the extract then is about too.
func TestAnExtractDoesNotOutliveANewHiding(t *testing.T) {
	was := hides{Facts: []Hidden{{Key: "a", Version: "v"}}, Off: []string{sourceQueues}}
	in := material{facts: []Fact{{Fact: fact("session", "question")}}, hides: was}
	more, off := was, was
	more.Facts = append(slices.Clone(was.Facts), Hidden{Key: "b", Version: "v"})
	off.Off = append(slices.Clone(was.Off), assistfacts.SourcePullRequests)
	for name, c := range map[string]struct {
		h      hides
		quoted bool
		stale  bool
	}{"nothing new": {was, true, false}, "a fact": {more, true, true}, "a source": {off, true, true}, "without extracts": {more, false, false}} {
		if got := in.stale(Voice{hides: c.h}, c.quoted, time.Now()); got != c.stale {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestNoExtractWithoutTheThreads(t *testing.T) {
	f, calls := speaking(t, good)
	f.own.Extracts = []assistfacts.Extract{{Session: "s1", Kind: "answer", Text: "a plum"}}
	_ = os.WriteFile(f.k.threadsPath(), []byte("{"), 0o600)
	f.open()
	f.k.writes.Wait()
	if len(*calls) != 1 || strings.Contains((*calls)[0].prompt, "plum") {
		t.Errorf("calls = %+v", *calls)
	}
}

func TestAHiddenMessageIsNotNotified(t *testing.T) {
	f, _ := atEight(t)
	f.unnotified = errors.New("no")
	_ = f.k.Morning(context.Background())
	if len(f.k.unsent) != 1 {
		t.Fatalf("unsent = %+v", f.k.unsent)
	}
	f.hide(f.own.Facts[0], HideChange)
	f.hide(f.handed.Facts[0].Fact, HideChange)
	if err := f.k.notifyUnsent(); err != nil || len(f.k.unsent) != 0 || len(f.noticed) != 0 {
		t.Errorf("%v, unsent = %+v, notified = %v", err, f.k.unsent, f.noticed)
	}
}

func TestOnlyTheMemberHides(t *testing.T) {
	f := setup(t)
	rec := httptest.NewRecorder()
	handleHide(rec, httptest.NewRequest("POST", "/assistant/hide", strings.NewReader(`{"key":"k","version":"v","until":"day"}`)), f.k)
	if _, err := os.Stat(f.k.hidesPath()); rec.Code != 403 || err == nil {
		t.Errorf("without a signature: %d, written %v", rec.Code, err == nil)
	}
	for body, whole := range map[string]bool{`{"key":"k","version":"v","until":""}`: true, `{"key":"k","version":"v","until":"day"}`: true,
		`{"key":"k","version":"v"}`: false, `{"key":"k","version":"v","until":null}`: false, `{"key":"k","version":"v","until":"x"}`: false, `{"version":"v","until":""}`: false} {
		var c hideChange
		if err := json.Unmarshal([]byte(body), &c); err != nil || c.whole() != whole {
			t.Errorf("%s: %v", body, err)
		}
	}
	off := false
	for _, c := range []SourceChange{{Name: "other", Off: &off}, {Name: sourceQueues}} {
		if (VoiceChange{Source: &c}).whole() {
			t.Errorf("taken: %+v", c)
		}
	}
}

func TestAThreadHasNoLineAboutAHiddenWait(t *testing.T) {
	s := starts(t)
	if _, err := s.k.Start(context.Background(), s.press()); err != nil {
		t.Fatal(err)
	}
	s.sight["snew@c1"] = sessionx.ThreadSight{Read: true}
	q := fact("session", "question")
	q.Sessions = []assistfacts.SessionRef{{Name: "snew"}}
	s.own.Facts = append(s.own.Facts, q)
	s.hide(q, HideChange)
	if got := lines(s.open()); strings.Contains(got, "waits") {
		t.Errorf("lines = %s", got)
	}
	s.hide(q, HideNot)
	if got := lines(s.open()); !strings.Contains(got, "waits") {
		t.Errorf("shown again: %s", got)
	}
}

func TestANotificationThatWaitsIsForWhatIsInSight(t *testing.T) {
	f, _ := byDay(t)
	x, y := f.happened("pull_request", "checks_failed", "v1", 4*time.Minute), f.happened("session", "turn_failed", "v2", 4*time.Minute)
	f.own.Facts, f.unnotified = []assistfacts.Fact{x, y}, errors.New("no")
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		return "", errors.New("no")
	} // both stand in it
	_ = f.k.Day(context.Background())
	if len(f.k.unsent) != 1 {
		t.Fatalf("unsent = %+v", f.k.unsent)
	}
	f.hide(x, HideChange) // the other one has a notification of its own
	if err := f.k.notifyUnsent(); err != nil || len(f.k.unsent) != 0 || len(f.noticed) != 0 {
		t.Errorf("%v, unsent = %+v, notified = %v", err, f.k.unsent, f.noticed)
	}
	f.k.unsent = []unsent{{"gone", f.k.mustFrom()}}
	if _ = f.k.notifyUnsent(); len(f.noticed) != 0 {
		t.Errorf("a message that is there no longer: %v", f.noticed)
	}
}

func (k *Keeper) mustFrom() string { v, _ := k.voice(); return v.day.From }

func TestAViewWithoutItsVoiceStillLeavesOutWhatIsOff(t *testing.T) {
	f := setup(t)
	f.source(assistfacts.SourceSessions, true)
	_ = os.Remove(f.k.voicePath())
	if err := os.Mkdir(f.k.voicePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.k.Open(context.Background(), Handed{signed: true}); err == nil {
		t.Error("a view that cannot say which sources are off")
	}
}

// The words of the advice can stand in the fixed wording too, which then is not the advice.
func TestWhatAFirstPromptIsMadeFrom(t *testing.T) {
	f := Fact{Fact: fact("pull_request", "checks_failed")}
	rec := record{Messages: []Message{{Said: &Said{State: SaidDone, From: []string{sourceWorkItems, origin("a", "v")}, Proposals: []Proposal{{Key: f.Key, Prompt: "Checks failed"}}}}}}
	if got := rec.madeFrom("Its state: Checks failed.\nFix it.", f); len(got) != 2 {
		t.Errorf("fixed wording: %v", got)
	}
	if got := rec.madeFrom("Its state: Checks failed.\nFix it.\n\nThe Assistant thinks:\nChecks failed\n", f); !slices.Contains(got, sourceWorkItems) || !slices.Contains(got, origin("a", "v")) {
		t.Errorf("with the advice: %v", got)
	}
	// A later advice that ends like the earlier one is not made from its sources.
	rec.Messages = append(rec.Messages, Message{Said: &Said{State: SaidDone, From: []string{sourceQueues}, Proposals: []Proposal{{Key: f.Key, Prompt: "Run it again.\nChecks failed"}}}})
	for range 2 {
		if got := rec.madeFrom("Fix it.\n\nThe Assistant thinks:\nRun it again.\nChecks failed", f); slices.Contains(got, sourceWorkItems) || !slices.Contains(got, sourceQueues) {
			t.Errorf("with the longer advice: %v", got)
		}
		slices.Reverse(rec.Messages)
	}
}

func TestTheFactsOfATextAreBounded(t *testing.T) {
	var in material
	for i := range maxOrigins {
		in.facts = append(in.facts, Fact{Fact: fact("session", strings.Repeat("x", i+1))})
	}
	for i := range in.facts {
		in.facts[i].Key = strings.Repeat("k", i+1)
	}
	if got := in.sources(false); len(got) != maxOrigins+1 || slices.Contains(got, fromUnknown) {
		t.Errorf("%d of them", len(got))
	}
	in.bred = []string{sourceQueues, origin("one", "more")}
	if got := in.sources(true); !slices.Contains(got, fromUnknown) || !slices.Contains(got, sourceQueues) || !slices.Contains(got, assistfacts.SourceSessions) || len(got) > 5 {
		t.Errorf("one more: %v", got)
	}
}
