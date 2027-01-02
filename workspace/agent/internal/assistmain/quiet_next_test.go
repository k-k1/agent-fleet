package assistmain

import (
	"testing"
	"time"
)

func TestQuietNext(t *testing.T) {
	at := func(d, h int) time.Time { return time.Date(2027, 1, d, h, 30, 0, 0, time.UTC) }
	start := func(d, h int) time.Time { return time.Date(2027, 1, d, h, 0, 0, 0, time.UTC) }
	v := Voice{} // the default, 22 to 8
	for now, want := range map[time.Time]time.Time{at(2, 21): start(2, 22), at(2, 9): start(2, 22), at(2, 23): at(2, 23), at(2, 3): at(2, 3)} {
		if got := v.quietNext(now); !got.Equal(want) {
			t.Errorf("at %s: %s want %s", now, got, want)
		}
	}
	v.day.Quiet = &Quiet{From: 0, To: 6}
	if got := v.quietNext(at(2, 21)); !got.Equal(start(3, 0)) {
		t.Errorf("past midnight: %s", got)
	}
	v.day.Quiet = &Quiet{From: 9, To: 9}
	if got := v.quietNext(at(2, 21)); !got.IsZero() {
		t.Errorf("no quiet hours: %s", got)
	}
}
