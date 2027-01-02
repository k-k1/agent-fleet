package agents

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

func draftInput(id string) TurnInput {
	return TurnInput{Prompt: "drafted", ClientMessageID: id, Origin: Origin{Kind: OriginMember}, Draft: &DraftRef{Message: "m", Key: "k"}}
}

func TestSendMarkCoversWhatTheInputIsJudgedFrom(t *testing.T) {
	member := TurnInput{Origin: Origin{Kind: OriginMember}}
	operator := TurnInput{Origin: Origin{Kind: OriginOperator}}
	for name, change := range map[string]func() func(){
		"pause":    ChangeHold,
		"store":    sendgen.Basis,
		"results":  sendgen.Write,
		"decision": sendgen.Decide,
	} {
		t.Run(name, func(t *testing.T) {
			was := []SendMark{MarkSend(member), MarkSend(operator), MarkSend(draftInput("d"))}
			done := change()
			during := []SendMark{MarkSend(member), MarkSend(operator), MarkSend(draftInput("d"))}
			check := func(when string, marks []SendMark) {
				t.Helper()
				want := []bool{true, name != "pause", false}
				for i, m := range marks {
					if m.Stands() != want[i] {
						t.Errorf("%s: mark %d stands %v", when, i, m.Stands())
					}
				}
			}
			check("under way, taken before", was)
			check("under way, taken during", during)
			done()
			check("stored, taken before", was)
		})
	}
}

func TestWhenSettledEndsWithTheChange(t *testing.T) {
	called := func(m SendMark) chan struct{} {
		c := make(chan struct{})
		m.WhenSettled(func() { close(c) })
		return c
	}
	wait := func(c chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal("never woken")
		}
	}
	// Nothing under way: at once.
	wait(called(MarkSend(draftInput("d"))))
	for name, change := range map[string]func() func(){"pause": ChangeHold, "store": sendgen.Basis} {
		t.Run(name, func(t *testing.T) {
			done := change()
			c := called(MarkSend(draftInput("d")))
			select {
			case <-c:
				t.Fatal("woken while the change is under way")
			case <-time.After(20 * time.Millisecond):
			}
			done()
			wait(c)
		})
		t.Run(name+" ending beside the registration", func(t *testing.T) {
			for range 500 {
				done := change()
				m := MarkSend(draftInput("d"))
				go done()
				wait(called(m))
			}
		})
		t.Run(name+" whose writer panics", func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			go func() {
				defer func() { _ = recover() }()
				defer change()()
				close(started)
				<-release
				panic("the write failed")
			}()
			<-started
			c := called(MarkSend(draftInput("d")))
			close(release)
			wait(c)
		})
	}
}

func TestPutBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var lost []string
	was := OnInputNotTaken
	t.Cleanup(func() { OnInputNotTaken = was })
	OnInputNotTaken = func(_, id string, never bool) {
		if never {
			lost = append(lost, id)
		}
	}
	for _, c := range []struct {
		name              string
		stopped, detached bool
		back              bool
		discards          int
	}{
		{name: "back", back: true},
		{name: "stopped", stopped: true, discards: 1},
		{name: "detached", detached: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			lost = nil
			q := NewTurnQueue("s-"+c.name, nil, LedgerAtAccept)
			q.Accept(TurnInput{Prompt: "p", ClientMessageID: "a", Origin: Origin{Kind: OriginMember}})
			head := q.Take()
			if !q.Commit(head) {
				t.Fatal("not committed")
			}
			if got := q.PutBack(head, c.stopped, c.detached); got != c.back {
				t.Fatalf("back = %v", got)
			}
			if q.Head() != nil || (q.Len() == 1) != c.back || len(q.Discards()) != c.discards || (len(lost) == 1) == c.back {
				t.Fatalf("head %v, len %d, discards %d, reported %v", q.Head(), q.Len(), len(q.Discards()), lost)
			}
		})
	}
}
