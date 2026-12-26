package cronspec

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load location %s: %v", name, err)
	}
	return loc
}

func TestNextCronBasic(t *testing.T) {
	utc := time.UTC
	cases := []struct {
		name  string
		spec  string
		after time.Time
		want  time.Time
	}{
		{
			name:  "daily 9am same day",
			spec:  "0 9 * * *",
			after: time.Date(2026, 7, 22, 6, 0, 0, 0, utc),
			want:  time.Date(2026, 7, 22, 9, 0, 0, 0, utc),
		},
		{
			name:  "daily 9am rolls to next day when past",
			spec:  "0 9 * * *",
			after: time.Date(2026, 7, 22, 9, 0, 0, 0, utc), // strictly after => next day
			want:  time.Date(2026, 7, 23, 9, 0, 0, 0, utc),
		},
		{
			name:  "every 15 minutes step",
			spec:  "*/15 * * * *",
			after: time.Date(2026, 7, 22, 9, 7, 0, 0, utc),
			want:  time.Date(2026, 7, 22, 9, 15, 0, 0, utc),
		},
		{
			name:  "weekday range mon-fri 18:00 skips weekend",
			spec:  "0 18 * * 1-5",
			after: time.Date(2026, 7, 24, 19, 0, 0, 0, utc), // Fri 19:00 -> next is Mon
			want:  time.Date(2026, 7, 27, 18, 0, 0, 0, utc), // Mon
		},
		{
			name:  "day-of-month specific",
			spec:  "0 0 1 * *",
			after: time.Date(2026, 7, 22, 0, 0, 0, 0, utc),
			want:  time.Date(2026, 8, 1, 0, 0, 0, 0, utc),
		},
		{
			name:  "dom OR dow both restricted",
			spec:  "0 12 13 * 5", // noon on the 13th OR any Friday
			after: time.Date(2026, 7, 22, 0, 0, 0, 0, utc),
			want:  time.Date(2026, 7, 24, 12, 0, 0, 0, utc), // Fri the 24th comes before the 13th of Aug
		},
		{
			name:  "list of hours",
			spec:  "0 9,17 * * *",
			after: time.Date(2026, 7, 22, 10, 0, 0, 0, utc),
			want:  time.Date(2026, 7, 22, 17, 0, 0, 0, utc),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Next(tc.spec, tc.after, utc)
			if err != nil {
				t.Fatalf("Next: %v", err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("got %s want %s", got.UTC().Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}
}

func TestNextCronTZ(t *testing.T) {
	tokyo := mustLoc(t, "Asia/Tokyo")
	// 09:00 JST daily. Reference is 06:00 UTC (=15:00 JST) so the next 09:00 JST is
	// the following calendar day, i.e. 2026-07-23 09:00 JST = 2026-07-23 00:00 UTC.
	got, err := Next("0 9 * * *", time.Date(2026, 7, 22, 6, 0, 0, 0, time.UTC), tokyo)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	want := time.Date(2026, 7, 23, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// TestNextCronDSTFallBack: on the fall-back day 01:30 local occurs twice; a daily
// 01:30 cron must fire only once, then advance to the next day.
func TestNextCronDSTFallBack(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	// US DST ends 2025-11-02: 02:00 EDT falls back to 01:00 EST.
	// Reference just before midnight local the night before.
	after := time.Date(2025, 11, 2, 0, 0, 0, 0, ny)
	first, err := Next("30 1 * * *", after, ny)
	if err != nil {
		t.Fatalf("Next first: %v", err)
	}
	// First 01:30 is EDT (UTC-4) => 05:30 UTC.
	if want := time.Date(2025, 11, 2, 5, 30, 0, 0, time.UTC); !first.Equal(want) {
		t.Fatalf("first fire got %s want %s", first.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
	// Advancing from the first fire must NOT return the second 01:30 (06:30 UTC, EST)
	// but jump to the next day's 01:30 EST (2025-11-03 06:30 UTC).
	next, err := Next("30 1 * * *", first, ny)
	if err != nil {
		t.Fatalf("Next next: %v", err)
	}
	if want := time.Date(2025, 11, 3, 6, 30, 0, 0, time.UTC); !next.Equal(want) {
		t.Fatalf("next fire got %s want %s (fall-back double fire not suppressed)", next.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// TestNextCronDSTSpringForward: on the spring-forward day 02:30 local does not exist;
// a daily 02:30 cron must skip that day and fire the next.
func TestNextCronDSTSpringForward(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	// US DST begins 2025-03-09: 02:00 EST springs to 03:00 EDT, so 02:30 is skipped.
	after := time.Date(2025, 3, 9, 0, 0, 0, 0, ny)
	got, err := Next("30 2 * * *", after, ny)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	// Next real 02:30 is 2025-03-10 02:30 EDT (UTC-4) => 06:30 UTC.
	if want := time.Date(2025, 3, 10, 6, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %s want %s (spring-forward gap not skipped)", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestParseCronErrors(t *testing.T) {
	bad := []string{
		"",            // empty
		"* * * *",     // 4 fields
		"* * * * * *", // 6 fields
		"60 * * * *",  // minute out of range
		"* 24 * * *",  // hour out of range
		"* * 0 * *",   // dom below 1
		"* * * 13 *",  // month out of range
		"*/0 * * * *", // zero step
		"5-1 * * * *", // inverted range
		"a * * * *",   // non-numeric
	}
	for _, spec := range bad {
		if _, err := Parse(spec); err == nil {
			t.Errorf("Parse(%q) = nil error, want error", spec)
		}
	}
}

// TestLeapDayCronResolves: a Feb-29-only cron must resolve to
// a real leap-day instant instead of being rejected (a 1-year search horizon wrongly
// failed it).
func TestLeapDayCronResolves(t *testing.T) {
	utc := time.UTC
	// From mid-2026 (a non-leap year), the next 29 Feb is 2028-02-29.
	after := time.Date(2026, 7, 22, 0, 0, 0, 0, utc)
	got, err := Next("0 0 29 2 *", after, utc)
	if err != nil {
		t.Fatalf("leap-day cron rejected (horizon too small?): %v", err)
	}
	want := time.Date(2028, 2, 29, 0, 0, 0, 0, utc)
	if !got.Equal(want) {
		t.Fatalf("got %s want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}
