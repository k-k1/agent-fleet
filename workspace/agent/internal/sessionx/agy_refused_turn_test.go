package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// refusedAgyRun is an agy session whose newest turn the quota refused, the refusal recorded in its
// conversation. The previous turn ended cleanly.
func refusedAgyRun(t *testing.T, name, delivery string) (session.Meta, string, func(steps [][2]int, endIdx int)) {
	t.Helper()
	m, sid, add := agyIdentityFixture(t, name)
	m.QueueDelivery = delivery
	session.WriteMeta(m)
	add([][2]int{{0, 14}, {1, 15}}, 1)
	status.ArmFirstTurn(sid, true)
	status.MarkFirstTurnDelivering(sid, "")
	markSessionWorkingFrom(m.Name, captureTurnMark(m.Name))
	add([][2]int{{2, 14}, {3, 17}}, 3)
	setAgyQuotaErrorPayload(t, m, 3)
	return m, sid, add
}

// The three readers tell one refused turn the same way, whoever sees it first: failed, with the
// reason, while a queue run goes on waiting. The run is not told as failed, nor its first turn.
func TestAgyRefusedTurnIsReportedAsFailed(t *testing.T) {
	const reason = "Individual quota reached. Resets in 1h39m46s."
	for _, tc := range []struct {
		name, delivery string
		listFirst      bool
	}{
		{"session, chip first", "", false},
		{"session, list first", "", true},
		{"queue run, chip first", "d1", false},
		{"queue run, list first", "d1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, sid, _ := refusedAgyRun(t, "agy_refused", tc.delivery)
			agyFakePane(t, agyQuotaFrame)
			type told struct{ state, text, at string }
			got := make(chan told, 4)
			agents.SetStateNotifierWithTurnEnd(func(sid, prev, state, text, at string) {
				RecordSessionNotificationWithTurnEnd(sid, prev, state, text, at)
				got <- told{state, text, at}
			})
			t.Cleanup(func() { agents.SetStateNotifier(nil) })

			if tc.listFirst {
				wireSession(m, true)
				if at, why := status.LatestTurnEnd(sid); at == "" || why != status.TurnEndReasonFailed {
					t.Fatalf("the list recorded end %q, reason %q", at, why)
				}
				if st, _ := status.Read(sid); st.State != "working" {
					t.Fatalf("the list consumed the notification gate: %+v", st)
				}
			}
			DriveState(m, true, true)
			var n told
			select {
			case n = <-got:
			case <-time.After(3 * time.Second):
				t.Fatal("not notified")
			}
			if n.state != agents.StateFailed || n.text != reason || n.at == "" {
				t.Fatalf("notified %+v", n)
			}
			if at, why := status.LatestTurnEnd(sid); at != n.at || why != status.TurnEndReasonFailed {
				t.Fatalf("settled end %q, reason %q; notified %q", at, why, n.at)
			}
			events := notice.List()
			if len(events) != 1 || events[0].Kind != "answer-ready" || events[0].Payload["body"] != reason {
				t.Fatalf("notices %+v", events)
			}
			s := wireSession(m, true)
			if s.LastTurnEndAt != n.at || s.LastTurnEndReason != "" {
				t.Errorf("row: end %q, reason %q; want %q and no reason for the queue", s.LastTurnEndAt, s.LastTurnEndReason, n.at)
			}
			if tc.delivery != "" && s.State != agents.StateLimited {
				t.Errorf("queue run reads %q", s.State)
			}
			if ft, ok := status.ReadFirstTurn(sid); !ok || ft.Outcome != "" {
				t.Errorf("first turn %+v (%v), want no outcome", ft, ok)
			}
			DriveState(m, true, true)
			select {
			case n = <-got:
				t.Errorf("notified again: %+v", n)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

// A refused queue run whose pane does not show the banner is held for as long as a resume can still
// come, and is closed as failed (idle with the reason) after that. The chip reads what the list does.
func TestAgyRefusedQueueRunWaitsWithoutTheBanner(t *testing.T) {
	now := time.Now()
	at := now.Format(time.RFC3339)
	booked := now.Add(time.Hour).Format(time.RFC3339)
	for _, tc := range []struct {
		name     string
		episode  *rateLimitState
		late     bool // past refusedRunGrace
		newer    bool // the session went on after the refusal
		want     string
		resumeAt string
		failed   bool
	}{
		{name: "just refused, no episode yet", want: agents.StateLimited},
		{name: "resume booked", episode: &rateLimitState{At: at, ResumeAt: booked, ScheduleID: "sch_x"}, late: true, want: agents.StateLimited, resumeAt: booked},
		{name: "no episode was opened", late: true, want: "idle", failed: true},
		{name: "resume did not land", episode: &rateLimitState{At: at, ResumeAt: at, Unlanded: at}, late: true, want: "idle", failed: true},
		{name: "went on after the refusal", newer: true, want: "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, add := refusedAgyRun(t, "agy_refused_nobanner", "d1")
			agyFakePane(t, "")
			DriveState(m, true, true) // settles the refused turn
			if tc.episode != nil {
				if err := RateLimitStates.Write(m.Name, *tc.episode); err != nil {
					t.Fatal(err)
				}
			}
			if tc.late {
				old := refusedRunGrace
				refusedRunGrace = 0
				defer func() { refusedRunGrace = old }()
			}
			if tc.newer {
				add([][2]int{{4, 15}}, 4)
			}
			s := wireSession(m, true)
			reason := ""
			if tc.failed {
				reason = status.TurnEndReasonFailed
			}
			if s.State != tc.want || s.RateLimitResumeAt != tc.resumeAt || s.LastTurnEndReason != reason || s.LastTurnEndAt == "" {
				t.Errorf("row: state %q, resume %q, end %q, reason %q", s.State, s.RateLimitResumeAt, s.LastTurnEndAt, s.LastTurnEndReason)
			}
			if got := DriveState(m, true, true); got != tc.want {
				t.Errorf("DriveState = %q, want %q", got, tc.want)
			}
		})
	}
}

// A refused run whose session is not running is held while the row names its limit, and closed as
// failed when it names none: the queue takes the reason of a stopped row at its word.
func TestAgyRefusedQueueRunStopped(t *testing.T) {
	m, _, _ := refusedAgyRun(t, "agy_refused_dead", "d1")
	agyFakePane(t, agyQuotaFrame)
	DriveState(m, true, true)
	now := time.Now()
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_x",
	}); err != nil {
		t.Fatal(err)
	}
	if s := wireSession(m, false); s.StoppedLimit != agents.StateLimited || s.LastTurnEndReason != "" || s.LastTurnEndAt == "" {
		t.Errorf("waiting: limit %q, end %q, reason %q", s.StoppedLimit, s.LastTurnEndAt, s.LastTurnEndReason)
	}
	RateLimitStates.Remove(m.Name)
	if s := wireSession(m, false); s.StoppedLimit != "" || s.LastTurnEndReason != status.TurnEndReasonFailed {
		t.Errorf("nothing to wait for: limit %q, reason %q", s.StoppedLimit, s.LastTurnEndReason)
	}
}
