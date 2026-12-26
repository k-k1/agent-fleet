package memosrv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// An Agent stamps a turn end either with its fraction (status.go's RFC3339Nano) or to the second
// (an older one). A fractional end is exact: the run's inputs end there. A whole second only says
// the turn ended somewhere in it, so the pin is the next one. What the run wrote ends with the
// second either way.
func TestMemoAnswerPinOfWholeAndFractionalStamps(t *testing.T) {
	second := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	next := second.Add(time.Second)
	for stamp, end := range map[string]time.Time{
		"2026-11-28T12:00:00Z":           next,
		"2026-11-28T21:00:00+09:00":      next,
		"2026-11-28T12:00:00.000000001Z": second.Add(time.Nanosecond),
		"2026-11-28T12:00:00.800Z":       second.Add(800 * time.Millisecond),
		"2026-11-28T21:00:00.800+09:00":  second.Add(800 * time.Millisecond),
		"2026-11-28T12:00:00.999999999Z": next.Add(-time.Nanosecond),
	} {
		d := store.MemoDelivery{CloseTurnGen: 3, HeldGen: 3, Outcome: store.DeliveryClean, CloseTurnEndAt: stamp}
		got, ok := memoAnswerPin(d)
		if !ok || !got.End.Equal(end) || !got.Past.Equal(next) {
			t.Errorf("stamp %q: pin = %+v (ok=%v), want end %v, past %v", stamp, got, ok, end, next)
		}
	}
}

// A person resumes in the second the run ended in: with the Agent's exact turn end their turn is a
// later one, both in the list and in the transcript read after a list that did not show it yet.
func TestMemoAnswerPinResumeInTheSecondOfTheEnd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start time.Duration // the listed turn start, from the end
		class string
	}{
		{"the list shows the resume", 200 * time.Millisecond, store.AnswerUnknown},
		{"the list was read before it", -200 * time.Millisecond, store.AnswerPartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				end := now.Add(-10 * time.Minute).Truncate(time.Second).Add(300 * time.Millisecond)
				at := func(d time.Duration) string { return end.Add(d).UTC().Format(time.RFC3339Nano) }
				agent, _, da, _ := e.noPRChain(end.Add(time.Minute))
				e.setCloseTurnEnd(da.ID, at(0), 7)
				agent.addSession("q-a", map[string]any{"alive": true, "state": "idle", "lastTurnStartAt": at(tc.start)})
				msg := func(role string, d time.Duration, text string) map[string]any {
					return map[string]any{"role": role, "ts": at(d), "parts": []map[string]any{{"kind": "text", "text": text}}}
				}
				agent.setAnswer("q-a", func() (int, any) {
					return http.StatusOK, map[string]any{"name": "q-a", "status": "idle", "firstLine": 0, "hasMore": false, "messages": []map[string]any{
						msg("user", -200*time.Millisecond, "the task"), msg("assistant", -100*time.Millisecond, "Partial: the run"),
						msg("user", 200*time.Millisecond, "go on"), msg("assistant", 600*time.Millisecond, "Done: the person's"),
					}}
				})
				e.settleNow(now)
				if got := e.delivery(da.ID); got.AnswerClass != tc.class {
					t.Fatalf("kept %q %q, want %q", got.AnswerHead, got.AnswerClass, tc.class)
				}
			})
		})
	}
}

// Through the slim route, a codex refusal after the run (no id) is told by its time: one stamped
// with its fraction is a later turn's and leaves the run's answer; one stamped to the second is an
// older Agent's read time and may be the run's own; one stamped before the end is the run's own.
func TestMemoAnswerPinCodexRefusalTime(t *testing.T) {
	for _, tc := range []struct {
		name  string
		at    time.Duration // from the turn end
		form  string
		class string
	}{
		{"a later refusal", 4 * time.Minute, time.RFC3339Nano, store.AnswerDone},
		{"an older Agent's read time", 4 * time.Minute, time.RFC3339, store.AnswerUnknown},
		{"the run's own refusal", -50 * time.Millisecond, time.RFC3339Nano, store.AnswerUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				end := now.Add(-10 * time.Minute).Truncate(time.Second).Add(300 * time.Millisecond)
				at := func(d time.Duration, form string) string { return end.Add(d).UTC().Format(form) }
				agent, _, da, _ := e.noPRChain(end.Add(time.Minute))
				agent.setSlim(true)
				e.setCloseTurnEnd(da.ID, at(0, time.RFC3339Nano), 7)
				agent.setAnswer("q-a", func() (int, any) {
					return http.StatusOK, map[string]any{"name": "q-a", "status": "stopped", "firstLine": 0, "hasMore": false, "messages": []map[string]any{
						{"role": "user", "ts": at(-time.Hour, time.RFC3339Nano), "parts": []map[string]any{{"kind": "text", "text": "the task"}}},
						{"role": "assistant", "ts": at(-time.Second, time.RFC3339Nano), "parts": []map[string]any{{"kind": "text", "text": "Done: the run"}}},
						{"role": "assistant", "ts": at(tc.at, tc.form), "parts": []map[string]any{{"kind": "error"}}},
					}}
				})
				e.settleNow(now)
				if routes := agent.routesSoFar(); len(routes) == 0 || routes[0] != "/answer-turns" {
					t.Fatalf("routes %v", routes)
				}
				if got := e.delivery(da.ID); got.AnswerClass != tc.class {
					t.Fatalf("kept %q %q, want %q", got.AnswerHead, got.AnswerClass, tc.class)
				}
			})
		})
	}
}

// A kind whose turn end the Agent polls is pinned to the read that saw the turn over
// (turnEndReadAt), never to its lastTurnEndAt, which may be the previous turn's idle; and a kind
// that tells its own end keeps using that.
func TestMemoAnswerPinPolledKinds(t *testing.T) {
	stamp := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339Nano) }
	end, seen := stamp(-2*time.Minute), stamp(-time.Minute)
	for _, tc := range []struct{ kind, seen, want string }{
		{"agy", seen, seen}, {"copilot", seen, seen}, {"cursor", seen, seen}, {"kiro", seen, seen},
		{"copilot", "", ""}, {"claude", "", end}, {"claude", seen, end},
	} {
		if got := memoRootTurnEnd(&agentsession.Session{Kind: tc.kind, LastTurnEndAt: end, TurnEndReadAt: tc.seen}); got != tc.want {
			t.Errorf("%s, read at %q: %q, want %q", tc.kind, tc.seen, got, tc.want)
		}
	}
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		agent, d := e.openReported(nil)
		agent.setRow(d.Session, map[string]any{"kind": "copilot", "state": "idle", "lastTurnEndAt": end, "turnEndReadAt": seen})
		e.settleNow(time.Now())
		e.settleNow(time.Now())
		got := e.delivery(d.ID)
		pin, ok := memoAnswerPin(got)
		if at, _ := time.Parse(time.RFC3339Nano, seen); got.State != store.DeliveryClosed || !ok || !pin.End.Equal(at) {
			t.Fatalf("state %s, pin %+v (%v) of %q, want %s", got.State, pin, ok, got.CloseTurnEndAt, seen)
		}
	})
}

// agy and cursor record no times. The list's turn start still tells a person's resume from the run,
// and a run longer than the pages read keeps its answer though no input is seen in them.
func TestMemoAnswerPinUntimedTurns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start time.Duration // the listed turn start, from the pin
		ts    string        // of the turns
		class string
	}{
		{"a long run", -time.Hour, "", store.AnswerDone},
		{"a person's later turn", 200 * time.Millisecond, "", store.AnswerUnknown},
		{"a timed turn past the pin is not taken", -time.Hour, "2126-01-01T00:00:00Z", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				end := now.Add(-10 * time.Minute).Truncate(time.Second).Add(300 * time.Millisecond)
				at := func(d time.Duration) string { return end.Add(d).UTC().Format(time.RFC3339Nano) }
				agent, _, da, _ := e.noPRChain(end.Add(time.Minute))
				agent.setSlim(true)
				e.setCloseTurnEnd(da.ID, at(0), 7)
				agent.addSession("q-a", map[string]any{"alive": true, "state": "idle", "kind": "agy", "lastTurnStartAt": at(tc.start)})
				first := 100000
				agent.setAnswer("q-a", func() (int, any) {
					msgs := []map[string]any{{"role": "assistant", "ts": tc.ts, "parts": []map[string]any{{"kind": "tool"}}}}
					if first == 100000 {
						msgs = append(msgs, map[string]any{"role": "assistant", "ts": tc.ts, "parts": []map[string]any{{"kind": "text", "text": "Done: the run"}}})
					}
					first -= 1000
					return http.StatusOK, map[string]any{"name": "q-a", "status": "idle", "firstLine": first, "hasMore": true, "stepIndexed": true, "messages": msgs}
				})
				e.settleNow(now)
				if got := e.delivery(da.ID); got.AnswerClass != tc.class {
					t.Fatalf("kept %q %q, want %q", got.AnswerHead, got.AnswerClass, tc.class)
				}
			})
		})
	}
}

// A person's turn that began and ended between the list read and the transcript read leaves no
// time in an agy or cursor transcript: the turn start, asked again before the answer is kept, is
// what tells it. A read that gets no answer to that keeps nothing.
func TestMemoAnswerPinUntimedAsksTheTurnStartAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		start    time.Duration // the turn start GET /status sends, from the pin; 0: none there or on the list
		down     bool
		sending  bool // a Terminal send is under way: its turn start is not written yet
		unpinned bool // the close saw no turn end
		head     string
		class    string
	}{
		{name: "no later turn", start: -time.Hour, head: "Done: the last answer", class: store.AnswerDone},
		{name: "a person's turn since the list", start: time.Second, class: store.AnswerUnknown},
		{name: "the status read fails", start: -time.Hour, down: true},
		{name: "no turn start anywhere", head: "Done: the last answer", class: store.AnswerDone},
		{name: "a send under way", start: -time.Hour, sending: true},
		{name: "a send under way, no turn start anywhere", sending: true},
		{name: "unpinned, no later turn", start: -time.Hour, unpinned: true, head: "Done: the last answer", class: store.AnswerDone},
		{name: "unpinned, a person's turn since the list", start: 2 * time.Minute, unpinned: true, class: store.AnswerUnknown},
		{name: "unpinned, a send under way", start: -time.Hour, unpinned: true, sending: true},
		// One failed read near the window's end must not lose the answer.
		{name: "unpinned, the status read fails", start: -time.Hour, unpinned: true, down: true, head: "Done: the last answer", class: store.AnswerDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				end := now.Add(-10 * time.Minute).Truncate(time.Second).Add(300 * time.Millisecond)
				at := func(d time.Duration) string { return end.Add(d).UTC().Format(time.RFC3339Nano) }
				agent, _, da, _ := e.noPRChain(end.Add(time.Minute))
				agent.setSlim(true)
				if !tc.unpinned {
					e.setCloseTurnEnd(da.ID, at(0), 7)
				}
				row, start := map[string]any{"alive": true, "state": "idle", "kind": "agy"}, ""
				if tc.start != 0 {
					row["lastTurnStartAt"], start = at(-time.Hour), at(tc.start)
				}
				agent.addSession("q-a", row)
				agent.setTurnStart(start, tc.down)
				agent.setSending(tc.sending)
				agent.setAnswer("q-a", func() (int, any) {
					text := func(role, text string) map[string]any {
						return map[string]any{"role": role, "parts": []map[string]any{{"kind": "text", "text": text}}}
					}
					return http.StatusOK, map[string]any{"name": "q-a", "status": "idle", "firstLine": 0, "hasMore": false, "stepIndexed": true,
						"messages": []map[string]any{text("user", "P"), text("assistant", "Done: the last answer")}}
				})
				e.settleNow(now)
				if got := e.delivery(da.ID); got.AnswerHead != tc.head || got.AnswerClass != tc.class {
					t.Fatalf("kept %q %q, want %q %q", got.AnswerHead, got.AnswerClass, tc.head, tc.class)
				}
				if !tc.sending {
					return
				}
				// The send ends and its turn start is written: the answer is told on a later read.
				agent.setSending(false)
				agent.setTurnStart(at(2*time.Minute), false)
				e.settleNow(now.Add(memoAnswerEvery + time.Second))
				if got := e.delivery(da.ID); got.AnswerClass != store.AnswerUnknown {
					t.Fatalf("after the send: kept %q %q, want unknown", got.AnswerHead, got.AnswerClass)
				}
			})
		})
	}
}

// The check added to an unpinned read of turns without times must not cost the answer the read
// already holds: a status read that hangs ends inside the window, and a failed read of the list, made
// for an Agent whose status carries no start, keeps the answer too.
func TestMemoAnswerPinUntimedCheckDoesNotLoseTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		left  time.Duration // of the window when the answer is read, 0: most of it
		setup func(a *fakeQueueAgent)
	}{
		{"the status read hangs at the window's end", 5 * time.Second, func(a *fakeQueueAgent) { a.statusHang = true }},
		{"the list read fails after a status with no start", 0, func(a *fakeQueueAgent) {
			a.onStatus = func() { a.sessionsDown = true }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialectRealTime(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				agent, _, da, _ := e.noPRChain(now.Add(-time.Minute))
				agent.setSlim(true)
				agent.addSession("q-a", map[string]any{"alive": true, "state": "idle", "kind": "agy"})
				agent.mu.Lock()
				tc.setup(agent)
				agent.mu.Unlock()
				agent.setAnswer("q-a", func() (int, any) {
					text := func(role, text string) map[string]any {
						return map[string]any{"role": role, "parts": []map[string]any{{"kind": "text", "text": text}}}
					}
					return http.StatusOK, map[string]any{"name": "q-a", "status": "idle", "firstLine": 0, "hasMore": false, "stepIndexed": true,
						"messages": []map[string]any{text("user", "P"), text("assistant", "Done: the last answer")}}
				})
				if tc.left != 0 {
					if _, err := e.st.DB().ExecContext(context.Background(), `UPDATE memo_delivery SET closed_at=? WHERE id=?`,
						store.DeliveryTS(time.Now().Add(tc.left-memoAnswerWindow)), da.ID); err != nil {
						t.Fatal(err)
					}
				}
				e.settleNow(time.Now())
				agent.mu.Lock()
				asked := agent.statusCalls
				agent.mu.Unlock()
				if got := e.delivery(da.ID); asked == 0 || got.AnswerClass != store.AnswerDone {
					t.Fatalf("status reads %d, kept %q %q, want done", asked, got.AnswerHead, got.AnswerClass)
				}
			})
		})
	}
}
