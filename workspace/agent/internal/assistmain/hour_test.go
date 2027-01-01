package assistmain

import (
	"context"
	"os"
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

func TestSummaryStartWhereSummerTimeSkipsTheHour(t *testing.T) {
	for name, c := range map[string]struct {
		zone       string
		month, day int
		hour       int
		want       string
	}{
		"an ordinary day":   {"America/New_York", 3, 13, 2, "02:00"},
		"the skipped hour":  {"America/New_York", 3, 14, 2, "03:00"},
		"skipped midnight":  {"America/Santiago", 9, 5, 0, "01:00"},
		"the repeated hour": {"America/New_York", 11, 7, 1, "01:00"},
	} {
		zone, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2027, time.Month(c.month), c.day, 12, 0, 0, 0, zone)
		got := summaryStart(at, c.hour)
		if got.Day() != c.day || got.Format("15:04") != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
