package main

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
)

// The reaper and the forecast must read one predicate (docs/log/75 decision 11): a row is a
// holder on the screen exactly when agentsession.ActivityOf says it holds.
func TestForecastAgreesWithReaperOnLapse(t *testing.T) {
	now := time.Now()
	h3 := int((3 * time.Hour) / time.Second)
	for _, s := range []agentsession.Session{
		{Name: "a", Alive: true, State: agentsession.StateWorking, ProgressAgeSec: 300},
		{Name: "a", Alive: true, State: agentsession.StateWorking, ProgressAgeSec: h3},
		{Name: "a", Alive: true, State: agentsession.StateCompacting, ProgressAgeSec: h3},
		{Name: "a", Alive: true, State: agentsession.StateWorking},
		{Name: "a", Alive: true, State: agentsession.StateWorking, BackgroundBusy: true, ProgressAgeSec: h3},
		{Name: "a", Alive: true, State: agentsession.StateWorking, KeepAwakeUntil: now.Add(time.Hour).Format(time.RFC3339), ProgressAgeSec: h3},
		{Name: "a", Alive: true, State: agentsession.StateIdle, ProgressAgeSec: h3},
	} {
		holds := agentsession.HoldsWorkspace(s, 0)
		shown := len(holdersOf([]agentsession.Session{s}, false, now, 0, 0, 0)) > 0
		if holds != shown {
			t.Errorf("%+v: reaper holds=%v but forecast shows a holder=%v", s, holds, shown)
		}
	}
}

// The forecast's working holder carries when the state began and when the hold lapses (#1819).
func TestWorkingHolderSinceAndLapse(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	h := holdersOf([]agentsession.Session{{
		Name: "s1", Alive: true, State: agentsession.StateWorking,
		StateSince: "2026-10-06T15:00:00Z", ProgressAt: "2020-01-01T00:00:00Z", ProgressAgeSec: 20 * 60,
	}}, false, now, 0, 0, 0)
	if len(h) != 1 || h[0].Since != "2026-10-06T15:00:00Z" {
		t.Fatalf("holders = %+v, want the Agent's since", h)
	}
	// 1h bound minus the 20 min age, on the CP clock (the skewed progressAt string is not used).
	if want := now.Add(40 * time.Minute).Format(time.RFC3339); h[0].LapseAt != want {
		t.Errorf("LapseAt = %q, want %q", h[0].LapseAt, want)
	}
	// An older Agent (no progress, no since) shows neither: the hold is unbounded for that row.
	h = holdersOf([]agentsession.Session{{Name: "s1", Alive: true, State: agentsession.StateWorking}}, false, now, 0, 0, 0)
	if len(h) != 1 || h[0].Since != "" || h[0].LapseAt != "" {
		t.Errorf("holders = %+v, want no since / lapseAt", h)
	}
}
