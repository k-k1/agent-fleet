package watch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func pokeEngine(t *testing.T, hint Hint) (*Engine, *fakeSource, *clock) {
	t.Helper()
	src := &fakeSource{hint: hint}
	e, _, c := newTestEngine(src, &fakeSink{answer: Ready})
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	e.Tick(context.Background()) // the first read
	return e, src, c
}

func TestPokeBringsTheNextReadForwardAndNeverDeliversByItself(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	c.add(time.Minute)
	e.Tick(context.Background())
	if src.polls != 1 {
		t.Fatalf("polled early without a poke: %d", src.polls)
	}
	if !e.Poke("fake", "fake:o/r#1") {
		t.Fatal("a held subject was reported as not held")
	}
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 2 {
		t.Fatalf("the poke did not cause a read: %d polls", src.polls)
	}
}

func TestPokeForAnUnheldSubjectOrSourceDoesNothing(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	if e.Poke("fake", "fake:o/other#9") || e.Poke("github", "fake:o/r#1") {
		t.Fatal("poked a subject nobody holds")
	}
	c.add(9 * time.Minute) // before the 10 minute hint is due
	e.Tick(context.Background())
	if src.polls != 1 {
		t.Fatalf("an unheld poke caused a read: %d", src.polls)
	}
}

func TestPokeFloodCostsOneReadPerGap(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	for i := 0; i < 500; i++ {
		e.Poke("fake", "fake:o/r#1")
		e.Tick(context.Background())
	}
	if src.polls != 1 {
		t.Fatalf("pokes within the gap of the last read caused %d extra reads", src.polls-1)
	}
	c.add(pokeMinGap)
	for i := 0; i < 500; i++ {
		e.Poke("fake", "fake:o/r#1")
		e.Tick(context.Background())
	}
	if src.polls != 2 {
		t.Fatalf("a flood after the gap caused %d reads, want 1", src.polls-1)
	}
}

func TestPokeKeepsBackoff(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	src.err = context.DeadlineExceeded
	c.add(11 * time.Minute)
	e.Tick(context.Background()) // fails: backoff
	n := src.polls
	e.Poke("fake", "fake:o/r#1")
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != n {
		t.Fatal("a poke cut a failing subject's backoff short")
	}
}

func TestSubjectsListsLiveWatchesOnce(t *testing.T) {
	e, _, _ := pokeEngine(t, Hint{After: time.Minute})
	if _, err := e.Subscribe(context.Background(), Request{Owner: "b", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}}); err != nil {
		t.Fatal(err)
	}
	if got := e.Subjects(); len(got) != 1 || got[0].Subject != "fake:o/r#1" || got[0].Source != "fake" {
		t.Fatalf("subjects = %v", got)
	}
	e.Unsubscribe("a", e.List("a")[0].ID)
	if len(e.Subjects()) != 1 {
		t.Fatal("the subject must stay while a second watch holds it")
	}
	e.Unsubscribe("b", e.List("b")[0].ID)
	if got := e.Subjects(); len(got) != 0 {
		t.Fatalf("subjects after the last watch ended: %v", got)
	}
}

func TestActionsPokeKeyDropsTheFloorOnly(t *testing.T) {
	for in, want := range map[SubjectID]string{
		"github:o/r/actions/runs/5":                                   "github:o/r/actions/runs/5",
		"github:o/r/actions/runs/5/attempts/2":                        "github:o/r/actions/runs/5/attempts/2",
		"github:o/r/actions/workflows/ci.yml/after/10-20":             "github:o/r/actions/workflows/ci.yml",
		"github:o/r/actions/workflows/Ci.yaml/after/10-20/branch/a/b": "github:o/r/actions/workflows/Ci.yaml/branch/a/b",
	} {
		got, ok := ActionsPokeKey(in)
		if !ok || got != want {
			t.Errorf("ActionsPokeKey(%q) = %q, %v; want %q", in, got, ok, want)
		}
		if !IsActionsPokeKey(got) {
			t.Errorf("the key %q of %q is not accepted by IsActionsPokeKey", got, in)
		}
	}
	for _, in := range []SubjectID{"github:o/r#1", "github:o/r/actions/workflows/ci.yml", "x"} {
		if k, ok := ActionsPokeKey(in); ok {
			t.Errorf("ActionsPokeKey(%q) = %q", in, k)
		}
	}
	if IsActionsPokeKey("github:o/r/actions/workflows/ci.yml/after/1-2") {
		t.Error("the floor form passes as a key")
	}
}

func TestPokeMatchingPokesOnlyMatchesOfTheSource(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	if e.PokeMatching("fake", func(SubjectID) bool { return false }) || e.PokeMatching("other", func(SubjectID) bool { return true }) {
		t.Fatal("reported a subject held that nothing matched")
	}
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 1 {
		t.Fatalf("a poke that matched nothing caused a read: %d", src.polls)
	}
	if !e.PokeMatching("fake", func(s SubjectID) bool { return s == "fake:o/r#1" }) {
		t.Fatal("matching subject not held")
	}
	e.Tick(context.Background())
	if src.polls != 2 {
		t.Fatalf("the matching poke caused no read: %d", src.polls)
	}
}

func TestIsActionsPokeKeyIsAsStrictAsTheControlPlane(t *testing.T) {
	for k, want := range map[string]bool{
		"github:o/my_repo/actions/runs/5":                     true,
		"github:O/r/actions/runs/5":                           false,
		"github:o/r/actions/workflows/ci.yml/branch/a..b":     false,
		"github:o/r/actions/workflows/ci.yml/branch/-x":       false,
		"github:o/r/actions/workflows/ci.yml/branch/x/":       false,
		"github:o/r/actions/workflows/ci.yml/branch/feat/x-1": true,
	} {
		if IsActionsPokeKey(k) != want {
			t.Errorf("IsActionsPokeKey(%q) = %v", k, !want)
		}
	}
}

func TestPokedReadCarriesThePokeTimeAndOnlyOnce(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 10 * time.Minute})
	if !src.pokedSince.IsZero() {
		t.Fatalf("a scheduled read claimed a poke: %v", src.pokedSince)
	}
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	pokeAt := c.now()
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 2 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v, want the poke time %v", src.polls, src.pokedSince, pokeAt)
	}
	c.add(11 * time.Minute)
	e.Tick(context.Background())
	if src.polls != 3 || !src.pokedSince.IsZero() {
		t.Fatalf("polls=%d pokedSince=%v: the poke time outlived its read", src.polls, src.pokedSince)
	}
}

func TestPokeDuringAReadIsKeptAndBringsTheNextReadForward(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	c.add(pokeMinGap)
	var second time.Time
	src.onPoll = func() {
		c.add(time.Second)
		second = c.now()
		e.Poke("fake", "fake:o/r#1") // the webhook lands while the read is in flight
		src.onPoll = nil
	}
	e.Tick(context.Background())
	if src.polls != 2 {
		t.Fatalf("polls=%d", src.polls)
	}
	c.add(pokeMinGap / 2)
	e.Tick(context.Background())
	if src.polls != 2 {
		t.Fatalf("re-read inside the gap: %d polls", src.polls)
	}
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 3 || !src.pokedSince.Equal(second) {
		t.Fatalf("polls=%d pokedSince=%v, want a read for the second poke at %v", src.polls, src.pokedSince, second)
	}
}

func TestFailedPokedReadKeepsThePokeForTheRetry(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	pokeAt := c.now()
	c.add(pokeMinGap)
	src.err = errors.New("boom")
	e.Tick(context.Background())
	// A poke during the backoff is recorded too.
	c.add(time.Second)
	e.Poke("fake", "fake:o/r#1")
	pokeAt = c.now()
	src.err = nil
	c.add(time.Hour)
	e.Tick(context.Background())
	if src.polls != 3 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v, want the retry to carry %v", src.polls, src.pokedSince, pokeAt)
	}
}

func TestPokedAtSurvivesTheStateFile(t *testing.T) {
	at := time.Date(2026, 11, 22, 1, 2, 3, 0, time.UTC)
	b, err := json.Marshal(SubjectState{PokedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	var back SubjectState
	if err := json.Unmarshal(b, &back); err != nil || !back.PokedAt.Equal(at) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	var old SubjectState // a state file written before the field existed
	if err := json.Unmarshal([]byte(`{"next_poll":"2026-11-22T01:00:00Z"}`), &old); err != nil || !old.PokedAt.IsZero() {
		t.Fatalf("old state = %+v, %v", old, err)
	}
}

func TestGoneConfirmationReadsPastTheAnswerJustGiven(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	src.err = &ErrGone{"gone"}
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	c.add(pokeMinGap)
	e.Tick(context.Background())
	readAt := c.now()
	c.add(time.Hour)
	e.Tick(context.Background())
	if src.polls != 3 || src.pokedSince.Before(readAt) {
		t.Fatalf("polls=%d pokedSince=%v: the confirming read may reuse the answer given at %v", src.polls, src.pokedSince, readAt)
	}
}

func TestSecondWatchInsideTheGapDoesNotForceAnEarlyFreshRead(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	c.add(2 * time.Second)
	e.Poke("fake", "fake:o/r#1")
	c.add(time.Second)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "b", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Second) // 5 s after the first read: inside the gap
	e.Tick(context.Background())
	if src.polls != 1 {
		t.Fatalf("polls=%d: a poked read ran inside the gap", src.polls)
	}
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 2 || src.pokedSince.IsZero() {
		t.Fatalf("polls=%d pokedSince=%v: the read after the gap must be fresh", src.polls, src.pokedSince)
	}
}

func TestFailedReadKeepsTheOriginalPokeWithoutAnotherWebhook(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	pokeAt := c.now()
	c.add(pokeMinGap)
	src.err = errors.New("boom")
	e.Tick(context.Background()) // fails, backs off
	src.err = nil
	c.add(time.Second)
	e.Tick(context.Background())
	if src.polls != 2 {
		t.Fatalf("polls=%d: re-read before the backoff ended", src.polls)
	}
	c.add(time.Hour)
	e.Tick(context.Background())
	if src.polls != 3 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v, want the original poke %v", src.polls, src.pokedSince, pokeAt)
	}
}

func TestPokeUnservedHintKeepsThePokeUntilASuccessfulRead(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute, PokeUnserved: true})
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	pokeAt := c.now()
	c.add(pokeMinGap)
	e.Tick(context.Background())
	if src.polls != 2 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v", src.polls, src.pokedSince)
	}
	src.hint = Hint{After: 30 * time.Minute}
	c.add(time.Hour)
	e.Tick(context.Background())
	if src.polls != 3 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v: the unserved poke was dropped", src.polls, src.pokedSince)
	}
	c.add(time.Hour)
	e.Tick(context.Background())
	if src.polls != 4 || !src.pokedSince.IsZero() {
		t.Fatalf("polls=%d pokedSince=%v: a served poke outlived its read", src.polls, src.pokedSince)
	}
}

func TestPokeSurvivesARestartThroughTheStore(t *testing.T) {
	e, src, c := pokeEngine(t, Hint{After: 30 * time.Minute})
	st := e.store.(*memStore)
	c.add(time.Minute)
	e.Poke("fake", "fake:o/r#1")
	pokeAt := c.now()
	e2 := New(st, &fakeSink{answer: Ready}, src)
	e2.now = c.now
	c.add(pokeMinGap)
	e2.Tick(context.Background())
	if src.polls != 2 || !src.pokedSince.Equal(pokeAt) {
		t.Fatalf("polls=%d pokedSince=%v, want the first read after a restart to carry %v", src.polls, src.pokedSince, pokeAt)
	}
}

// #5501: the work-item panel pokes by repository and number, and a watch's subject keeps the
// spelling it was made with, so the match ignores the repository's case and nothing else.
func TestGitHubPullRequestMatch(t *testing.T) {
	m := GitHubPullRequest("k-k1/agent-fleet", 5497)
	for s, want := range map[SubjectID]bool{
		"github:k-k1/agent-fleet#5497":    true,
		"github:K-K1/Agent-Fleet#5497":    true,
		"github:k-k1/agent-fleet#549":     false,
		"github:k-k1/agent-fleet#54970":   false,
		"github:k-k1/agent-fleets#5497":   false,
		"bitbucket:k-k1/agent-fleet#5497": false,
	} {
		if got := m(s); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
}

func TestBitbucketPullRequestMatch(t *testing.T) {
	m := BitbucketPullRequest("Acme/Repo", 12)
	for s, want := range map[SubjectID]bool{
		"bitbucket:acme/repo#12":  true,
		"bitbucket:ACME/REPO#12":  true,
		"bitbucket:acme/repo#1":   false,
		"bitbucket:acme/repo#120": false,
		"bitbucket:acme/repos#12": false,
		"github:acme/repo#12":     false,
	} {
		if got := m(s); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
}
