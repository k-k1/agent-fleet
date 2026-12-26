package agentsession

import (
	"testing"
	"time"
)

// A busy row whose progress age exceeds the bound stops holding the Workspace (#1818). The pin
// and BackgroundBusy are decided before it; an absent age keeps today's hold.
func TestBusyProgressLapse(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	age := func(d time.Duration) int { return int(d / time.Second) }
	future := now.Add(time.Hour).Format(time.RFC3339)
	cases := []struct {
		name string
		in   Session
		want Activity
	}{
		{"fresh progress holds", Session{Alive: true, State: StateWorking, ProgressAgeSec: age(5 * time.Minute)}, ActivityMachineBusy},
		{"exactly the bound holds", Session{Alive: true, State: StateWorking, ProgressAgeSec: age(BusyProgressLapse)}, ActivityMachineBusy},
		{"stale working lapses to unknown", Session{Alive: true, State: StateWorking, ProgressAgeSec: age(BusyProgressLapse) + 1}, ActivityUnknown},
		{"stale compacting lapses too", Session{Alive: true, State: StateCompacting, ProgressAgeSec: age(21 * time.Hour)}, ActivityUnknown},
		{"absent holds (older Agent, or signals not observable)", Session{Alive: true, State: StateWorking}, ActivityMachineBusy},
		// The Workspace's clock may be hours off the CP's: only the Agent-computed age counts,
		// so a stamp that looks ancient against this clock but has age 0 still holds.
		{"a skewed progressAt string is not compared with the CP clock", Session{Alive: true, State: StateWorking, ProgressAt: "2020-01-01T00:00:00Z"}, ActivityMachineBusy},
		{"stale but background work still holds", Session{Alive: true, State: StateWorking, BackgroundBusy: true, ProgressAgeSec: age(21 * time.Hour)}, ActivityMachineBusy},
		{"stale but pinned still holds", Session{Alive: true, State: StateWorking, KeepAwakeUntil: future, ProgressAgeSec: age(21 * time.Hour)}, ActivityMachineBusy},
		{"a stale age on an idle row changes nothing", Session{Alive: true, State: StateIdle, ProgressAgeSec: age(21 * time.Hour)}, ActivityIdleWait},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ActivityAt(c.in, now, 0); got != c.want {
				t.Errorf("sessionActivityAt = %v, want %v", got, c.want)
			}
			// The lapsed row is neither a holder nor foldable (tier 2 may stop the
			// Workspace; tier 1 does not touch what it cannot understand).
			if c.want == ActivityUnknown && Tier1Reapable(c.in, 0) {
				t.Error("a lapsed row became foldable by tier 1")
			}
		})
	}
}
