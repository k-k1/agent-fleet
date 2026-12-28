package assistmain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const made = `{"name":"snew","createdAt":"c1","display":"New"}`

// starter is a fixture with a failing pull request that work can start on.
type starter struct {
	*fixture
	launch  sessionx.LaunchLike
	whole   bool
	created []string
	create  func() (int, string)
	sight   map[string]sessionx.ThreadSight
}

func starts(t *testing.T) *starter {
	s := &starter{fixture: setup(t), whole: true, create: func() (int, string) { return 201, made }, sight: map[string]sessionx.ThreadSight{},
		launch: sessionx.LaunchLike{From: "s1", Dir: "/r/web", WorkingCopyID: "wc1", Kind: "claude", Driver: "tui", Route: "anthropic-subscription", Asks: true, Branch: "fix"}}
	pr := fact("pull_request", "checks_failed")
	pr.Key, pr.Item, pr.Work = "pr", "acme/web#7", &assistfacts.Work{Session: "s1", Folder: "web", Branch: "fix"}
	s.own.Facts = []assistfacts.Fact{pr}
	s.wire()
	return s
}

func (s *starter) wire() {
	var mu sync.Mutex
	s.k.Launch = func(string) (sessionx.LaunchLike, bool) { return s.launch, s.whole }
	s.k.Create = func(_ sessionx.LaunchLike, id, title, prompt string) (int, []byte) {
		mu.Lock()
		s.created = append(s.created, id+"|"+title+"|"+prompt)
		mu.Unlock()
		code, body := s.create()
		return code, []byte(body)
	}
	s.k.Sight = func(name, created string) sessionx.ThreadSight { return s.sight[name+"@"+created] }
}

// press presses the offer shown now.
func (s *starter) press() Press {
	s.Helper()
	v := s.open()
	if len(v.Offers) != 1 {
		s.Fatalf("offers = %+v", v.Offers)
	}
	return Press{Prompt: "Fix it", Offer: v.Offers[0]}
}

func lines(v View) string {
	var out []string
	for _, m := range v.Messages {
		if l := m.Thread; l != nil {
			out = append(out, strings.Trim(l.Event+":"+l.Session+":"+l.Reason+l.Outcome, ":"))
		}
	}
	return strings.Join(out, " ")
}

func TestOffers(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*starter, *assistfacts.Fact)
		offers int
		whole  bool
	}{
		"failing":           {func(*starter, *assistfacts.Fact) {}, 1, true},
		"ready":             {func(_ *starter, f *assistfacts.Fact) { f.Reasons = []string{"ready"} }, 0, false},
		"no working copy":   {func(_ *starter, f *assistfacts.Fact) { f.Work = nil }, 0, false},
		"last seen":         {func(_ *starter, f *assistfacts.Fact) { f.Seen = assistfacts.SeenLast }, 0, false},
		"route not known":   {func(s *starter, _ *assistfacts.Fact) { s.whole = false }, 1, false},
		"another branch":    {func(s *starter, _ *assistfacts.Fact) { s.launch.Branch = "main" }, 1, false},
		"session is absent": {func(s *starter, _ *assistfacts.Fact) { s.launch, s.whole = sessionx.LaunchLike{}, false }, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := starts(t)
			c.change(s, &s.own.Facts[0])
			if v := s.open(); len(v.Offers) != c.offers || (c.offers > 0 && v.Offers[0].Whole != c.whole) {
				t.Errorf("offers = %+v", v.Offers)
			}
		})
	}
}

func TestAPressStartsOnce(t *testing.T) {
	s := starts(t)
	p := s.press()
	first, err := s.k.Start(context.Background(), p)
	if err != nil || first.Session != "snew" || first.Receipt == "" {
		t.Fatalf("%+v %v", first, err)
	}
	// Also from a restarted Agent, and when the offer no longer holds.
	s.k = s.keeper(s.k.Path())
	s.wire()
	s.own.Facts = nil
	again, err := s.k.Start(context.Background(), p)
	if err != nil || again != first || len(s.created) != 1 {
		t.Errorf("%+v %v, created %v", again, err, s.created)
	}
	if want := first.Receipt + "|acme/web#7|Fix it"; s.created[0] != want {
		t.Errorf("created %q, want %q", s.created[0], want)
	}
	if v := s.open(); lines(v) != "started:snew" || len(v.Threads) != 1 || v.Threads[0].State != ThreadRunning {
		t.Errorf("lines %q, threads %+v", lines(v), v.Threads)
	}
}

func TestPressesAtOnceStartOne(t *testing.T) {
	s := starts(t)
	p := s.press()
	running, release := make(chan struct{}), make(chan struct{})
	s.create = func() (int, string) { close(running); <-release; return 201, made }
	done := make(chan error, 1)
	go func() { _, err := s.k.Start(context.Background(), p); done <- err }()
	<-running
	if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrStarting) {
		t.Errorf("a press during the start: %v", err)
	}
	if v := s.open(); v.Threads[0].State != ThreadStarting { // the view opens meanwhile
		t.Errorf("threads = %+v", v.Threads)
	}
	close(release)
	if err := <-done; err != nil || len(s.created) != 1 {
		t.Errorf("%v, created %v", err, s.created)
	}
	if v := s.open(); lines(v) != "started:snew" {
		t.Errorf("lines = %q", lines(v))
	}
}

func TestAChangeSinceItWasShownStartsNothing(t *testing.T) {
	for name, change := range map[string]func(*starter){
		"the model":           func(s *starter) { s.launch.Model = "other" },
		"the permission":      func(s *starter) { s.launch.Asks = false },
		"the copy":            func(s *starter) { s.launch.WorkingCopyID = "wc2" },
		"the version":         func(s *starter) { s.own.Facts[0].Version = "v2" },
		"a session beside":    func(s *starter) { s.own.Facts[0].Work.Beside = 1 },
		"no longer whole":     func(s *starter) { s.whole = false },
		"the fact has ended":  func(s *starter) { s.own.Facts = nil },
		"work is under way":   func(s *starter) { s.own.Facts[0].Work = nil },
		"the account":         func(s *starter) { s.launch.Account = "other" },
		"the budget":          func(s *starter) { s.launch.SpendCapUSD = 5 },
		"the branch":          func(s *starter) { s.launch.Branch = "main" },
		"another pull branch": func(s *starter) { s.own.Facts[0].Work.Branch = "b" },
	} {
		t.Run(name, func(t *testing.T) {
			s := starts(t)
			p := s.press()
			change(s)
			if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrStale) || len(s.created) != 0 {
				t.Errorf("%v, created %v", err, s.created)
			}
		})
	}
	s := starts(t)
	s.whole = false
	if _, err := s.k.Start(context.Background(), s.press()); !errors.Is(err, ErrStale) || len(s.created) != 0 {
		t.Errorf("an offer that can only be edited: %v, created %v", err, s.created)
	}
}

func TestARefusalGivesTheStartBack(t *testing.T) {
	s := starts(t)
	p := s.press()
	s.create = func() (int, string) { return 409, `{"error":{"code":"x"}}` }
	var refused *Refused
	if _, err := s.k.Start(context.Background(), p); !errors.As(err, &refused) || refused.Status != 409 || !strings.Contains(string(refused.Body), `"x"`) {
		t.Fatalf("%v", err)
	}
	s.create = func() (int, string) { return 201, made }
	if out, err := s.k.Start(context.Background(), p); err != nil || out.Session != "snew" {
		t.Errorf("%+v %v", out, err)
	}
}

func TestAnUnknownOutcomeIsNotRepeated(t *testing.T) {
	for name, create := range map[string]func() (int, string){
		"no answer":       func() (int, string) { return 0, "" },
		"unusable answer": func() (int, string) { return 201, `{}` },
	} {
		t.Run(name, func(t *testing.T) {
			s := starts(t)
			p := s.press()
			s.create = create
			for i := range 2 {
				if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrUnknown) || len(s.created) != 1 {
					t.Fatalf("press %d: %v, created %v", i, err, s.created)
				}
			}
			if v := s.open(); v.Threads[0].State != ThreadUnknown || lines(v) != "" {
				t.Errorf("threads = %+v", v.Threads)
			}
		})
	}
	t.Run("the Agent died during the start", func(t *testing.T) {
		s := starts(t)
		p := s.press()
		if _, _, err := s.k.claim(context.Background(), Thread{ID: "t", Key: p.Offer.Key, Version: p.Offer.Version, Item: "i", State: ThreadStarting, At: "t"}, nil); err != nil {
			t.Fatal(err)
		}
		s.k = s.keeper(s.k.Path())
		s.wire()
		if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrUnknown) || len(s.created) != 0 {
			t.Errorf("%v, created %v", err, s.created)
		}
	})
}

func TestThePromptIsBounded(t *testing.T) {
	s := starts(t)
	p := s.press()
	for _, bad := range []string{"", " \n", "\xff", strings.Repeat("あ", maxPrompt+1)} {
		p.Prompt = bad
		if _, err := s.k.Start(context.Background(), p); !errors.Is(err, ErrBadPress) || len(s.created) != 0 {
			t.Errorf("%.10q: %v", bad, err)
		}
	}
}

func TestLinesOfAThread(t *testing.T) {
	s := starts(t)
	if _, err := s.k.Start(context.Background(), s.press()); err != nil {
		t.Fatal(err)
	}
	s.own.Facts = nil
	step := func(what, want string) View {
		t.Helper()
		v := s.open()
		if v = s.open(); lines(v) != want { // a second look adds nothing
			t.Fatalf("%s: %q, want %q", what, lines(v), want)
		}
		return v
	}
	const at = "snew@c1"
	step("not readable", "started:snew")
	s.sight[at] = sessionx.ThreadSight{Read: true}
	step("under way", "started:snew")
	ask := fact("session", "question")
	ask.Sessions = []assistfacts.SessionRef{{Name: "snew"}}
	s.own.Facts = []assistfacts.Fact{ask}
	step("asks", "started:snew waits:snew:question")
	s.own.Facts[0].Version, s.own.Facts[0].Reasons = "vf", []string{"turn_failed"}
	step("a failed turn is no wait", "started:snew waits:snew:question")
	s.own.Facts[0].Version, s.own.Facts[0].Reasons = "v2", []string{"plan"}
	step("asks again", "started:snew waits:snew:question waits:snew:plan")
	s.sight[at] = sessionx.ThreadSight{Read: true, Ended: true, Outcome: "clean", EndedAt: "e", MovedTo: "smoved", MovedAt: "c2"}
	v := step("ended and moved", "started:snew waits:snew:question waits:snew:plan ended:snew:clean")
	if th := v.Threads[0]; th.Session != "smoved" || th.Created != "c2" || th.State != ThreadEnded || th.EndedAt != "e" {
		t.Fatalf("thread = %+v", th)
	}
	s.sight["smoved@c2"] = sessionx.ThreadSight{Read: true, Gone: true}
	if v = s.open(); !v.Threads[0].Gone || !strings.HasSuffix(lines(v), "ended:snew:clean") {
		t.Errorf("thread = %+v, lines %q", v.Threads[0], lines(v))
	}
}

func TestADamagedThreadIsLeftOutAlone(t *testing.T) {
	s := starts(t)
	if _, err := s.k.Start(context.Background(), s.press()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.k.Path())
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), `"threads":[`, `"threads":[{"id":3},{"id":"x"},`, 1))
	if err := os.WriteFile(s.k.Path(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := s.open(); len(v.Threads) != 1 || v.Threads[0].Session != "snew" || lines(v) != "started:snew" {
		t.Errorf("threads = %+v", v.Threads)
	}
}

func TestOnlyEndedThreadsMakeRoom(t *testing.T) {
	s := starts(t)
	p := s.press()
	rec, err := s.k.load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxThreads {
		th := Thread{ID: string(rune('0'+i%10)) + string(rune('a'+i/10)), Key: "k", Version: string(rune(0x4e00 + i)), Item: "i", State: ThreadUnknown, At: "t"}
		if i == 5 {
			th.State = ThreadEnded
		}
		rec.Threads = append(rec.Threads, th)
	}
	if err := s.k.save(rec, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.k.Start(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	v := s.open()
	if n := len(v.Threads); n != maxThreads || v.Threads[n-1].Session != "snew" || v.Threads[0].ID != rec.Threads[0].ID {
		t.Errorf("%d threads, last %+v", n, v.Threads[n-1])
	}
	for _, th := range v.Threads {
		if th.State == ThreadEnded {
			t.Errorf("the ended one stayed: %+v", th)
		}
	}
}

func TestStartIsOnlyTheMembers(t *testing.T) {
	s := starts(t)
	rec := httptest.NewRecorder()
	handleStart(rec, httptest.NewRequest(http.MethodPost, "/assistant/start", strings.NewReader(`{}`)), s.k)
	if rec.Code != http.StatusForbidden || len(s.created) != 0 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A second Agent of a rolling deployment shares the record but no memory.
func TestTwoAgentsStartOne(t *testing.T) {
	s := starts(t)
	p := s.press()
	one := s.k
	s.k = s.keeper(one.Path())
	s.wire()
	two := s.k
	var wg sync.WaitGroup
	for _, k := range []*Keeper{one, two, one, two} {
		wg.Go(func() { _, _ = k.Start(context.Background(), p) })
		wg.Go(func() { _, _ = k.Open(context.Background(), Handed{}) })
	}
	wg.Wait()
	if v := s.open(); len(s.created) != 1 || len(v.Threads) != 1 || v.Threads[0].Session != "snew" {
		t.Errorf("created %v, threads %+v", s.created, v.Threads)
	}
}

func TestTheRecordIsHeldAgainstASecondAgent(t *testing.T) {
	s := starts(t)
	unlock, err := s.keeper(s.k.Path()).lock()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = s.k.Open(context.Background(), Handed{}) }()
	select {
	case <-done:
		t.Error("the record was written under another's lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	<-done
}

// An ended thread whose fact is still there would be offered again.
func TestAThreadOfAPresentFactStays(t *testing.T) {
	s := starts(t)
	p := s.press()
	if _, err := s.k.Start(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	rec, err := s.k.load()
	if err != nil {
		t.Fatal(err)
	}
	rec.Threads[0].State = ThreadEnded
	for i := range maxThreads {
		rec.Threads = append(rec.Threads, Thread{ID: "x", Key: "k", Version: string(rune(0x4e00 + i)), Item: "i", State: ThreadEnded, At: "t"})
	}
	if err := s.k.save(rec, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.k.claim(context.Background(), Thread{ID: "n", Key: "n", Version: "n", Item: "i", State: ThreadStarting, At: "t"}, s.own.Facts); err != nil {
		t.Fatal(err)
	}
	if out, err := s.k.Start(context.Background(), p); err != nil || out.Session != "snew" || len(s.created) != 1 {
		t.Errorf("%+v %v, created %v", out, err, s.created)
	}
}

func TestAnArchivedThread(t *testing.T) {
	s := starts(t)
	if _, err := s.k.Start(context.Background(), s.press()); err != nil {
		t.Fatal(err)
	}
	s.sight["snew@c1"] = sessionx.ThreadSight{Read: true, Archived: true}
	if v := s.open(); !v.Threads[0].Archived {
		t.Errorf("thread = %+v", v.Threads[0])
	}
}
