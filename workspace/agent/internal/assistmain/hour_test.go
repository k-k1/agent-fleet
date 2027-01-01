package assistmain

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
)

func hourOf(h int) VoiceChange { return VoiceChange{Hour: &h} }

func (f *fixture) at(hour, minute int) {
	f.now = time.Date(f.now.Year(), f.now.Month(), f.now.Day(), hour, minute, 0, 0, f.now.Location())
}

func TestTheMemberChoosesTheHourOfTheSummary(t *testing.T) {
	f, calls := atEight(t)
	if v := f.change(hourOf(11)); v.Hour != 11 {
		t.Fatalf("voice = %+v", v)
	}
	if ms := f.morning(); len(ms) != 0 {
		t.Fatalf("written at 08:01: %+v", ms)
	}
	if v := f.open(); len(v.Messages) != 1 || len(*calls) != 0 {
		t.Fatalf("the view wrote before the hour: %+v", v.Messages)
	}
	f.at(11, 1)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "night", 5*time.Hour)}
	if ms := f.morning(); len(ms) != 1 || ms[0].Kind != KindSummary || len(*calls) != 1 {
		t.Fatalf("messages = %+v", ms)
	}
}

// The date has its summary, whatever the hour is moved to afterwards.
func TestAChangedHourWritesNoSecondSummary(t *testing.T) {
	for name, hours := range map[string]struct{ then, look int }{"later": {14, 14}, "earlier": {6, 8}} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			f.morning()
			f.change(hourOf(hours.then))
			f.k = f.keeper(f.k.Path()) // a restarted Agent
			f.at(hours.look, 2)
			ms := f.morning()
			f.open()
			f.k.writes.Wait()
			if rec, _ := f.k.load(); len(ms) != 1 || len(rec.Messages) != 2 || len(*calls) != 1 {
				t.Errorf("messages = %+v", rec.Messages)
			}
		})
	}
}

func TestAnHourMovedLaterDuringTheCollectionWritesNothing(t *testing.T) {
	f, calls := atEight(t)
	_ = os.Remove(f.k.Path()) // with no summary at all, opening the view writes one at any hour
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		f.change(hourOf(11))
		return collect(ctx, x)
	}
	if err := f.k.Morning(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.k.writes.Wait()
	if rec, _ := f.k.load(); len(rec.Messages) != 0 || len(*calls) != 0 {
		t.Errorf("messages = %+v", rec.Messages)
	}
}

func TestAnHourMovedEarlierDuringTheCollectionWritesNothing(t *testing.T) {
	f, calls := atEight(t)
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		f.change(hourOf(6))
		return collect(ctx, x)
	}
	if ms := f.morning(); len(ms) != 0 || len(*calls) != 0 {
		t.Errorf("messages = %+v", ms)
	}
}

func TestARunThatCrossesMidnightKeepsItsDate(t *testing.T) {
	f, calls := atEight(t)
	f.change(hourOf(23))
	f.at(23, 59)
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "night", 5*time.Hour)}
	pull := f.k.FromCP
	f.k.FromCP = func(ctx context.Context) (Handed, error) {
		f.now = f.now.Add(70 * time.Second)
		return pull(ctx)
	}
	if ms := f.morning(); len(ms) != 1 || ms[0].Day != "2026-12-29" || len(*calls) != 1 {
		t.Errorf("messages = %+v", ms)
	}
}

// A settings file of the hour that cannot be read costs the hour alone.
func TestAnUnreadableHourLeavesTheOtherSettings(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"not JSON":    func(p string) error { return os.WriteFile(p, []byte("{"), 0o600) },
		"a directory": func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := byDay(t)
			if err := spoil(f.k.summaryVoicePath()); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			if handleVoiceNow(rec, httptest.NewRequest("GET", "/assistant/voice", nil), f.k); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hour":8`) {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "v1", 4*time.Minute)}
			if ms := f.day(); len(ms) == 0 || ms[len(ms)-1].Kind != KindDay {
				t.Errorf("messages = %+v", ms)
			}
			off := true
			if v := f.change(VoiceChange{Off: &off}); !v.Off {
				t.Errorf("voice = %+v", v)
			}
			if _, err := f.k.SetVoice(hourOf(9)); (err != nil) != (name == "a directory") {
				t.Errorf("saving the hour: %v", err)
			}
		})
	}
}

func TestTheHourComesAlone(t *testing.T) {
	off, h := true, 6
	if (VoiceChange{Hour: &h, Off: &off}).whole() || (VoiceChange{Hour: &h, Terms: dayTerms}).whole() {
		t.Error("a change of two files is taken")
	}
	if !hourOf(6).whole() || !(VoiceChange{Seen: &home, Terms: dayTerms}).whole() {
		t.Error("a change that was allowed is refused")
	}
}

// On 2027-04-04 Chatham reads 03:00 at 13:15 UTC and goes back from 03:45 to 02:45.
func TestAClockSetBackAfterTheHourStillHasItsSummary(t *testing.T) {
	zone, err := time.LoadLocation("Pacific/Chatham")
	if err != nil {
		t.Fatal(err)
	}
	for name, view := range map[string]bool{"the morning run": false, "the view": true} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			f.change(hourOf(3))
			f.now = time.Date(2027, 4, 3, 14, 5, 0, 0, time.UTC).In(zone) // 02:50, the second time
			if view {
				f.open()
				f.k.writes.Wait()
			}
			ms := f.morning()
			if len(ms) != 1 || ms[0].Day != "2027-04-04" || len(*calls) != 1 {
				t.Fatalf("messages = %+v", ms)
			}
			f.now = f.now.Add(15 * time.Minute) // 03:05, the second time
			f.open()
			if ms := f.morning(); len(ms) != 1 || len(*calls) != 1 {
				t.Errorf("written again: %+v", ms)
			}
		})
	}
}

// On 2027-03-27 Nuuk goes from 22:59 to the next day, so that date never reads 23:00.
func TestAnHourTheDateNeverReadsIsNotMadeUp(t *testing.T) {
	zone, err := time.LoadLocation("America/Nuuk")
	if err != nil {
		t.Fatal(err)
	}
	f, calls := atEight(t)
	f.change(hourOf(23))
	for _, at := range []time.Time{time.Date(2027, 3, 27, 22, 59, 0, 0, zone), time.Date(2027, 3, 28, 0, 1, 0, 0, zone)} {
		f.now = at
		if ms := f.morning(); len(ms) != 0 || len(*calls) != 0 {
			t.Errorf("at %s: %+v", at, ms)
		}
	}
}

func TestTheHourOutlivesWhatElseIsSaved(t *testing.T) {
	f, _ := byDay(t)
	if v := f.change(VoiceChange{}); v.Hour != 8 {
		t.Fatalf("default = %d", v.Hour)
	}
	f.change(hourOf(0))
	off := true
	f.change(VoiceChange{Off: &off}) // rewrites the two other files, as an Agent without the hour does
	if v := f.change(VoiceChange{}); v.Hour != 0 {
		t.Errorf("hour = %d", v.Hour)
	}
	for _, h := range []int{-1, 24} {
		if hourOf(h).whole() {
			t.Errorf("%d is taken", h)
		}
	}
}

func TestSummaryStartWhereTheClockChanges(t *testing.T) {
	for name, c := range map[string]struct {
		zone       string
		month, day int
		hour       int
		want       string // UTC
	}{
		"an ordinary day":       {"America/New_York", 3, 13, 2, "03-13 07:00"},
		"the skipped hour":      {"America/New_York", 3, 14, 2, "03-14 07:00"},
		"a gap of two hours":    {"Antarctica/Troll", 3, 28, 2, "03-28 01:00"},
		"skipped midnight":      {"America/Santiago", 9, 5, 0, "09-05 04:00"},
		"the first of two":      {"Europe/Paris", 10, 31, 2, "10-31 00:00"},
		"after the hour twice":  {"Europe/Paris", 10, 31, 3, "10-31 02:00"},
		"into the next date":    {"America/Nuuk", 3, 27, 23, "03-28 01:00"},
		"east of the date line": {"Pacific/Kiritimati", 3, 13, 0, "03-12 10:00"},
	} {
		zone, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2027, time.Month(c.month), c.day, 12, 0, 0, 0, zone)
		if got := summaryStart(at, c.hour).UTC().Format("01-02 15:04"); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
