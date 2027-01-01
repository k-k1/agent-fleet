package schedsrv

import (
	"testing"
	"time"
)

func TestBookAssistantWake(t *testing.T) {
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		name, now    string
		hour         int
		zone, last   string
		nextRun, day string
	}{
		{"today", "2027-01-01T20:00:00Z", 8, "Asia/Tokyo", "", "2027-01-01T23:00:00Z", "2027-01-02"},
		{"within the hour", "2027-01-02T08:59:00Z", 8, "UTC", "", "2027-01-02T08:00:00Z", "2027-01-02"},
		{"missed", "2027-01-02T09:00:00Z", 8, "UTC", "", "2027-01-03T08:00:00Z", "2027-01-03"},
		{"taken", "2027-01-02T07:00:00Z", 8, "UTC", "2027-01-02", "2027-01-03T08:00:00Z", "2027-01-03"},
		// The clock goes from 02:00 to 03:00: the first instant after the gap.
		{"skipped hour", "2027-03-28T00:00:00Z", 2, "Europe/Paris", "", "2027-03-28T01:00:00Z", "2027-03-28"},
		// The clock goes from 22:00 to 23:00 on the 27th and that hour lands on the 28th: no run for the 27th.
		{"into the next date", "2027-03-27T12:00:00Z", 23, "America/Nuuk", "", "2027-03-29T00:00:00Z", "2027-03-28"},
		{"no zone", "2027-01-02T07:00:00Z", 8, "", "", "", ""},
		{"bad zone", "2027-01-02T07:00:00Z", 8, "Nowhere/City", "", "", ""},
		{"bad hour", "2027-01-02T07:00:00Z", 24, "UTC", "", "", ""},
	} {
		if run, day := bookAssistantWake(at(c.now), c.hour, c.zone, c.last); run != c.nextRun || day != c.day {
			t.Errorf("%s: %q %q, want %q %q", c.name, run, day, c.nextRun, c.day)
		}
	}
}
