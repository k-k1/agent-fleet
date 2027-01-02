package acp

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// TurnWatch runs between Commit and the write of session/prompt.
func TestSendMark(t *testing.T) {
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		h, f := newTestHandle(t)
		var mu sync.Mutex
		var atWrite func()
		h.hooks.TurnWatch = func(string) func() string {
			mu.Lock()
			fn := atWrite
			atWrite = nil
			mu.Unlock()
			if fn != nil {
				fn()
			}
			return func() string { return "" }
		}
		done := make(chan struct{})
		t.Cleanup(func() { close(done) })
		go func() {
			for {
				select {
				case id := <-f.gotPrompt:
					f.reply(id, map[string]any{"stopReason": "end_turn"})
				case <-f.gotCancel:
				case <-done:
					return
				}
			}
		}()
		return sendmarktest.Runtime{
			Handle:  h,
			Name:    h.name,
			AtWrite: func(fn func()) { mu.Lock(); atWrite = fn; mu.Unlock() },
			Sent:    f.promptTexts,
			Idle: func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return !h.pumping && !h.running
			},
			Queued: func() (int, int) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.q.Len(), len(h.q.Discards())
			},
			Detach: func() { h.Detach() },
			Abort:  h.Abort,
			Discard: func() {
				if _, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true}); err != nil {
					t.Error(err)
				}
			},
			State: func() agents.TurnState {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.state
			},
			Down: func() { h.Down()() },
		}
	})
}

// The row of an input that can go back is added at the write, so one not written leaves none and
// one written leaves one.
func TestAnUnwrittenInputLeavesNoTranscriptRow(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	for _, lapses := range []bool{true, false} {
		var lapsed atomic.Bool
		agents.DraftHolds = func(string, string) bool { return !lapsed.Load() }
		h, f := newTestHandle(t)
		var once sync.Once
		h.hooks.TurnWatch = func(string) func() string {
			once.Do(func() { lapsed.Store(lapses); sendgen.Basis()() })
			return func() string { return "" }
		}
		if err := h.Send(agents.TurnInput{Prompt: "drafted", Origin: agents.Origin{Kind: agents.OriginMember},
			Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
			t.Fatal(err)
		}
		if !lapses {
			f.reply(expectPrompt(t, f, "drafted"), map[string]any{"stopReason": "end_turn"})
		}
		waitPumpIdle(t, h)
		rows := 0
		for _, turn := range h.buf.Snapshot() {
			if turn.Role == "user" {
				rows++
			}
		}
		if lapses && rows != 0 || !lapses && rows != 1 {
			t.Fatalf("lapses %v: %d user rows", lapses, rows)
		}
	}
}

// brokenPipe takes nothing.
type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (brokenPipe) Close() error              { return nil }

// What changes while the row waits for the transcript is still seen, and a write that takes no byte
// leaves no row behind.
func TestTheTranscriptRowOfAnInputThatCanGoBack(t *testing.T) {
	for _, what := range []string{"lapses while the transcript is held", "nothing written"} {
		t.Run(what, func(t *testing.T) {
			was := agents.DraftHolds
			t.Cleanup(func() { agents.DraftHolds = was })
			var lapsed atomic.Bool
			agents.DraftHolds = func(string, string) bool { return !lapsed.Load() }
			h, f := newTestHandle(t)
			atWriter := make(chan struct{})
			var once sync.Once
			h.hooks.TurnWatch = func(string) func() string {
				once.Do(func() {
					if what == "nothing written" {
						h.cl.stdin = brokenPipe{}
					} else {
						h.buf.mu.Lock()
					}
					close(atWriter)
				})
				return func() string { return "" }
			}
			if err := h.Send(agents.TurnInput{Prompt: "drafted", Origin: agents.Origin{Kind: agents.OriginMember},
				Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
				t.Fatal(err)
			}
			<-atWriter
			if what != "nothing written" {
				time.Sleep(30 * time.Millisecond) // into the transcript's lock
				lapsed.Store(true)
				sendgen.Basis()()
				h.buf.mu.Unlock()
			}
			waitPumpIdle(t, h)
			if got := f.promptTexts(); len(got) != 0 {
				t.Fatalf("sent %q", got)
			}
			if rows := h.buf.Snapshot(); len(rows) != 0 {
				t.Fatalf("rows = %+v", rows)
			}
		})
	}
}

// A retracted row's Idx is not handed out again, and a replayed transcript keeps its rows.
func TestRetractingARow(t *testing.T) {
	always := func() bool { return true }
	b := &TranscriptBuf{}
	row, _ := b.addUserTurnIf("drafted", always)
	b.retract(row)
	next, _ := b.addUserTurnIf("drafted", always)
	if next.idx <= row.idx {
		t.Fatalf("Idx %d after %d", next.idx, row.idx)
	}
	b.Reset()
	b.AddUserTurn("replayed 1")
	b.AddUserTurn("replayed 2")
	b.retract(next)
	if rows := b.Snapshot(); len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
}
