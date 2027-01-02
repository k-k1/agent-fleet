package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

const aboutOne = `{"opening":"A check failed.","proposals":[{"id":"f1","opinion":"I would look.","result":"It is green."}]}`

// byDay is a fixture at noon whose member was told of the messages during the day an hour ago.
func byDay(t *testing.T) (*fixture, *[]asked) {
	f, calls := speaking(t, aboutOne)
	f.own.Facts, f.over = nil, true
	f.now = time.Date(2026, 12, 28, 11, 0, 0, 0, f.now.Location())
	f.change(VoiceChange{Seen: &home, Terms: dayTerms})
	f.now = f.now.Add(time.Hour)
	f.day() // the day begins
	return f, calls
}

func (f *fixture) happened(kind, reason, version string, ago time.Duration) assistfacts.Fact {
	x := fact(kind, reason)
	x.Key, x.Version, x.Since = kind+":"+version, version, f.now.Add(-ago).UTC().Format(time.RFC3339)
	x.Sessions = []assistfacts.SessionRef{{Name: "s-" + version, Display: version}}
	return x
}

func (f *fixture) day() []Message {
	f.Helper()
	if err := f.k.Day(context.Background()); err != nil {
		f.Fatal(err)
	}
	rec, err := f.k.load()
	if err != nil {
		f.Fatal(err)
	}
	return rec.Messages
}

func TestAnEventIsToldOnce(t *testing.T) {
	f, calls := byDay(t)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
	ms := f.day()
	if len(ms) != 1 || ms[0].Kind != KindDay || ms[0].Said == nil || ms[0].Said.State != SaidDone || ms[0].Said.Opening != "A check failed." || !ms[0].whole() {
		t.Fatalf("messages = %+v", ms)
	}
	if len(f.noticed) != 1 || f.noticed[0] != ms[0].ID {
		t.Errorf("notified = %v", f.noticed)
	}
	if !strings.Contains((*calls)[0].prompt, "一日のまとめではありません") || (*calls)[0].trigger != "auto" {
		t.Errorf("call = %+v", (*calls)[0])
	}
	f.k = f.keeper(f.k.Path()) // a restarted Agent
	_ = os.Remove(f.k.Path())  // the claim outlives the conversation
	if ms := f.day(); len(ms) != 0 || len(*calls) != 1 {
		t.Errorf("told again: %+v", ms)
	}
	f.own.Facts[0].Version = "v2" // it was mended and failed once more
	if ms := f.day(); len(ms) != 1 || len(*calls) != 2 {
		t.Errorf("the next occurrence: %+v", ms)
	}
}

func TestWhatIsAnEvent(t *testing.T) {
	for name, c := range map[string]struct {
		kind, reason string
		ago          time.Duration
		change       func(f *fixture, x *assistfacts.Fact)
		told, noted  bool
	}{
		"a failed check":           {"pull_request", "checks_failed", 4 * time.Minute, nil, true, true},
		"one of this moment":       {"pull_request", "checks_failed", time.Minute, nil, false, false},
		"ready to merge":           {"pull_request", "ready", 4 * time.Minute, nil, true, false},
		"requested changes":        {"pull_request", "changes_requested", time.Hour / 2, nil, false, false},
		"a sign-in":                {"sign_in", "sign_in_again", 4 * time.Minute, nil, true, true},
		"a failed turn":            {"session", "turn_failed", 4 * time.Minute, nil, true, false},
		"a question":               {"session", "question", 16 * time.Minute, nil, true, false},
		"a question just put":      {"session", "question", 14 * time.Minute, nil, false, false},
		"from before it was on":    {"pull_request", "checks_failed", 2 * time.Hour, nil, false, false},
		"uncommitted work":         {"working_copy", "uncommitted", time.Hour / 2, nil, false, false},
		"last seen some time ago":  {"pull_request", "checks_failed", 4 * time.Minute, func(_ *fixture, x *assistfacts.Fact) { x.Seen = assistfacts.SeenLast }, false, false},
		"a session on screen":      {"session", "question", 16 * time.Minute, func(f *fixture, x *assistfacts.Fact) { f.screen = x.Sessions[0].Name }, false, false},
		"its session is on screen": {"pull_request", "checks_failed", 4 * time.Minute, func(f *fixture, x *assistfacts.Fact) { f.screen = x.Sessions[0].Name }, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			x := f.happened(c.kind, c.reason, "v1", c.ago)
			if c.change != nil {
				c.change(f, &x)
			}
			f.own.Facts = []assistfacts.Fact{x}
			if ms := f.day(); (len(ms) == 1) != c.told || len(*calls) != len(ms) || (len(f.noticed) == 1) != c.noted {
				t.Errorf("messages = %+v, notified = %v", ms, f.noticed)
			}
			if b, _ := f.k.dayBook(); (b.Used == 1) != c.told {
				t.Errorf("claims = %+v", b)
			}
		})
	}
}

func TestWhatHappensTogetherIsOneMessage(t *testing.T) {
	f, calls := byDay(t)
	f.own.Facts = []assistfacts.Fact{
		f.happened("pull_request", "ready", "old", 4*time.Minute), f.happened("pull_request", "checks_failed", "young", time.Minute),
		f.happened("session", "question", "waits", 13*time.Minute), f.happened("session", "turn_failed", "failed", time.Minute)}
	ms := f.day()
	if len(ms) != 1 || ms[0].More != 2 || !strings.Contains((*calls)[0].prompt, `"turn_failed"`) {
		t.Fatalf("messages = %+v", ms)
	}
	f.now = f.now.Add(time.Minute)
	if f.day(); len(*calls) != 1 {
		t.Error("the one that went along was told again")
	}
	f.now = f.now.Add(15 * time.Minute)
	if ms := f.day(); len(ms) != 2 || keys(ms[1].Facts) != "session:waits" {
		t.Errorf("the question that goes on waiting: %+v", ms)
	}
}

func TestTheDayHasALimit(t *testing.T) {
	f, calls := byDay(t)
	two := 2
	f.change(VoiceChange{Limit: &two}) // holds from the next day
	if b, _ := f.k.dayBook(); b.Limit != defaultLimit {
		t.Fatalf("the day that has begun: %+v", b)
	}
	f.now = f.now.AddDate(0, 0, 1)
	tell := func(version string, want int) {
		t.Helper()
		f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", version, 4*time.Minute)}
		if f.day(); len(*calls) != want {
			t.Errorf("%s: %d calls, want %d", version, len(*calls), want)
		}
	}
	tell("a", 1)
	five := 5
	f.change(VoiceChange{Limit: &five})
	tell("b", 2)
	tell("c", 2)
	east, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.In(east) // where the next day has begun already or not
	tell("d", 2)
	f.now = f.now.AddDate(0, 0, 1)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "d", 4*time.Minute)}
	if f.day(); len(*calls) != 2 {
		t.Error("what had no place yesterday was told today")
	}
	for i, v := range []string{"e", "f", "g"} {
		tell(v, 3+i)
	}
	f.now = f.now.AddDate(0, 0, -1) // a clock that was set back
	tell("h", 6)
	tell("i", 7)
	tell("j", 7)
}

func TestQuietHours(t *testing.T) {
	f, calls := byDay(t)
	x := f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)
	f.own.Facts = []assistfacts.Fact{x}
	noon := f.now
	for hour, quiet := range map[int]bool{21: false, 22: true, 23: true, 24: true, 31: true} {
		f.now = time.Date(noon.Year(), noon.Month(), noon.Day(), hour, 59, 0, 0, noon.Location())
		v, _ := f.k.voice()
		if v.quiet(f.now) != quiet {
			t.Errorf("%d:59 quiet = %v", hour, !quiet)
		}
	}
	f.now = time.Date(noon.Year(), noon.Month(), noon.Day(), 23, 0, 0, 0, noon.Location())
	if f.day(); len(*calls) != 0 {
		t.Error("it spoke at night")
	}
	f.now = f.now.Add(9 * time.Hour)
	if f.day(); len(*calls) != 1 {
		t.Error("what happened at night is told in the morning")
	}
	if (Voice{day: dayVoice{Quiet: &Quiet{From: 9, To: 9}}}).quiet(noon) || !(Voice{day: dayVoice{Quiet: &Quiet{From: 12, To: 13}}}).quiet(noon) {
		t.Error("a span of the member's")
	}
}

func TestTheDayNeedsTheNewFirstMessage(t *testing.T) {
	yes, no := true, false
	other := chatx.Destination{Kind: "claude", Route: "anthropic-api"}
	for name, set := range map[string]func(f *fixture){
		"the earlier first message": func(f *fixture) {
			_ = os.Remove(f.k.dayVoicePath())
			f.change(VoiceChange{Seen: &home})
		},
		"never shown":       func(f *fixture) { _ = os.Remove(f.k.voicePath()); _ = os.Remove(f.k.dayVoicePath()) },
		"damaged voice":     func(f *fixture) { _ = os.WriteFile(f.k.dayVoicePath(), []byte(`{`), 0o600) },
		"switched off":      func(f *fixture) { f.change(VoiceChange{Off: &yes}) },
		"on again just now": func(f *fixture) { f.change(VoiceChange{Off: &yes}); f.change(VoiceChange{Off: &no}) },
		"damaged claims":    func(f *fixture) { _ = os.WriteFile(f.k.dayPath(), []byte(`{`), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
			set(f)
			_ = f.k.Day(context.Background())
			if rec, _ := f.k.load(); len(rec.Messages) != 0 || len(*calls) != 0 {
				t.Errorf("messages = %+v, %d calls", rec.Messages, len(*calls))
			}
		})
	}
	t.Run("another destination has fixed wording", func(t *testing.T) {
		f, calls := byDay(t)
		f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
		f.to = other
		if ms := f.day(); len(ms) != 1 || ms[0].Said != nil || len(*calls) != 0 || len(f.noticed) != 1 {
			t.Errorf("messages = %+v, %d calls", ms, len(*calls))
		}
	})
	f, _ := byDay(t)
	if v := f.change(VoiceChange{}); !v.Seen || v.Terms != sourceTerms || v.Shown != dayTerms || v.Limit != defaultLimit || v.Quiet != defaultQuiet {
		t.Errorf("view = %+v", v)
	}
	_ = os.Remove(f.k.dayVoicePath())
	if v := f.change(VoiceChange{Seen: &home}); !v.Seen || v.Shown >= v.Terms {
		t.Errorf("an older Console showed the earlier first message: %+v", v)
	}
}

// What the member did while the model wrote counts.
func TestAMessageThatNoLongerHolds(t *testing.T) {
	yes := true
	for name, c := range map[string]struct {
		during func(f *fixture)
		left   int
	}{
		"dealt with":        {func(f *fixture) { f.own.Facts = nil }, 0},
		"another version":   {func(f *fixture) { f.own.Facts[0].Version = "v9" }, 0},
		"opened meanwhile":  {func(f *fixture) { f.screen = "s-v1" }, 0},
		"switched off":      {func(f *fixture) { f.change(VoiceChange{Off: &yes}) }, 0},
		"quiet hours began": {func(f *fixture) { f.now = f.now.Add(11 * time.Hour) }, 0},
		"nothing":           {func(*fixture) {}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := byDay(t)
			f.own.Facts = []assistfacts.Fact{f.happened("session", "turn_failed", "v1", 4*time.Minute)}
			f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
				c.during(f)
				return aboutOne, nil
			}
			if ms := f.day(); len(ms) != c.left {
				t.Errorf("messages = %+v", ms)
			}
			if b, err := f.k.dayBook(); err != nil || b.Used != 1 {
				t.Errorf("the place is not given back: %+v %v", b, err)
			}
		})
	}
}

func TestScreens(t *testing.T) {
	now := time.Now()
	s := &screen{now: func() time.Time { return now }, seen: map[string]time.Time{}}
	s.put([]string{"a"})
	if !s.shows("a") || s.shows("b") {
		t.Error("what is on screen")
	}
	now = now.Add(screenFor + time.Second)
	if s.shows("a") {
		t.Error("a report holds for a while only")
	}
	for body, want := range map[string]int{`{"sessions":["x"]}`: http.StatusNoContent, `{"sessions":[]}`: http.StatusNoContent, `{"sessions":[""]}`: http.StatusBadRequest, `x`: http.StatusBadRequest} {
		w := httptest.NewRecorder()
		if HandleScreen(w, httptest.NewRequest(http.MethodPost, "/assistant/screen", strings.NewReader(body))); w.Code != want {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	if !screens.shows("x") {
		t.Error("a report did not arrive")
	}
	bad := 99
	for _, c := range []VoiceChange{{Limit: &bad}, {Quiet: &Quiet{From: 24}}} {
		if c.whole() {
			b, _ := json.Marshal(c)
			t.Errorf("accepted %s", b)
		}
	}
}

// A member who travels gets no second allowance out of the same day.
func TestADayKeepsItsZone(t *testing.T) {
	zone := func(name string) *time.Location {
		l, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	tokyo, west, east := zone("Asia/Tokyo"), zone("America/Los_Angeles"), zone("Pacific/Kiritimati")
	evening := time.Date(2026, 12, 28, 21, 30, 0, 0, tokyo)
	d := dayBook{}.at(evening, tokyo, Voice{})
	d.Used = 5
	if got := d.at(evening, east, Voice{}); got.Used != 5 || got.Date != "2026-12-28" {
		t.Errorf("where the next day has begun: %+v", got)
	}
	if got := d.at(evening.Add(3*time.Hour), west, Voice{}); got.Used != 5 {
		t.Errorf("where the same date goes on: %+v", got)
	}
	if got := d.at(evening.Add(3*time.Hour), tokyo, Voice{}); got.Used != 0 || got.Date != "2026-12-29" || got.Limit != defaultLimit {
		t.Errorf("the next day: %+v", got)
	}
}

func TestTheMembersWordsReachTheirOwnDestination(t *testing.T) {
	other := chatx.Destination{Kind: "claude", Route: "anthropic-api"}
	f, calls := byDay(t)
	f.to = other
	if v := f.change(VoiceChange{Seen: &other}); !v.Seen || v.Shown != 0 { // an older Console
		t.Errorf("view = %+v", v)
	}
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
	if ms := f.day(); len(ms) != 1 || ms[0].Said != nil || len(*calls) != 0 {
		t.Errorf("messages = %+v, %d calls", ms, len(*calls))
	}
	if v := f.change(VoiceChange{Seen: &other, Terms: dayTerms}); v.Shown != dayTerms {
		t.Errorf("view = %+v", v)
	}
}

func TestWithoutAModel(t *testing.T) {
	f, calls := byDay(t)
	_ = os.Remove(f.k.voicePath())
	_ = os.Remove(f.k.dayVoicePath())
	if v := f.change(VoiceChange{Terms: dayTerms}); v.Shown != 0 {
		t.Errorf("there is a destination, which it did not name: %+v", v)
	}
	f.to = chatx.Destination{}
	f.known = false
	if v := f.change(VoiceChange{Terms: dayTerms}); v.Shown != 0 {
		t.Errorf("not known yet: %+v", v)
	}
	f.known = true
	if v := f.change(VoiceChange{Terms: dayTerms}); v.Shown != dayTerms || v.Seen {
		t.Errorf("view = %+v", v)
	}
	f.day()
	f.now = f.now.Add(10 * time.Minute)
	f.own.Facts = []assistfacts.Fact{f.happened("sign_in", "sign_in_again", "v1", 4*time.Minute)}
	if ms := f.day(); len(ms) != 1 || ms[0].Said != nil || len(*calls) != 0 || len(f.noticed) != 1 {
		t.Errorf("messages = %+v, %d calls", ms, len(*calls))
	}
	f.to = home
	if v := f.change(VoiceChange{}); v.Shown != 0 || v.Seen {
		t.Errorf("a model can be used now, and was never named: %+v", v)
	}
}

// An older Agent saves voice.json without what it does not know.
func TestAnOlderAgentKeepsTheDay(t *testing.T) {
	f, _ := byDay(t)
	none := 0
	f.change(VoiceChange{Limit: &none, Quiet: &Quiet{From: 1, To: 2}})
	b, _ := os.ReadFile(f.k.voicePath())
	var old struct {
		Seen            *chatx.Destination `json:"seen"`
		Off, NoExtracts bool
	}
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]any{"seen": old.Seen, "noExtracts": true})
	_ = os.WriteFile(f.k.voicePath(), b, 0o600)
	if v := f.change(VoiceChange{}); v.Limit != 0 || v.Quiet != (Quiet{From: 1, To: 2}) || v.Shown != dayTerms || v.Extracts {
		t.Errorf("view = %+v", v)
	}
	_ = os.WriteFile(f.k.voicePath(), []byte(`{`), 0o600)
	if v := f.change(VoiceChange{}); v.Limit != 0 || !v.Off {
		t.Errorf("beside a damaged voice: %+v", v)
	}
}

// The opening can speak of every fact the model was given.
func TestAPartThatNoLongerHoldsTakesTheText(t *testing.T) {
	yes, no := true, false
	other := chatx.Destination{Kind: "claude", Route: "anthropic-api"}
	for name, c := range map[string]struct {
		during func(f *fixture)
		keys   string
		said   bool
	}{
		"nothing":        {func(*fixture) {}, "sign_in:b", true},
		"the other one":  {func(f *fixture) { f.own.Facts = f.own.Facts[:1] }, "pull_request:a", false},
		"the chosen one": {func(f *fixture) { f.own.Facts = f.own.Facts[1:] }, "sign_in:b", false},
		"another reason": {func(f *fixture) { f.own.Facts[0].Reasons = []string{"conflict"} }, "sign_in:b pull_request:a", false},
		"not read again": {func(f *fixture) { f.own.Facts[1].Seen = assistfacts.SeenLast }, "pull_request:a", false},
		"another route":  {func(f *fixture) { f.to = other }, "sign_in:b pull_request:a", false},
		"off and on again": {func(f *fixture) {
			f.change(VoiceChange{Off: &yes})
			f.now = f.now.Add(time.Second)
			f.change(VoiceChange{Off: &no})
		}, "", false},
		"extracts were sent": {func(f *fixture) { f.change(VoiceChange{Extracts: &no}) }, "sign_in:b", true}, // none was quoted
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := byDay(t)
			f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute), f.happened("sign_in", "sign_in_again", "b", 4*time.Minute)}
			f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
				f.own.Facts = []assistfacts.Fact{f.own.Facts[0], f.own.Facts[1]}
				c.during(f)
				return aboutOne, nil
			}
			ms := f.day()
			if c.keys == "" {
				if len(ms) != 0 {
					t.Errorf("messages = %+v", ms)
				}
				return
			}
			if len(ms) != 1 || keys(ms[0].Facts) != c.keys || (ms[0].Said != nil) != c.said {
				t.Errorf("messages = %+v", ms)
			}
		})
	}
}

// What the call was given is asked about right before it, and again before the message is stored.
func TestQuotedTextGoesWithTheConsent(t *testing.T) {
	no := false
	for name, late := range map[string]bool{"before the call": false, "after it": true} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			x := f.happened("session", "turn_failed", "a", 4*time.Minute)
			f.own.Facts = []assistfacts.Fact{x}
			f.own.Extracts = []assistfacts.Extract{{Session: x.Sessions[0].Name, Text: "the words"}}
			f.probe = func() { f.change(VoiceChange{Extracts: &no}) }
			if late {
				f.probe = nil
				ask := f.ask
				f.ask = func(ctx context.Context, to chatx.Destination, a, b, c string) (string, error) {
					defer f.change(VoiceChange{Extracts: &no})
					return ask(ctx, to, a, b, c)
				}
			}
			if ms := f.day(); len(ms) != 1 || ms[0].Said != nil || (len(*calls) == 1) != late {
				t.Errorf("messages = %+v, %d calls", ms, len(*calls))
			}
		})
	}
}

func TestQuietHoursBeginBeforeTheCall(t *testing.T) {
	f, calls := byDay(t)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
	f.probe = func() { f.now = f.now.Add(11 * time.Hour) }
	if ms := f.day(); len(ms) != 0 || len(*calls) != 0 {
		t.Errorf("messages = %+v, %d calls", ms, len(*calls))
	}
}

func TestQuietHoursAreThoseOfTheDaysZone(t *testing.T) {
	f, calls := byDay(t)
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	york, _ := time.LoadLocation("America/New_York")
	f.k.Zone = func() *time.Location { return tokyo }
	f.now = time.Date(2026, 12, 30, 12, 0, 0, 0, tokyo)
	f.day()
	f.now = time.Date(2026, 12, 30, 23, 0, 0, 0, tokyo)
	f.k.Zone = func() *time.Location { return york }
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
	if f.day(); len(*calls) != 0 {
		t.Error("it spoke in the night of the day that has begun")
	}
	if b, _ := f.k.dayBook(); b.Used != 0 || len(b.Told) != 0 {
		t.Errorf("claimed at night: %+v", b)
	}
}

func TestWhatFailedOnceIsTriedAgainWithoutASecondCall(t *testing.T) {
	f, calls := byDay(t)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
	ask := f.ask
	f.ask = func(ctx context.Context, to chatx.Destination, a, b, c string) (string, error) {
		f.fail = errors.New("too slow")
		return ask(ctx, to, a, b, c)
	}
	if err := f.k.Day(context.Background()); err == nil {
		t.Fatal("no error")
	}
	f.fail, f.unnotified = nil, errors.New("no room")
	if err := f.k.Day(context.Background()); err == nil {
		t.Fatal("no error")
	}
	ms := f.day()
	if len(ms) != 1 || ms[0].Said == nil || len(*calls) != 1 || len(f.noticed) != 1 || f.noticed[0] != ms[0].ID {
		t.Errorf("messages = %+v, %d calls, notified = %v", ms, len(*calls), f.noticed)
	}
	// A phone gets it only before the quiet hours begin.
	if h := f.until.In(f.now.Location()).Hour(); f.until.IsZero() || h != defaultQuiet.From || !f.until.After(f.now) {
		t.Errorf("push deadline = %s at %s", f.until, f.now)
	}
	if f.day(); len(f.noticed) != 1 {
		t.Errorf("notified = %v", f.noticed)
	}
}

// A line of a thread tells of its first work. What its session does later is news.
func TestAThreadSilencesOnlyWhatItsLineTells(t *testing.T) {
	x := assistfacts.Fact{Key: "session:s", Version: "v", Kind: "session", Sessions: []assistfacts.SessionRef{{Name: "s"}}, EndedAt: "t2"}
	f, _ := byDay(t)
	for name, c := range map[string]struct {
		th   Thread
		want bool
	}{
		"while it runs":       {Thread{Session: "s", State: ThreadRunning}, true},
		"the end it told of":  {Thread{Session: "s", State: ThreadEnded, EndedAt: "t2"}, true},
		"a later turn":        {Thread{Session: "s", State: ThreadEnded, EndedAt: "t1"}, false},
		"an end without time": {Thread{Session: "s", State: ThreadEnded}, false},
		"the wait it told of": {Thread{Session: "s", State: ThreadEnded, EndedAt: "t1", Waits: "v"}, true},
		"another session":     {Thread{Session: "o", State: ThreadRunning}, false},
		"a session that went": {Thread{Session: "s", State: ThreadRunning, Gone: true}, false},
	} {
		if got := f.k.attended(x, []Thread{c.th}); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	x.EndedAt = "" // a question
	if f.k.attended(x, []Thread{{Session: "s", State: ThreadEnded}}) {
		t.Error("a question after an end without time")
	}
}

func TestClaimsThatAreOverGoFirst(t *testing.T) {
	f, _ := byDay(t)
	d, _ := f.k.dayBook()
	for i := range maxDayEvents + 1 {
		d.Told = append(d.Told, fmt.Sprintf("k%d\nv", i))
	}
	f.k.Over = func(key, version string) bool { return key != "k0" && version == "v" }
	if err := f.k.saveDayBook(d); err != nil {
		t.Fatal(err)
	}
	if d, _ = f.k.dayBook(); len(d.Told) != 1 || d.Told[0] != "k0\nv" {
		t.Errorf("%d are left", len(d.Told))
	}
}

func TestWhatHasANotificationOfItsOwn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	x := func(kind, provider string) Fact { return Fact{Fact: assistfacts.Fact{Kind: kind, Provider: provider}} }
	for _, c := range []struct {
		f      Fact
		reason string
		want   bool
	}{
		{x("sign_in", "aws"), "sign_in_again", true}, {x("sign_in", "gcp"), "sign_in_again", true}, {x("sign_in", "mcp"), "sign_in_again", false},
		{x("session", ""), "question", true}, {x("session", ""), "blocked", false}, {x("pull_request", "github"), "ready", true},
		{x("pull_request", "github"), "conflict", false}, {x("pull_request", "github"), "checks_failed", false},
	} {
		if got := notified(c.f, c.reason); got != c.want {
			t.Errorf("%s %s %s: %v", c.f.Kind, c.f.Provider, c.reason, got)
		}
	}
}

// The facts know when they first saw a thing. What stood at the first look after a beginning can be old.
func TestWhatStoodWhenItBeganIsNoNews(t *testing.T) {
	yes, no := true, false
	f, calls := byDay(t)
	f.change(VoiceChange{Off: &yes})
	f.now = f.now.Add(time.Hour)
	f.change(VoiceChange{Off: &no})
	f.now = f.now.Add(time.Minute)
	f.own.Facts = []assistfacts.Fact{f.happened("session", "turn_failed", "a", 0)}
	f.day()
	f.now = f.now.Add(10 * time.Minute)
	if ms := f.day(); len(ms) != 0 || len(*calls) != 0 {
		t.Errorf("messages = %+v", ms)
	}
	f.own.Facts = append(f.own.Facts, f.happened("session", "turn_failed", "b", 4*time.Minute))
	if ms := f.day(); len(ms) != 1 || keys(ms[0].Facts) != "session:b" {
		t.Errorf("messages = %+v", ms)
	}
}

func TestTheCallIsNotMadeForWhatChangedBeforeIt(t *testing.T) {
	for name, probe := range map[string]func(f *fixture){
		"opened":     func(f *fixture) { f.screen = "s-a" },
		"dealt with": func(f *fixture) { f.own.Facts = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			f.own.Facts = []assistfacts.Fact{f.happened("session", "turn_failed", "a", 4*time.Minute)}
			f.probe = func() { probe(f) }
			if ms := f.day(); len(ms) != 0 || len(*calls) != 0 {
				t.Errorf("messages = %+v, %d calls", ms, len(*calls))
			}
		})
	}
}

// A source that could not be read says nothing about its facts.
func TestAnUnreadableSourceKeepsTheMessageWaiting(t *testing.T) {
	for name, gap := range map[string]func(x assistfacts.Fact) []assistfacts.Fact{
		"missing": func(assistfacts.Fact) []assistfacts.Fact { return nil },
		"seen last": func(x assistfacts.Fact) []assistfacts.Fact {
			x.Seen = assistfacts.SeenLast
			return []assistfacts.Fact{x}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			f.over = false
			x := f.happened("pull_request", "checks_failed", "a", 4*time.Minute)
			f.own.Facts = []assistfacts.Fact{x}
			ask := f.ask
			f.ask = func(ctx context.Context, to chatx.Destination, a, b, c string) (string, error) {
				f.own.Facts = gap(x)
				return ask(ctx, to, a, b, c)
			}
			if ms := f.day(); len(ms) != 0 {
				t.Fatalf("messages = %+v", ms)
			}
			f.now = f.now.Add(2 * time.Minute)
			f.own.Facts = []assistfacts.Fact{x}
			if ms := f.day(); len(ms) != 1 || ms[0].Said == nil || len(*calls) != 1 {
				t.Errorf("messages = %+v, %d calls", ms, len(*calls))
			}
			f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "b", 4*time.Minute)}
			x = f.own.Facts[0]
			f.day()
			f.now = f.now.Add(unsureFor)
			if f.day(); f.k.draft != nil {
				t.Error("it waits for ever")
			}
		})
	}
}

// The claim is of the time it is made at, not of the start of a slow collection.
func TestTheClaimIsOfItsOwnTime(t *testing.T) {
	f, calls := byDay(t)
	f.change(VoiceChange{Quiet: &Quiet{From: 5, To: 5}})
	f.now = time.Date(2026, 12, 28, 23, 59, 0, 0, f.now.Location())
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
	collect, slow := f.k.Collect, func() { f.now = f.now.Add(2 * time.Minute) }
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		if slow != nil {
			slow()
			slow = nil
		}
		return collect(ctx, x)
	}
	f.day()
	if b, _ := f.k.dayBook(); b.Date != "2026-12-29" || b.Used != 1 || len(*calls) != 1 {
		t.Errorf("claims = %+v", b)
	}
	slow = func() { f.change(VoiceChange{Quiet: &Quiet{From: 0, To: 1}}) }
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "b", 4*time.Minute)}
	f.day()
	if b, _ := f.k.dayBook(); b.Used != 1 || len(b.Told) != 1 {
		t.Errorf("claimed in the quiet hours: %+v", b)
	}
}

func TestTheVoiceSaysWhatHoldsToday(t *testing.T) {
	f, _ := byDay(t)
	one := 1
	if v := f.change(VoiceChange{Limit: &one}); v.Limit != 1 || v.Today == nil || *v.Today != defaultLimit {
		t.Errorf("view = %+v", v)
	}
	f.now = f.now.AddDate(0, 0, 1)
	if v := f.change(VoiceChange{}); v.Today != nil {
		t.Errorf("today = %d", *v.Today)
	}
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
	id := f.day()[0].ID
	w := httptest.NewRecorder()
	if handleVoiceNow(w, httptest.NewRequest("GET", "/assistant/voice", nil), f.k); !strings.Contains(w.Body.String(), `"latest":"`+id+`"`) {
		t.Errorf("voice = %s", w.Body)
	}
}

// A view that reads again by itself writes no summary.
func TestALookWritesNoSummary(t *testing.T) {
	f, calls := speaking(t, aboutOne)
	v, err := f.k.Open(context.Background(), Handed{Refresh: lookPress, signed: true})
	if err != nil || len(v.Messages) != 0 || len(v.Facts) != 2 || f.extracts.Load() {
		t.Errorf("view = %+v, %v", v, err)
	}
	f.open()
	if f.last(); len(*calls) != 1 {
		t.Errorf("%d calls", len(*calls))
	}
}

func TestThePullRequestFeedbackTellsItsOwn(t *testing.T) {
	x := Fact{Fact: assistfacts.Fact{Kind: "pull_request"}}
	for _, on := range []bool{true, false} {
		feedback = func() bool { return on }
		if notified(x, "conflict") != on || notified(x, "checks_failed") != on || !notified(x, "ready") {
			t.Errorf("feedback %v", on)
		}
	}
	feedback = uiprefs.PRFeedback
}

func TestTheNightAfterTheFirstMessageIsToldInTheMorning(t *testing.T) {
	yes, no := true, false
	f, _ := byDay(t)
	f.change(VoiceChange{Off: &yes})
	f.now = time.Date(2026, 12, 28, 23, 0, 0, 0, f.now.Location())
	f.now = f.now.Add(100 * time.Millisecond)
	f.k.wake = make(chan struct{}, 1)
	f.change(VoiceChange{Off: &no})
	if len(f.k.wake) != 1 {
		t.Error("the first look is not taken at once")
	}
	f.change(VoiceChange{Off: &no}) // and never waits
	old := f.happened("pull_request", "checks_failed", "old", 0)
	during := f.happened("session", "turn_failed", "during", 0)
	during.EndedAt = f.now.UTC().Format(time.RFC3339) // which has no part of a second
	f.own.Facts = []assistfacts.Fact{old, during}
	f.now = f.now.Add(2 * time.Second)
	if ms := f.day(); len(ms) != 0 {
		t.Fatalf("it spoke at night: %+v", ms)
	}
	f.now = f.now.Add(2 * time.Hour)
	f.own.Facts = append(f.own.Facts, f.happened("sign_in", "sign_in_again", "night", 0))
	if ms := f.day(); len(ms) != 0 {
		t.Fatalf("it spoke at night: %+v", ms)
	}
	f.now = f.now.Add(8 * time.Hour)
	if ms := f.day(); len(ms) != 1 || ms[0].More+len(ms[0].Facts) != 2 || strings.Contains(keys(ms[0].Facts), "old") {
		t.Errorf("messages = %+v", ms)
	}
}

func TestTheRouteIsAskedAgainAfterTheCollection(t *testing.T) {
	for name, change := range map[string]func(f *fixture){
		"switched off":     func(f *fixture) { f.to = chatx.Destination{} },
		"no longer known":  func(f *fixture) { f.known = false },
		"as it was before": func(*fixture) {},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := byDay(t)
			f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "a", 4*time.Minute)}
			collect := f.k.Collect
			f.probe = func() {
				f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
					change(f)
					return collect(ctx, x)
				}
			}
			want := 0
			if name == "as it was before" {
				want = 1
			}
			if ms := f.day(); len(ms) != 1 || (ms[0].Said != nil) != (want == 1) || len(*calls) != want {
				t.Errorf("messages = %+v, %d calls", ms, len(*calls))
			}
		})
	}
}

// Facts that were collected before a pause say nothing of what stands when it ends.
func TestAPauseDuringTheCollection(t *testing.T) {
	yes, no := true, false
	f, _ := byDay(t)
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		f.k.Collect = collect
		own, err := collect(ctx, x)
		f.change(VoiceChange{Off: &yes})
		f.now = f.now.Add(time.Minute)
		f.change(VoiceChange{Off: &no})
		f.own.Facts = []assistfacts.Fact{f.happened("session", "turn_failed", "paused", 0)}
		return own, err
	}
	f.day()
	f.day()
	f.now = f.now.Add(10 * time.Minute)
	if ms := f.day(); len(ms) != 0 {
		t.Errorf("messages = %+v", ms)
	}
}
