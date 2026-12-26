package memosrv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func (e *deliveryEnv) setCloseTurnStart(id, at string, gen, heldGen int64) {
	e.t.Helper()
	if _, err := e.st.DB().ExecContext(context.Background(), `UPDATE memo_delivery SET close_turn_start_at=?, close_start_gen=?, held_gen=? WHERE id=?`,
		at, gen, heldGen, id); err != nil {
		e.t.Fatal(err)
	}
}

// An Agent whose answer-turns carries the latest turn is asked nothing more: the check comes with
// the transcript it is about, up to the end of the window. The turn is compared with the one the
// close's read saw, so one that began before the close was written is told too.
func TestMemoAnswerCarriedTurn(t *testing.T) {
	const run = -time.Hour // the run's own turn start, from the close
	for _, tc := range []struct {
		name    string
		start   time.Duration // the turn start the reply carries, from the close; 0: none
		sending bool
		seen    bool // the close's read saw the run's turn start
		oldGen  bool // … but a later read was kept by a Control Plane that does not know it
		pinned  bool // the close's read saw the turn end, a second before the close
		untimed bool // the turns carry no time
		left    time.Duration
		class   string
	}{
		{name: "the run's own turn", start: run, seen: true, class: store.AnswerDone},
		{name: "a turn between the close's read and its write", start: -2 * time.Second, seen: true, class: store.AnswerUnknown},
		{name: "a turn after the close", start: time.Second, seen: true, class: store.AnswerUnknown},
		{name: "a send under way", start: run, seen: true, sending: true},
		{name: "a send under way at the window's end", start: run, seen: true, sending: true, left: time.Second},
		{name: "the run's own turn at the window's end", start: run, seen: true, left: time.Second, class: store.AnswerDone},
		{name: "no turn start anywhere", class: store.AnswerDone},
		{name: "no start seen at the close, an earlier turn", start: -2 * time.Second, class: store.AnswerDone},
		{name: "no start seen at the close, a later turn", start: time.Second, class: store.AnswerUnknown},
		{name: "a stale start, an earlier turn", start: -2 * time.Second, seen: true, oldGen: true, class: store.AnswerDone},
		{name: "untimed, a turn between the close's read and its write", start: -2 * time.Second, seen: true, untimed: true, class: store.AnswerUnknown},
		{name: "untimed, the run's own turn", start: run, seen: true, untimed: true, class: store.AnswerDone},
		{name: "pinned, untimed, the run's own turn", start: run, seen: true, pinned: true, untimed: true, class: store.AnswerDone},
		{name: "pinned, untimed, a turn typed just before the read", start: -1500 * time.Millisecond, seen: true, pinned: true, untimed: true, class: store.AnswerUnknown},
		{name: "pinned, untimed, a send under way", start: run, seen: true, pinned: true, untimed: true, sending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				closed := now.Add(-10 * time.Minute)
				if tc.left != 0 {
					closed = now.Add(tc.left - memoAnswerWindow)
				}
				at := func(d time.Duration) string { return closed.Add(d).UTC().Format(time.RFC3339Nano) }
				agent, _, da, _ := e.noPRChain(closed)
				agent.setSlim(true)
				if tc.pinned {
					e.setCloseTurnEnd(da.ID, at(-time.Second), 7)
				}
				if tc.seen {
					held := int64(7)
					if tc.oldGen {
						held = 8
					}
					e.setCloseTurnStart(da.ID, at(run), 7, held)
				}
				row := map[string]any{"alive": true, "state": "idle", "kind": "cursor"}
				if tc.start != 0 {
					row["lastTurnStartAt"] = at(run) // the list was read before any later turn
				}
				agent.addSession("q-a", row)
				agent.setTurnStart("", true) // a second request would fail
				agent.setAnswer("q-a", func() (int, any) {
					text := func(role, text string) map[string]any {
						m := map[string]any{"role": role, "parts": []map[string]any{{"kind": "text", "text": text}}}
						if !tc.untimed {
							m["ts"] = at(run)
						}
						return m
					}
					turn := map[string]any{}
					if tc.start != 0 {
						turn["startAt"] = at(tc.start)
					}
					if tc.sending {
						turn["sending"] = true
					}
					return http.StatusOK, map[string]any{"name": "q-a", "status": "idle", "firstLine": 0, "hasMore": false, "turn": turn,
						"messages": []map[string]any{text("user", "P"), text("assistant", "Done: the last answer")}}
				})
				e.settleNow(now)
				if got := e.delivery(da.ID); got.AnswerClass != tc.class {
					t.Fatalf("kept %q %q, want %q", got.AnswerHead, got.AnswerClass, tc.class)
				}
				agent.mu.Lock()
				defer agent.mu.Unlock()
				if len(agent.answerCalls) == 0 || agent.statusCalls != 0 {
					t.Fatalf("%d transcript and %d status reads, want the first alone", len(agent.answerCalls), agent.statusCalls)
				}
			})
		})
	}
}

// A clean close keeps the turn start its read saw. The list read is compared with it as well, so a
// turn that began before the close was written is told before any transcript is read.
func TestMemoCloseKeepsTheTurnStart(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		agent, d := e.openReported(nil)
		start := time.Now().Add(-time.Minute).UTC()
		agent.setSlim(true)
		agent.setRow(d.Session, map[string]any{"kind": "kiro", "state": "idle", "lastTurnStartAt": start.Format(time.RFC3339Nano)})
		e.settleNow(time.Now())
		e.settleNow(time.Now())
		got := e.delivery(d.ID)
		if got.State != store.DeliveryClosed || got.CloseTurnStartAt != start.Format(time.RFC3339Nano) || got.CloseStartGen != got.HeldGen || got.HeldGen == 0 {
			t.Fatalf("state %s, start %q of read %d, kept read %d", got.State, got.CloseTurnStartAt, got.CloseStartGen, got.HeldGen)
		}
		if later, known := memoTurnSinceClose(got, start.Add(time.Millisecond).Format(time.RFC3339Nano)); !later || !known {
			t.Fatalf("a turn right after the read: later %v known %v", later, known)
		}
		err := e.st.MemoTx(context.Background(), got.MembershipID, func(tx store.MemoTxOps) error { return tx.ForgetDeliveryCloseTurn(d.ID) })
		if err != nil {
			t.Fatal(err)
		}
		if got = e.delivery(d.ID); got.CloseTurnStartAt != "" || got.CloseStartGen != 0 {
			t.Fatalf("a close made on no read still names %q of read %d", got.CloseTurnStartAt, got.CloseStartGen)
		}
	})
}

// The list alone tells a turn that began between the close's read and its write, for an Agent whose
// replies carry no turn as well.
func TestMemoAnswerListedTurnBeforeTheCloseWrite(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		now := time.Now()
		closed := now.Add(-10 * time.Minute)
		at := func(d time.Duration) string { return closed.Add(d).UTC().Format(time.RFC3339Nano) }
		agent, _, da, _ := e.noPRChain(closed)
		e.setCloseTurnStart(da.ID, at(-time.Hour), 7, 7)
		agent.addSession("q-a", map[string]any{"alive": true, "state": "idle", "kind": "kiro", "lastTurnStartAt": at(-2 * time.Second)})
		agent.setAnswer("q-a", transcriptReply("idle", true, "Done: the person's other task"))
		e.settleNow(now)
		if got := e.delivery(da.ID); got.AnswerClass != store.AnswerUnknown || len(agent.answerCallsSoFar()) != 0 {
			t.Fatalf("kept %q %q after %d transcript reads", got.AnswerHead, got.AnswerClass, len(agent.answerCallsSoFar()))
		}
	})
}

// A read made again after the boundary format changed takes the turn its own tail carries, not the
// one of the tail it dropped, and reads the list only when that one names no start.
func TestMemoAnswerCarriedTurnReadAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start time.Duration // the start the second tail carries, from the close; 0: none
		class string
		lists int // list reads past the tick's own
	}{
		{"the run's own turn", -time.Hour, store.AnswerDone, 0},
		{"a turn since the first tail", 2 * time.Second, store.AnswerUnknown, 0},
		{"no start carried", 0, store.AnswerDone, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				closed := now.Add(-10 * time.Minute)
				at := func(d time.Duration) string { return closed.Add(d).UTC().Format(time.RFC3339Nano) }
				agent, _, da, _ := e.noPRChain(closed)
				agent.setSlim(true)
				e.setCloseTurnStart(da.ID, at(-time.Hour), 7, 7)
				agent.addSession("q-a", map[string]any{"alive": true, "state": "idle", "kind": "agy", "lastTurnStartAt": at(-time.Hour)})
				agent.setTurnStart("", true)
				var listed int
				agent.setAnswer("q-a", func() (int, any) {
					n := len(agent.answerCalls)
					if n == 1 {
						listed = agent.sessionsCalls
					}
					text := func(role, text string) []map[string]any {
						return []map[string]any{{"role": role, "parts": []map[string]any{{"kind": "text", "text": text}}}}
					}
					turn := map[string]any{"startAt": at(-time.Hour)}
					if n > 2 {
						turn = map[string]any{}
						if tc.start != 0 {
							turn["startAt"] = at(tc.start)
						}
					}
					reply := map[string]any{"name": "q-a", "status": "idle", "stepIndexed": n > 1, "firstLine": 300, "hasMore": true,
						"turn": turn, "messages": text("user", "P")}
					if n%2 == 0 {
						reply["firstLine"], reply["hasMore"], reply["messages"] = 0, false, text("assistant", "Done: before P")
					}
					return http.StatusOK, reply
				})
				e.settleNow(now)
				got := e.delivery(da.ID)
				agent.mu.Lock()
				defer agent.mu.Unlock()
				if got.AnswerClass != tc.class || len(agent.answerCalls) != 4 || agent.statusCalls != 0 || agent.sessionsCalls-listed != tc.lists {
					t.Fatalf("kept %q %q after %d transcript, %d status and %d list reads", got.AnswerHead, got.AnswerClass,
						len(agent.answerCalls), agent.statusCalls, agent.sessionsCalls-listed)
				}
			})
		})
	}
}
