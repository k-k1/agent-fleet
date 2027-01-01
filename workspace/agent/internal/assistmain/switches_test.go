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

// A pause made while the workspace was stopped is taken over once, so that it does not undo what was
// changed here since.
func TestSyncAppliesAVersionOnce(t *testing.T) {
	f, s, _ := switched(t)
	s.Paused = true
	sync := func() {
		t.Helper()
		if _, err := f.k.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	if !f.off() {
		t.Fatal("the pause was not taken over")
	}
	no := false
	f.change(VoiceChange{Off: &no})
	sync()
	if f.off() {
		t.Error("an applied version was applied again")
	}
	s.Version = 2
	sync()
	if !f.off() {
		t.Error("a newer version was not applied")
	}
	// Nothing is held: nothing is changed.
	s.Held, s.Version, s.Paused = false, 3, false
	sync()
	if !f.off() {
		t.Error("switches that are not held were applied")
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
