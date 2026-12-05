package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// hookedTags is the tags source with a hook that runs inside Poll before the list is read, so a
// test can make a watch while a read is in flight.
type hookedTags struct {
	*GitHubTags
	onPoll func()
}

func (h *hookedTags) Poll(ctx context.Context, id SubjectID, raw json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error) {
	if f := h.onPoll; f != nil {
		h.onPoll = nil
		f()
	}
	return h.GitHubTags.Poll(ctx, id, raw, want)
}

type tagEngineRig struct {
	t    *testing.T
	f    *fakeGitHub
	src  *hookedTags
	e    *Engine
	sink *fakeSink
	c    *clock
}

func newTagEngineRig(t *testing.T, initial ...string) *tagEngineRig {
	f := newFakeGitHub()
	f.headers.Set("Date", "Tue, 10 Nov 2026 03:00:42 GMT") // every Resolve in the same GitHub second
	f.bodies[tagsPath("o/r", 1)] = tagList(initial...)
	src := &hookedTags{GitHubTags: NewGitHubTags(newTestGitHub(t, f))}
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(src, sink)
	return &tagEngineRig{t: t, f: f, src: src, e: e, sink: sink, c: c}
}

func (r *tagEngineRig) list(names ...string) { r.f.bodies[tagsPath("o/r", 1)] = tagList(names...) }

func (r *tagEngineRig) watch(owner string) Subscription {
	r.t.Helper()
	sub, err := r.e.Subscribe(context.Background(), Request{Owner: owner, Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}, Until: UntilDeadline})
	if err != nil {
		r.t.Fatal(err)
	}
	return sub
}

// tick runs the next read, past the subject's schedule.
func (r *tagEngineRig) tick() {
	r.c.add(releasesIdleAfter + time.Minute)
	r.e.Tick(context.Background())
}

func (r *tagEngineRig) told() string { return strings.Join(r.sink.told, ",") }

func TestTagsNewWatchOnASharedSubjectHidesNoTagFromAnEarlierWatch(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	a := r.watch("a")
	r.tick() // a's first read: nothing new
	// v1.9 is created after a's last read and before b's Resolve: news to a, history to b.
	r.list("v1.0", "v1.9")
	if b := r.watch("b"); b.Subject != a.Subject {
		t.Fatalf("not one shared subject: %s, %s", a.Subject, b.Subject)
	}
	r.list("v1.0", "v1.9", "v1.3") // v1.3 is created after b was made: news to both
	r.tick()
	if r.told() != "a:"+EventTagCreated+":v1.9,b:"+EventTagCreated+":v1.3" {
		t.Fatalf("told = %s", r.told())
	}
	if !strings.Contains(r.sink.notices[0], "v1.3") {
		t.Fatalf("a's notice dropped the other new tag: %s", r.sink.notices[0])
	}
	if strings.Contains(r.sink.notices[1], "v1.9") {
		t.Fatalf("b was told a tag that existed when it was made: %s", r.sink.notices[1])
	}
	// Both watches share the subject from here on: the next tag is told to both, once.
	r.list("v1.0", "v1.9", "v1.3", "v2.0")
	r.tick()
	r.tick()
	if r.told() != "a:"+EventTagCreated+":v1.9,b:"+EventTagCreated+":v1.3,a:"+EventTagCreated+":v2.0,b:"+EventTagCreated+":v2.0" {
		t.Fatalf("told = %s", r.told())
	}
	for _, s := range r.e.state.Subs {
		if len(s.Own) != 0 {
			t.Fatalf("own history outlived the read made for it: %s", s.Own)
		}
	}
}

func TestTagsWatchMadeDuringAReadKeepsItsOwnHistoryForItsOwnRead(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("a")
	r.tick()
	r.src.onPoll = func() {
		// b's Resolve lists x and y; the read in flight began before y was created.
		r.list("v1.0", "x", "y")
		r.watch("b")
		r.list("v1.0", "x")
	}
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x" {
		t.Fatalf("read in flight: told = %s", r.told())
	}
	// The first read made for b misses y once (a page shift); the read in flight never counted.
	r.list("v1.0", "x")
	r.tick()
	// y is listed again: news to a, history to b.
	r.list("v1.0", "x", "y")
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x,a:"+EventTagCreated+":y" {
		t.Fatalf("b's own read: told = %s", r.told())
	}
	r.list("v1.0", "x", "y", "z")
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x,a:"+EventTagCreated+":y,a:"+EventTagCreated+":z,b:"+EventTagCreated+":z" {
		t.Fatalf("told = %s", r.told())
	}
}

func TestTagsSplitSeedSeedsAFreshCursorWhole(t *testing.T) {
	g := &GitHubTags{}
	cur, own := g.SplitSeed(nil, []byte(`{"known":["a"]}`))
	if own != nil {
		t.Fatalf("the first watch kept its own history: %s", own)
	}
	cur, own = g.SplitSeed(cur, []byte(`{"known":["a","b"]}`))
	var c tagCursor
	_ = json.Unmarshal(cur, &c)
	if strings.Join(c.Known, ",") != "a" || !c.Seeded || string(own) != `{"known":["b"]}` {
		t.Fatalf("cursor %+v own %s", c, own)
	}
}

func TestTagsOwnHistoryOutlivesAReadThatMissedIt(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("a")
	r.tick()
	r.list("v1.0", "x")
	r.watch("b")
	// b's first read misses x once (a page shift): x is in no Known yet, so b keeps it as its own.
	r.list("v1.0")
	r.tick()
	r.list("v1.0", "x")
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x" {
		t.Fatalf("told = %s", r.told())
	}
	for _, s := range r.e.state.Subs {
		if len(s.Own) != 0 {
			t.Fatalf("own history kept after the shared Known took it: %s", s.Own)
		}
	}
}

func TestTagsOwnHistoryEndsAfterTwoCompleteReadsWithoutTheName(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("a")
	r.tick()
	r.list("v1.0", "x")
	r.watch("b")
	r.list("v1.0") // x deleted before any read listed it
	r.tick()
	r.tick()
	r.list("v1.0", "x") // and created again: news to both
	r.tick()
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x,b:"+EventTagCreated+":x" {
		t.Fatalf("told = %s", r.told())
	}
}

func TestTagsSettleKeepsWhatAnIncompleteReadDidNotList(t *testing.T) {
	g := &GitHubTags{}
	own := []byte(`{"known":["x","y"],"absent":["y"]}`)
	// An incomplete read keeps every name and starts the count of complete misses again.
	if got := string(g.Settle(own, []byte(`{"known":["v1.0"],"seeded":true}`))); got != `{"known":["x","y"]}` {
		t.Fatalf("incomplete read: %s", got)
	}
	if got := string(g.Settle(own, []byte(`{"known":["v1.0"],"seeded":true,"complete":true}`))); got != `{"known":["x"],"absent":["x"]}` {
		t.Fatalf("complete read: %s", got)
	}
	if got := g.Settle(own, []byte(`{"known":["x","y"],"seeded":true,"complete":true}`)); got != nil {
		t.Fatalf("listed names stayed own: %s", got)
	}
}

func TestTagsWatchAnswerAndListCarryNoOwnHistory(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("a")
	r.tick()
	r.list("v1.0", "x")
	for _, b := range []Subscription{r.watch("b"), r.watch("b")} {
		if j, _ := json.Marshal(b); strings.Contains(string(j), `"own"`) {
			t.Fatalf("answer carries own history: %s", j)
		}
	}
	if j, _ := json.Marshal(r.e.List("b")); strings.Contains(string(j), `"own"`) {
		t.Fatalf("list carries own history: %s", j)
	}
	if i := slicesIndexOwner(r.e.state.Subs, "b"); i < 0 || len(r.e.state.Subs[i].Own) == 0 {
		t.Fatal("the engine lost b's own history")
	}
}

func slicesIndexOwner(subs []Subscription, owner string) int {
	for i, s := range subs {
		if s.Owner == owner {
			return i
		}
	}
	return -1
}

func TestTagsTwinWatchesWithDifferentBaselinesAreEachTold(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("c") // another owner's watch seeds the shared cursor
	r.tick()
	r.list("v1.0", "x")
	r.watch("s") // x is s's first watch's own history
	r.list("v1.0")
	sub, err := r.e.Subscribe(context.Background(), Request{Owner: "s", Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}})
	if err != nil {
		t.Fatal(err)
	}
	// x is created again and z after it: both are news to s's second watch, z alone to its first.
	r.list("v1.0", "x", "z")
	r.tick()
	r.tick()
	var toS []string
	for i, n := range r.sink.notices {
		if strings.HasPrefix(r.sink.told[i], "s:") {
			toS = append(toS, n)
		}
	}
	if len(toS) != 2 || !strings.Contains(strings.Join(toS, "\n"), "Also created: x") {
		t.Fatalf("s was not told x by the watch that counts it as new: %q", toS)
	}
	if slicesIndexOwner(r.e.state.Subs, "s") < 0 || sub.Until != UntilFirst {
		t.Fatal("setup")
	}
}

func TestTagsOwnHistoryCountsOnlyCompleteMissesInARow(t *testing.T) {
	r := newTagEngineRig(t)
	// full lists exactly tagsMaxPages full pages, whose end a read cannot see; otherwise the list
	// is two names shorter, plus extra, and a read is complete.
	pages := func(full bool, extra ...string) {
		n := tagsMaxPages*tagsPerPage - 2
		if full {
			n += 2
		}
		var names []string
		for i := 0; i < n; i++ {
			names = append(names, fmt.Sprintf("f%03d", i))
		}
		names = append(names, extra...)
		for p := 1; p <= tagsMaxPages+1; p++ {
			lo, hi := min((p-1)*tagsPerPage, len(names)), min(p*tagsPerPage, len(names))
			r.f.bodies[tagsPath("o/r", p)] = tagList(names[lo:hi]...)
		}
	}
	pages(true)
	r.watch("a")
	r.tick()
	pages(false, "x")
	r.watch("b")
	pages(false) // complete, x missing
	r.tick()
	pages(true) // incomplete, x missing
	r.tick()
	pages(false) // complete, x missing: the first of a new count
	r.tick()
	pages(false, "x")
	r.tick()
	if r.told() != "a:"+EventTagCreated+":x" {
		t.Fatalf("told = %s", r.told())
	}
}

func TestTagsTwinToldByAWiderNoticeOfTheSameReadIsNotToldAgain(t *testing.T) {
	// own is created after the session's first watch and before its second, so it is news to
	// the first alone; w5 is created after both. own sorts after or before w5, so the wider
	// notice names either as its newest.
	for _, own := range []string{"w9", "w0"} {
		r := newTagEngineRig(t, "v1.0")
		r.watch("s")
		r.tick()
		r.list("v1.0", own)
		if _, err := r.e.Subscribe(context.Background(), Request{Owner: "s", Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}}); err != nil {
			t.Fatal(err)
		}
		r.list("v1.0", own, "w5")
		r.tick()
		r.tick()
		if len(r.sink.notices) != 1 || !strings.Contains(r.sink.notices[0], own) || !strings.Contains(r.sink.notices[0], "w5") {
			t.Fatalf("own=%s: notices = %q", own, r.sink.notices)
		}
		if len(r.e.List("s")) != 1 {
			t.Fatalf("own=%s: the until first twin did not end with the notice that told it", own)
		}
	}
}

func TestTagsCoverNeedsOneReadAndEveryTag(t *testing.T) {
	at := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	wide := tagEvent("o/r", "s", []string{"a", "b"}, nil, at)
	narrow := tagEvent("o/r", "s", []string{"a"}, nil, at)
	if !tagsCover(wide, narrow) || tagsCover(narrow, wide) {
		t.Fatal("containment")
	}
	if tagsCover(wide, tagEvent("o/r", "s", []string{"a"}, nil, at.Add(time.Second))) {
		t.Fatal("a tag of another read, perhaps recreated, was taken as told")
	}
	if !tagsCover(tagEvent("o/r", "s", []string{"a"}, map[string]int{"a": 1}, at), narrow) {
		t.Fatal("a generation suffix hid the name")
	}
}

func TestTagsTwinIsNotToldByANoticeThatLeavesItsTagsOut(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("s")
	r.tick()
	// Eleven tags news to the first watch alone, then x and z after the second is made: the
	// first watch's notice shows ten "Also created" items and leaves x out.
	names := []string{"v1.0"}
	for i := 0; i < 11; i++ {
		names = append(names, fmt.Sprintf("a%02d", i))
	}
	r.list(names...)
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "s", Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}}); err != nil {
		t.Fatal(err)
	}
	r.list(append(names, "x", "z")...)
	r.tick()
	r.tick()
	all := strings.Join(r.sink.notices, "\n")
	if len(r.sink.notices) != 2 || !strings.Contains(r.sink.notices[0], "more") || !strings.Contains(all, `"Also created: x"`) {
		t.Fatalf("x was never shown to s: %q", r.sink.notices)
	}
}

func TestTagsCoverCountsOnlyWhatTheNoticeShowsWhole(t *testing.T) {
	at := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	long := strings.Repeat("t", tagNameMax)
	wide := tagEvent("o/r", "s", []string{long, "z"}, nil, at)
	if tagsCover(wide, tagEvent("o/r", "s", []string{long}, nil, at)) {
		t.Fatal("a name the notice cuts was taken as told")
	}
}

func TestTagsTwinWithTheSameNoticeIsToldOnceEvenWhenItsTagsAreLeftOut(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("s")
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "s", Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	// Twelve tags in one read: both watches hold one notice whose last item is left out.
	names := []string{"v1.0"}
	for i := 0; i < 12; i++ {
		names = append(names, fmt.Sprintf("a%02d", i))
	}
	r.list(names...)
	r.tick()
	r.tick()
	if len(r.sink.notices) != 1 || !strings.Contains(r.sink.notices[0], "1 more") {
		t.Fatalf("notices = %q", r.sink.notices)
	}
	if len(r.e.List("s")) != 1 {
		t.Fatal("the until first twin did not end with the notice that told it")
	}
}

func TestTagsTwinKeepsTheStartOfALongNameOnlyItsNoticeShows(t *testing.T) {
	r := newTagEngineRig(t, "v1.0")
	r.watch("s")
	r.tick()
	// Eleven tags news to the first watch alone, then a 100-character x (sorting before z) and z
	// after the second is made. The first notice leaves x out; the twin's shows its start.
	names := []string{"v1.0"}
	for i := 0; i < 11; i++ {
		names = append(names, fmt.Sprintf("a%02d", i))
	}
	r.list(names...)
	if _, err := r.e.Subscribe(context.Background(), Request{Owner: "s", Source: TagsKind, Ref: "o/r:tags", Types: []string{EventTagCreated}}); err != nil {
		t.Fatal(err)
	}
	long := "b" + strings.Repeat("x", tagNameMax-1)
	r.list(append(names, long, "z")...)
	r.tick()
	r.tick()
	if len(r.sink.notices) != 2 || !strings.Contains(r.sink.notices[1], long[:noticeTextMax-len(tagAlsoPrefix)]) {
		t.Fatalf("the start of the long tag never reached s: %q", r.sink.notices)
	}
}

func TestTagsCoverComparesHowMuchOfANameIsShown(t *testing.T) {
	at := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	long := strings.Repeat("t", tagNameMax)
	// Both notices cut the long name the same way: the twin loses nothing.
	same := tagEvent("o/r", "s", []string{long, "z"}, nil, at)
	if !tagsCover(same, tagEvent("o/r", "s", []string{long, "z"}, nil, at)) {
		t.Fatal("an identical cut notice did not cover its twin")
	}
	// The twin names it whole in its summary, the sent notice only cuts it in a data line.
	if tagsCover(same, tagEvent("o/r", "s", []string{long}, nil, at)) {
		t.Fatal("a notice that shows less of a name covered a twin that shows more")
	}
	// A long repository cuts the summary: the newest name is shown only in part.
	cut := Event{Type: EventTagCreated, Version: "v1", Summary: strings.Repeat("r", noticeSummaryMax-1) + "v1.", At: at}
	if got := shownTags(cut)["v1"]; got != 1 {
		t.Fatalf("shown part of a name cut in the summary = %d", got)
	}
}
