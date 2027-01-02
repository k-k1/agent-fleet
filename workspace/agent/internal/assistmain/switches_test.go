package assistmain

import (
	"context"
	"errors"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
)

func switched(t *testing.T) (*fixture, *Switches, *error) {
	f := setup(t)
	s, fail := &Switches{Held: true, Version: 1, Wake: true, Zone: "Asia/Tokyo"}, new(error)
	f.k.wake = make(chan struct{}, 1) // as the Agent's own
	f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) { return *s, *fail }
	return f, s, fail
}

func (f *fixture) off() bool {
	f.Helper()
	v, err := f.k.voice()
	if err != nil {
		f.Fatal(err)
	}
	return v.Off
}

// What the Control Plane holds is taken over, and an answer older than the last one is refused.
func TestSyncFollowsTheNewestVersion(t *testing.T) {
	f, s, _ := switched(t)
	nine := 9
	sync := func(version int64, paused bool) error {
		t.Helper()
		s.Version, s.Paused, s.Hour = version, paused, &nine
		return f.k.Sync(context.Background())
	}
	if err := sync(2, true); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.k.voice(); !v.Off || v.summaryHour() != 9 {
		t.Fatalf("not taken over: %+v", v)
	}
	// The answer of a version before arrives late.
	if err := sync(1, false); err == nil || !f.off() || f.k.heard.Load().Version != 2 {
		t.Errorf("an older answer was taken: %v, %+v", err, f.k.heard.Load())
	}
	// A restarted Agent heard nothing, and the file still says what was applied.
	f.k.heard.Store(nil)
	if err := sync(1, false); err == nil || !f.off() || f.k.heard.Load() != nil {
		t.Errorf("an older answer after a restart: %v", err)
	}
	// A change here that the Control Plane does not hold, as a failed one, is put right.
	no := false
	f.change(VoiceChange{Off: &no})
	if err := sync(2, true); err != nil || !f.off() {
		t.Errorf("the switch was not put right: %v", err)
	}
	if err := sync(3, false); err != nil || f.off() {
		t.Errorf("a newer version was not applied: %v", err)
	}
	// "Nothing is held" after something was is a late answer too.
	s.Held = false
	if err := sync(4, true); err == nil || f.off() {
		t.Errorf("switches that are not held: %v", err)
	}
}

// Checking an answer, writing it and publishing it are one step under the record's lock: otherwise an older
// answer that passed its check before a newer one was applied is written and heard over it.
func TestSyncAppliesAndPublishesUnderTheLock(t *testing.T) {
	f, _, _ := switched(t)
	unlock, err := f.k.lock()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.k.apply(Switches{Held: true, Version: 4, Paused: true}) }()
	select {
	case <-done:
		t.Fatal("applied while another writer held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	if f.k.heard.Load() != nil || f.off() {
		t.Errorf("published or written early: %+v, off %v", f.k.heard.Load(), f.off())
	}
	unlock()
	if err := <-done; err != nil || f.k.heard.Load().Version != 4 || !f.off() {
		t.Errorf("heard %+v, off %v, %v", f.k.heard.Load(), f.off(), err)
	}
}

// booked is a fixture at 08:01 of a workspace that was started for the summary of that date.
func booked(t *testing.T) (*fixture, *[]asked) {
	f, calls := atEight(t)
	f.k.booked.Store(bookedFrom("2026-12-29/3"))
	return f, calls
}

var asBooked = Switches{Held: true, Wake: true, Version: 3, Zone: "Asia/Tokyo"}

// A workspace that was started for a summary writes that one by itself, and only while what it was booked
// under stands, whether or not the call about it arrived and whenever during the run that changes. One
// that was started any other way goes by the pause switch alone, whatever the date.
func TestAStartedWorkspaceWritesOnlyItsBooking(t *testing.T) {
	withdrawn := Switches{Held: true, Version: 4}
	type answer struct {
		s    Switches
		fail error
	}
	for name, c := range map[string]struct {
		// boot is the value the start carried, "-" for a start by the member.
		boot string
		// before is heard before the run, facts once the Control Plane's facts were read, collected once
		// the Agent's own were.
		before, facts, collected *answer
		calls                    int
	}{
		"as booked":                     {calls: 1},
		"withdrawn":                     {facts: &answer{s: withdrawn}},
		"moved":                         {facts: &answer{s: Switches{Held: true, Wake: true, Version: 4}}},
		"paused":                        {facts: &answer{s: Switches{Held: true, Wake: true, Paused: true, Version: 4}}},
		"booked in another zone":        {facts: &answer{s: Switches{Held: true, Wake: true, Version: 3, Zone: "Europe/Paris"}}},
		"withdrawn while collecting":    {collected: &answer{s: withdrawn}},
		"an older answer after":         {before: &answer{s: withdrawn}},
		"cannot be asked":               {facts: &answer{fail: errors.New("unreachable")}},
		"cannot be asked later":         {collected: &answer{fail: errors.New("unreachable")}},
		"booked for another date":       {boot: "2026-12-28/3"},
		"booked for a later date":       {boot: "2026-12-30/3"},
		"an unreadable booking":         {boot: "x"},
		"a start by the member":         {boot: "-", facts: &answer{s: withdrawn}, calls: 1},
		"a start by the member, paused": {boot: "-", facts: &answer{s: Switches{Held: true, Paused: true, Version: 4}}},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := booked(t)
			switch c.boot {
			case "":
			case "-":
				f.k.booked.Store(bookedFrom(""))
			default:
				f.k.booked.Store(bookedFrom(c.boot))
			}
			now := answer{s: asBooked}
			f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) { return now.s, now.fail }
			if c.before != nil {
				now = *c.before
				if err := f.k.Sync(context.Background()); err != nil {
					t.Fatal(err)
				}
				now = answer{s: asBooked}
			}
			f.k.FromCP = func(context.Context) (Handed, error) {
				if c.facts != nil {
					now = *c.facts
				}
				return f.handed, nil
			}
			collect := f.k.Collect
			f.k.Collect = func(ctx context.Context, extracts bool) (assistfacts.Snapshot, error) {
				if c.collected != nil {
					now = *c.collected
				}
				return collect(ctx, extracts)
			}
			if err := f.k.Morning(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.k.writes.Wait()
			if len(*calls) != c.calls {
				t.Errorf("model calls = %d, want %d", len(*calls), c.calls)
			}
			// Refused before the claim: the day's summary is not taken by one that says it failed.
			if rec, err := f.k.load(); err != nil || len(rec.Messages) != 1+c.calls {
				t.Errorf("messages = %+v, %v", rec.Messages, err)
			}
		})
	}
}

// The same is asked right before the text goes to the model.
func TestTheModelCallChecksTheBooking(t *testing.T) {
	f, calls := booked(t)
	now := asBooked
	f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) { return now, nil }
	f.probe = func() { now.Wake, now.Version = false, 4 }
	if err := f.k.Morning(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.k.writes.Wait()
	if len(*calls) != 0 {
		t.Errorf("model calls = %d", len(*calls))
	}
}

// The Assistant does not speak by itself before it heard the switches once.
func TestNothingStartsUntilTheSwitchesWereHeard(t *testing.T) {
	f, _, fail := switched(t)
	*fail = errors.New("unreachable")
	if f.k.mayStart(context.Background()) {
		t.Error("may start without having heard")
	}
	*fail = nil
	if !f.k.mayStart(context.Background()) {
		t.Error("may not start")
	}
	*fail = errors.New("unreachable")
	if !f.k.mayStart(context.Background()) {
		t.Error("one failure after it was heard stops it")
	}
	*fail = errNoBridge
	g, _, gfail := switched(t)
	*gfail = errNoBridge
	if !g.k.mayStart(context.Background()) || g.k.bridged.Load() {
		t.Error("without a bridge there is nothing to hear")
	}
}

func TestSummaryRunChecksTheBooking(t *testing.T) {
	// The fixture's clock is 2026-12-27 in Asia/Tokyo.
	for name, c := range map[string]struct {
		body     string
		change   func(*Switches)
		accepted bool
	}{
		"as booked":  {body: `{"date":"2026-12-27","version":1}`, accepted: true},
		"paused":     {body: `{"date":"2026-12-27","version":1}`, change: func(s *Switches) { s.Paused = true }},
		"withdrawn":  {body: `{"date":"2026-12-27","version":1}`, change: func(s *Switches) { s.Wake = false }},
		"moved":      {body: `{"date":"2026-12-27","version":1}`, change: func(s *Switches) { s.Version = 2 }},
		"not held":   {body: `{"date":"2026-12-27","version":1}`, change: func(s *Switches) { s.Held = false }},
		"other date": {body: `{"date":"2026-12-28","version":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			f, s, _ := switched(t)
			if c.change != nil {
				c.change(s)
			}
			w := httptest.NewRecorder()
			handleSummaryRun(w, httptest.NewRequest(http.MethodPost, "/assistant/summary-run", strings.NewReader(c.body)), f.k)
			want := `"accepted":false`
			if c.accepted {
				want = `"accepted":true`
			}
			if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, want) || !strings.Contains(got, `"zone":"Asia/Tokyo"`) {
				t.Errorf("= %d %s", w.Code, got)
			}
			if len(f.k.wake) != map[bool]int{true: 1}[c.accepted] {
				t.Errorf("nudged %d", len(f.k.wake))
			}
		})
	}
}

// A call for a later date books a started workspace anew, and leaves one the member started as it is.
func TestSummaryRunBooksAStartedWorkspaceAnew(t *testing.T) {
	for boot, want := range map[string]*booking{"2026-12-26/1": {"2026-12-27", 1}, "": nil} {
		f, _, _ := switched(t)
		f.k.booked.Store(bookedFrom(boot))
		w := httptest.NewRecorder()
		handleSummaryRun(w, httptest.NewRequest(http.MethodPost, "/assistant/summary-run", strings.NewReader(`{"date":"2026-12-27","version":1}`)), f.k)
		if got := f.k.booked.Load(); got == nil != (want == nil) || got != nil && *got != *want {
			t.Errorf("boot %q: %+v", boot, got)
		}
	}
}

// Every unasked call passes the same gate: on a workspace started for a summary, the summary and the
// messages of the day alike are made only while the booking stands.
func TestNothingIsSaidByItselfOnceABookingIsVoid(t *testing.T) {
	void := Switches{Held: true, Version: 4, Zone: "Asia/Tokyo"}
	for name, c := range map[string]struct {
		s    Switches
		boot string
		says bool
	}{
		"ordinary, whatever was booked": {s: void, says: true},
		"booked and standing":           {s: asBooked, boot: "2026-12-29/3", says: true},
		"withdrawn":                     {s: void, boot: "2026-12-29/3"},
		"another zone":                  {s: Switches{Held: true, Wake: true, Version: 3, Zone: "Europe/Paris"}, boot: "2026-12-29/3"},
	} {
		for _, run := range []string{"morning", "day"} {
			t.Run(run+": "+name, func(t *testing.T) {
				var f *fixture
				var calls *[]asked
				if run == "morning" {
					f, calls = atEight(t)
				} else {
					f, calls = byDay(t)
					f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
				}
				f.k.booked.Store(bookedFrom(c.boot))
				f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) { return c.s, nil }
				before, err := f.k.load()
				if err != nil {
					t.Fatal(err)
				}
				if run == "morning" {
					err = f.k.Morning(context.Background())
				} else {
					err = f.k.Day(context.Background())
				}
				if err != nil {
					t.Fatal(err)
				}
				f.k.writes.Wait()
				// Silent means that nothing is claimed or stored either.
				after, err := f.k.load()
				if err != nil {
					t.Fatal(err)
				}
				if (len(*calls) == 1) != c.says || (len(after.Messages) > len(before.Messages)) != c.says {
					t.Errorf("model calls = %d, messages = %d, were %d", len(*calls), len(after.Messages), len(before.Messages))
				}
			})
		}
	}
}

// Opening the view does not lift what a void booking holds back: the member looking on is not them asking
// for the messages of the day.
func TestALookDoesNotLiftAVoidBooking(t *testing.T) {
	signer := memberorigintest.Install(t)
	f, calls := byDay(t)
	f.k.booked.Store(bookedFrom("2026-12-28/3"))
	f.k.SwitchesFromCP = func(context.Context, string) (Switches, error) {
		return Switches{Held: true, Version: 4, Zone: "Asia/Tokyo"}, nil
	}
	body := `{"refresh":"look"}`
	r := httptest.NewRequest(http.MethodPost, "/assistant/main", strings.NewReader(body))
	signer.Sign(r, []byte(body))
	rec := httptest.NewRecorder()
	handleOpen(rec, r, f.k)
	f.k.writes.Wait()
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
	f.day()
	if len(*calls) != 0 {
		t.Errorf("model calls = %d", len(*calls))
	}
}

// The model is reached by compose and by suggest, the call for the sources, and each of them by the
// runs listed here. A new caller has to be added to this list, having been thought about: what is not
// marked as asked passes mayUnasked.
func TestTheCallersOfTheModel(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	var marked []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"Ask", "compose", "speak", "suggest", "writeFound", "find"}, sel.Sel.Name) {
						got[sel.Sel.Name] = append(got[sel.Sel.Name], fn.Name.Name)
					}
				case *ast.KeyValueExpr:
					if key, ok := x.Key.(*ast.Ident); ok && key.Name == "asked" {
						marked = append(marked, fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	want := map[string][]string{"Ask": {"compose", "suggest", "wirePlanner"}, "compose": {"Day", "speak"}, "speak": {"open"},
		"suggest": {"writeFound"}, "writeFound": {"Resume", "find"}, "find": {"Resume", "open"}}
	for _, callers := range got {
		slices.Sort(callers)
	}
	slices.Sort(marked)
	// wirePlanner is the reading plan's: assistsrc asks its own gate right before the text leaves.
	// open marks the summary's. The sources go by the press alone.
	if !maps.EqualFunc(got, want, slices.Equal) || !slices.Equal(marked, []string{"open"}) {
		t.Errorf("callers = %v, asked set in %v", got, marked)
	}
}
