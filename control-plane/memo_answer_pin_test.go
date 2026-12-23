package main

import (
	"net/http"
	"testing"
	"time"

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
