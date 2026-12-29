package bridge

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// blockSent makes every write of a sent marker fail.
func blockSent(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(paths.AgentStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentDir(), nil, 0o600); err != nil { // a file where the dir goes
		t.Fatal(err)
	}
}

func kindsOf(msgs []Message) (kinds []string) {
	for _, m := range msgs {
		kinds = append(kinds, m.Kind)
	}
	return kinds
}

// The marker that an event was told can fail to be written, and then the event is queued again on
// every poll.
func TestDrainSendsOneCopyOfAnEvent(t *testing.T) {
	for name, noMarker := range map[string]bool{"": false, "the sender's own marker fails too": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			if noMarker {
				blockSent(t)
			}
			p := &flakyProvider{failLeft: 1}
			for range 4 { // the first pass fails, and its copy must not go out beside the retry
				Enqueue(Message{ID: "e1", Kind: "question"})
				Enqueue(Message{ID: "e1", Kind: "question"})
				drainWith([]Provider{p})
			}
			if len(p.got) != 1 {
				t.Errorf("sent %d copies, want 1", len(p.got))
			}
			Enqueue(Message{ID: "e2", Kind: "question"})
			Enqueue(Message{Kind: "exit"}) // no ID: never a copy
			Enqueue(Message{Kind: "exit"})
			drainWith([]Provider{p})
			if got := kindsOf(p.got); !slices.Equal(got, []string{"question", "question", "exit", "exit"}) {
				t.Errorf("sent %v", got)
			}
			if n := len(queueFiles(queueDir())); n != 0 {
				t.Errorf("queue = %d", n)
			}
		})
	}
}

// A message given up after its last attempt must not start over as its next copy.
func TestDrainDropsTheCopyOfAMessageItGaveUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := &flakyProvider{failLeft: maxAttempts}
	Enqueue(Message{ID: "e1", Kind: "question"})
	for range maxAttempts {
		drainWith([]Provider{p})
	}
	Enqueue(Message{ID: "e1", Kind: "question"})
	drainWith([]Provider{p})
	if len(p.got) != 0 {
		t.Errorf("sent %+v", p.got)
	}
}

// The end of a turn is told as its question while nobody knows that the question was told before.
// The sender does, and every connection still gets the part it has not heard.
func TestDrainTurnEndWhoseQuestionWentOutBefore(t *testing.T) {
	question := Message{ID: "q", Kind: "question"}
	end := Message{ID: "end", QuestionID: "q", Kind: "question", Body: "text", OnQuestion: true}
	for _, c := range []struct {
		name, events string
		full, drain  bool // drain: the question is sent before the end is queued
		msgs         []Message
		want         string
	}{
		{"all on", "question,answer-ready", false, true, []Message{question, end}, "question"},
		{"full text", "question,answer-ready", true, true, []Message{question, end}, "question,answer-ready"},
		{"questions off", "answer-ready", false, true, []Message{question, end}, "answer-ready"},
		{"questions off, one pass", "answer-ready", false, false, []Message{question, end}, "answer-ready"},
		{"the end first", "question,answer-ready", true, true, []Message{end, question, end}, "question"},
		{"the end first, one pass", "question,answer-ready", true, false, []Message{end, question, end}, "question"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			p := &fullTextProvider{flakyProvider{events: strings.Split(c.events, ",")}, c.full}
			for _, m := range c.msgs {
				Enqueue(m)
				if c.drain {
					drainWith([]Provider{p})
				}
			}
			drainWith([]Provider{p})
			if got := strings.Join(kindsOf(p.got), ","); got != c.want {
				t.Errorf("sent %q, want %q", got, c.want)
			}
		})
	}
}

// EnqueueToOnce's caller retries after an error, and an error can follow the entry that was queued.
func TestScheduleResultWithoutItsMarkerIsSentOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	blockSent(t)
	for range 2 {
		if err := EnqueueToOnce("k1", "flaky", Message{Kind: KindScheduleResult}); err == nil {
			t.Fatal("EnqueueToOnce = nil without its marker")
		}
	}
	if n := len(queueFiles(queueDir())); n != 2 {
		t.Fatalf("queue = %d, want both copies", n)
	}
	p := &flakyProvider{}
	drainWith([]Provider{p})
	if len(p.got) != 1 {
		t.Errorf("sent %d copies, want 1", len(p.got))
	}
}

// A copy would start again at the first part. The entry that is half out goes on instead.
func TestDrainDropsTheCopyOfAMessageThatIsHalfOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := &resumableFake{total: 3, failAt: 1}
	for range 2 {
		Enqueue(Message{ID: "e1", Kind: "question"})
	}
	for range 2 {
		drainWith([]Provider{p})
	}
	if p.posts != 3 {
		t.Errorf("%d parts posted, want 3", p.posts)
	}
}

// A turn's end that follows its question must not finish it for a connection that is still to get it.
func TestDrainTurnEndLeavesAPendingQuestionAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Enqueue(Message{ID: "q", Kind: "question"})
	Enqueue(Message{ID: "end", QuestionID: "q", Kind: "question", Body: "text", OnQuestion: true})
	up := &partProvider{resumableFake: resumableFake{total: 1, failAt: -1}}
	down := &namedProvider{flakyProvider{failLeft: 1, events: []string{"question"}}, "slack"}
	for range 3 {
		drainWith([]Provider{up, down})
	}
	if got := kindsOf(down.got); !slices.Equal(got, []string{"question"}) {
		t.Errorf("the connection that failed once got %v, want the question", got)
	}
	if up.posts != 1 {
		t.Errorf("the other connection got %d messages, want the question once", up.posts)
	}
	if n := len(queueFiles(queueDir())); n != 0 {
		t.Errorf("queue = %d", n)
	}
}
