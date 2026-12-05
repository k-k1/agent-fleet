package watch

import (
	"context"
	"encoding/json"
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
	if got := string(g.Settle(own, []byte(`{"known":["v1.0"],"seeded":true}`))); got != `{"known":["x","y"],"absent":["y"]}` {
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
