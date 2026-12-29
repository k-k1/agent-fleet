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
			agents.SetStateNotifierWithTurnEnd(func(sid, prev, state, text string, end agents.TurnEnd) {
				RecordSessionNotificationWithTurnEnd(sid, prev, state, text, end)
				got <- told{state, text, end.At}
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

// refusedRunRead is one poll of a refused queue run: what the list row tells the queue.
type refusedRunRead struct{ state, resumeAt, reason string }

func readRefusedRun(m session.Meta) refusedRunRead {
	s := wireSession(m, true)
	return refusedRunRead{s.State, s.RateLimitResumeAt, s.LastTurnEndReason}
}

// endRefusedRunGrace lets the count of a refused run that has begun run out.
func endRefusedRunGrace(t *testing.T) {
	t.Helper()
	old := refusedRunGrace
	refusedRunGrace = 0
	t.Cleanup(func() { refusedRunGrace = old })
}

// ageRefusedRun moves the start of a refused run's count back by d, to put it past the grace with no
// sleep. One read of a row looks at the clock more than once, so a grace short enough to sleep through
// can also run out inside the read that starts the count.
func ageRefusedRun(t *testing.T, name string, d time.Duration) {
	t.Helper()
	refusedRuns.Lock()
	defer refusedRuns.Unlock()
	r, ok := refusedRuns.m[name]
	if !ok {
		t.Fatalf("no count of a refused run for %s", name)
	}
	r.since = r.since.Add(-d)
	refusedRuns.m[name] = r
}

// A refused queue run whose pane does not show the banner is held while its resume is booked. With
// nothing booked it is held for refusedRunGrace and then told as failed (idle with the reason),
// which is what the queue closes it on. The chip reads what the list does.
func TestAgyRefusedQueueRunWaitsWithoutTheBanner(t *testing.T) {
	now := time.Now()
	at := now.Format(time.RFC3339)
	due := now.Add(-time.Minute).Format(time.RFC3339)
	booked := now.Add(time.Hour).Format(time.RFC3339)
	held := refusedRunRead{state: agents.StateLimited}
	failed := refusedRunRead{state: "idle", reason: status.TurnEndReasonFailed}
	for _, tc := range []struct {
		name        string
		episode     *rateLimitState
		first, last refusedRunRead // before and after the grace
	}{
		{"no episode", nil, held, failed},
		{"resume booked", &rateLimitState{At: at, ResumeAt: booked, ScheduleID: "sch_x"},
			refusedRunRead{state: agents.StateLimited, resumeAt: booked}, refusedRunRead{state: agents.StateLimited, resumeAt: booked}},
		{"auto-resume off", &rateLimitState{At: at}, held, failed},
		{"booking refused by the CP", &rateLimitState{At: at, ResumeAt: booked, ScheduleTries: maxRateLimitScheduleTries}, held, failed},
		{"resume did not land", &rateLimitState{At: at, ResumeAt: due, Unlanded: at}, held, failed},
		{"resume paused past its reset", &rateLimitState{At: at, ResumeAt: due, ScheduleID: "sch_x", Held: "sch_x", HeldPaused: true}, held, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, sid, _ := refusedAgyRun(t, "agy_refused_nobanner", "d1")
			agyFakePane(t, "")
			if tc.episode != nil {
				if err := RateLimitStates.Write(m.Name, *tc.episode); err != nil {
					t.Fatal(err)
				}
			}
			// The list alone, with the turn's end recorded but not settled.
			if got := readRefusedRun(m); got != tc.first {
				t.Errorf("first read %+v, want %+v", got, tc.first)
			}
			if st, _ := status.Read(sid); st.State != "working" {
				t.Fatalf("the list settled the turn: %+v", st)
			}
			if got := DriveState(m, true, true); got != tc.first.state {
				t.Errorf("DriveState = %q, want %q", got, tc.first.state)
			}
			endRefusedRunGrace(t)
			if got := readRefusedRun(m); got != tc.last {
				t.Errorf("after the grace %+v, want %+v", got, tc.last)
			}
			if got := DriveState(m, true, true); got != tc.last.state {
				t.Errorf("DriveState after the grace = %q, want %q", got, tc.last.state)
			}
		})
	}
}

// One failed read never closes a waiting run, however old its refusal is: every read that shows the
// limit starts the count again. The control is the same fault lasting past the grace.
func TestAgyRefusedQueueRunSurvivesOneFailedRead(t *testing.T) {
	m, _, _ := refusedAgyRun(t, "agy_refused_glitch", "d1")
	held := refusedRunRead{state: agents.StateLimited}
	// The count is process-wide and outlives the test: the control leaves it over.
	t.Cleanup(func() { forgetRefusedRun(m.Name) })
	for i := range 3 {
		agyFakePane(t, "")
		if got := readRefusedRun(m); got != held {
			t.Fatalf("round %d, pane not read: %+v", i, got)
		}
		ageRefusedRun(t, m.Name, refusedRunGrace)
		agyFakePane(t, agyQuotaFrame)
		if got := readRefusedRun(m); got != held {
			t.Fatalf("round %d, banner shown: %+v", i, got)
		}
	}
	agyFakePane(t, "")
	readRefusedRun(m)
	ageRefusedRun(t, m.Name, refusedRunGrace)
	if got := readRefusedRun(m); got.state != "idle" || got.reason != status.TurnEndReasonFailed {
		t.Fatalf("control: %+v", got)
	}
}

// A session that went on after the refusal is no failed run, and waits for no limit: with no new
// input the refusal is only no longer the newest step, and a resumed turn that finishes is an
// ordinary end.
func TestAgyRefusedQueueRunThatWentOn(t *testing.T) {
	m, sid, add := refusedAgyRun(t, "agy_refused_on", "d1")
	agyFakePane(t, "")
	if got := readRefusedRun(m); got.state != agents.StateLimited {
		t.Fatalf("control: %+v", got)
	}
	add([][2]int{{4, 15}}, 4)
	if got := readRefusedRun(m); got != (refusedRunRead{state: "idle"}) {
		t.Errorf("a step after the refusal, within the grace: %+v", got)
	}
	endRefusedRunGrace(t)
	if got := readRefusedRun(m); got != (refusedRunRead{state: "idle"}) {
		t.Errorf("a step after the refusal, past the grace: %+v", got)
	}
	markSessionWorkingFrom(m.Name, captureTurnMark(m.Name))
	add([][2]int{{5, 14}, {6, 15}}, 6)
	if got := readRefusedRun(m); got != (refusedRunRead{state: "idle"}) {
		t.Errorf("the resumed turn: %+v", got)
	}
	if end := status.LatestTurnEndExact(sid); end.At == "" || end.Reason != "" || end.Limit {
		t.Errorf("the resumed turn's end: %+v", end)
	}
	if ft, ok := status.ReadFirstTurn(sid); !ok || ft.Outcome != "" {
		t.Errorf("first turn %+v (%v), want no outcome", ft, ok)
	}
}

// A refused run whose session is not running is held while the row names its limit, and told as
// failed only once it has named none for refusedRunGrace: the queue takes the reason of a stopped
// row at its word, on one read.
func TestAgyRefusedQueueRunStopped(t *testing.T) {
	m, _, _ := refusedAgyRun(t, "agy_refused_dead", "d1")
	agyFakePane(t, agyQuotaFrame)
	DriveState(m, true, true)
	now := time.Now()
	at := now.Format(time.RFC3339)
	booked := rateLimitState{At: at, ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_x"}
	paused := rateLimitState{At: at, ResumeAt: now.Add(-time.Minute).Format(time.RFC3339), ScheduleID: "sch_x", Held: "sch_x", HeldPaused: true}
	read := func(what, limit, reason string) {
		t.Helper()
		if s := wireSession(m, false); s.StoppedLimit != limit || s.LastTurnEndReason != reason || s.LastTurnEndAt == "" {
			t.Errorf("%s: limit %q, end %q, reason %q", what, s.StoppedLimit, s.LastTurnEndAt, s.LastTurnEndReason)
		}
	}
	write := func(st rateLimitState) {
		t.Helper()
		if err := RateLimitStates.Write(m.Name, st); err != nil {
			t.Fatal(err)
		}
	}
	write(booked)
	read("booked", agents.StateLimited, "")
	RateLimitStates.Remove(m.Name)
	read("no episode read once", agents.StateLimited, "")
	write(booked)
	endRefusedRunGrace(t)
	read("booked, past the grace", agents.StateLimited, "")
	write(paused)
	read("paused past its reset", "", status.TurnEndReasonFailed)
	RateLimitStates.Remove(m.Name)
	read("no episode", "", status.TurnEndReasonFailed)
}
