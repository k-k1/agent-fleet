package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const agyIdleFrame = "done\n─────\n> \n─────\n? for shortcuts      Gemini · high\n"

// The chat / mirror chip (DriveState) and the list (wireSession) read one session the same way at
// its quota, with an episode and, for a queue run, before the sweep opened one. The turn's end is
// still settled by the poll that reads it.
func TestDriveStateAgyAgreesWithTheListAtTheQuota(t *testing.T) {
	for _, tc := range []struct {
		name, frame, delivery string
		episode               bool
		want                  string
	}{
		{"episode", agyQuotaFrame, "", true, agents.StateLimited},
		{"queue run before the sweep", agyQuotaFrame, "d1", false, agents.StateLimited},
		{"episode, banner gone", agyIdleFrame, "", true, "idle"},
		{"no episode, not a queue run", agyQuotaFrame, "", false, "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, sid, add := agyIdentityFixture(t, "agy_quota_chip")
			m.QueueDelivery = tc.delivery
			session.WriteMeta(m)
			add([][2]int{{0, 14}, {1, 15}}, 1)
			markSessionWorkingFrom(m.Name, captureTurnMark(m.Name))
			add([][2]int{{2, 14}, {3, 17}}, 3)
			setAgyQuotaErrorPayload(t, m, 3)
			if tc.episode {
				now := time.Now()
				if err := RateLimitStates.Write(m.Name, rateLimitState{
					At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_x",
				}); err != nil {
					t.Fatal(err)
				}
			}
			agyFakePane(t, tc.frame)
			if got := DriveState(m, true, true); got != tc.want {
				t.Errorf("DriveState = %q, want %q", got, tc.want)
			}
			if got := wireSession(m, true).State; got != tc.want {
				t.Errorf("wireSession = %q, want %q", got, tc.want)
			}
			if st, _ := status.Read(sid); st.State != "idle" || !st.TurnEnd {
				t.Errorf("the turn's end was not settled: %+v", st)
			}
		})
	}
}

// A stopped agy session has no pane, so its row names the limit and the booked reset from the
// conversation's own refusal step, and only while that is the newest step.
func TestWireSessionStoppedAgyNamesItsLimit(t *testing.T) {
	m, _, add := agyIdentityFixture(t, "agy_quota_stopped")
	add([][2]int{{0, 14}, {1, 17}}, 1)
	setAgyQuotaErrorPayload(t, m, 1)
	wireSession(m, true) // a live poll adopts the conversation, as it does before any stop
	now := time.Now()
	resume := now.Add(time.Hour).Format(time.RFC3339)
	if err := RateLimitStates.Write(m.Name, rateLimitState{At: now.Format(time.RFC3339), ResumeAt: resume, ScheduleID: "sch_x"}); err != nil {
		t.Fatal(err)
	}
	if s := wireSession(m, false); s.StoppedLimit != agents.StateLimited || s.RateLimitResumeAt != resume || s.Alive || s.State != "" {
		t.Errorf("stopped row: limit %q, resume %q, alive %t, state %q", s.StoppedLimit, s.RateLimitResumeAt, s.Alive, s.State)
	}
	add([][2]int{{2, 14}, {3, 15}}, 3)
	if s := wireSession(m, false); s.StoppedLimit != "" || s.RateLimitResumeAt != "" {
		t.Errorf("after a newer turn: limit %q, resume %q; want none", s.StoppedLimit, s.RateLimitResumeAt)
	}
}

// A session that completed a newer turn and was stopped before the sweep saw it must not be woken
// at the reset to continue that finished work. Any other newer turn keeps the booking.
func TestRateLimitStoppedAgyDropsABookingItMovedPast(t *testing.T) {
	for _, tc := range []struct {
		name                string
		steps               [][2]int
		end, executorStatus int
		alive, dropped      bool
	}{
		{"completed", [][2]int{{2, 14}, {3, 15}}, 3, 4, false, true},
		{"nothing newer", nil, -1, 0, false, false},
		{"refused again", [][2]int{{2, 14}, {3, 17}}, 3, 4, false, false},
		{"interrupted", [][2]int{{2, 14}, {3, 15}}, 3, 2, false, false},
		{"completed, but alive with no readable pane", [][2]int{{2, 14}, {3, 15}}, 3, 4, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRateLimitFixture(t)
			m, _, add := agyIdentityFixtureWithExecutorStatus(t, "agy_stopped_moved")
			agyFakePane(t, "")
			add([][2]int{{0, 14}, {1, 17}}, 1, 4)
			setAgyQuotaErrorPayload(t, m, 1)
			mark, ok := liveStateTraits(m.Kind).TurnMark(m)
			if !ok {
				t.Fatal("no baseline step")
			}
			now := time.Now()
			st := rateLimitState{
				At: now.Add(-time.Minute).Format(time.RFC3339), OpenedAt: now.Add(-time.Minute).Format(time.RFC3339Nano),
				OpenedMark: mark, ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_x",
			}
			if err := RateLimitStates.Write(m.Name, st); err != nil {
				t.Fatal(err)
			}
			if tc.steps != nil {
				add(tc.steps, tc.end, tc.executorStatus)
			}
			rateLimitFollowUp(m, st, now, tc.alive)
			_, has := RateLimitStates.Read(m.Name)
			if dropped := len(f.deleted) == 1 && !has; dropped != tc.dropped || (!tc.dropped && (len(f.deleted) != 0 || !has)) {
				t.Errorf("deleted %v, episode kept %v; want dropped %v", f.deleted, has, tc.dropped)
			}
		})
	}
}
