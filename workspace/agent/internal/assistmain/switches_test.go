package assistmain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func switched(t *testing.T) (*fixture, *Switches, *error) {
	f := setup(t)
	s, fail := &Switches{Held: true, Version: 1, Wake: true}, new(error)
	f.k.wake = make(chan struct{}, 1) // as the Agent's own
	f.k.SwitchesFromCP = func(context.Context) (Switches, error) { return *s, *fail }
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

// What the Control Plane holds is taken over, and an answer older than the last one is not.
func TestSyncFollowsTheNewestVersion(t *testing.T) {
	f, s, _ := switched(t)
	nine := 9
	sync := func(version int64, paused bool) {
		t.Helper()
		s.Version, s.Paused, s.Hour = version, paused, &nine
		if _, err := f.k.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sync(2, true)
	if v, _ := f.k.voice(); !v.Off || v.summaryHour() != 9 {
		t.Fatalf("not taken over: %+v", v)
	}
	// The answer of a version before arrives late.
	sync(1, false)
	if !f.off() {
		t.Error("an older answer resumed")
	}
	// A change here that the Control Plane does not hold, as a failed one, is put right.
	no := false
	f.change(VoiceChange{Off: &no})
	sync(2, true)
	if !f.off() {
		t.Error("the switch was not put right")
	}
	sync(3, false)
	if f.off() {
		t.Error("a newer version was not applied")
	}
	// Nothing is held: nothing is changed.
	s.Held = false
	sync(4, true)
	if f.off() {
		t.Error("switches that are not held were applied")
	}
}

// On a date the workspace was started for, the summary is written only while what it was started under
// stands, whether or not the call about it arrived. A start by the member writes it as ever.
func TestTheStartedDaysSummaryChecksTheBooking(t *testing.T) {
	for name, c := range map[string]struct {
		change Switches
		calls  int
	}{
		"as booked":         {Switches{Held: true, Wake: true, Version: 3, StartDay: "2026-12-29", StartVersion: 3}, 1},
		"withdrawn":         {Switches{Held: true, Version: 4, StartDay: "2026-12-29", StartVersion: 3}, 0},
		"moved":             {Switches{Held: true, Wake: true, Version: 4, StartDay: "2026-12-29", StartVersion: 3}, 0},
		"paused":            {Switches{Held: true, Wake: true, Paused: true, Version: 4}, 0},
		"started yesterday": {Switches{Held: true, Version: 4, StartDay: "2026-12-28", StartVersion: 3}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			// The permission stands when the run begins and changes while the facts are read.
			now := Switches{Held: true, Wake: true, Version: 3, StartDay: "2026-12-29", StartVersion: 3}
			f.k.SwitchesFromCP = func(context.Context) (Switches, error) { return now, nil }
			f.k.FromCP = func(context.Context) (Handed, error) { now = c.change; return f.handed, nil }
			if err := f.k.Morning(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.k.writes.Wait()
			if len(*calls) != c.calls {
				t.Errorf("model calls = %d, want %d", len(*calls), c.calls)
			}
		})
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
