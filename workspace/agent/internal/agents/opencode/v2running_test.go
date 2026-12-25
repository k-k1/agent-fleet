package opencode

import (
	"net"
	"os"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// writerSince stands in for the process that could be writing the store; a zero time is none.
func writerSince(t *testing.T, at *int64) {
	t.Helper()
	prev := storeWriterStart
	storeWriterStart = func(session.Meta) (time.Time, bool) { return time.UnixMilli(*at), *at != 0 }
	t.Cleanup(func() { storeWriterStart = prev })
}

// The store does not say what runs. A subagent whose conversation is unfinished is marked as
// still growing only while the process that could be writing it was already there when its newest
// message was made: a killed server leaves it unfinished for good.
func TestV2StoreMarksAnUnfinishedSubagent(t *testing.T) {
	const (
		prompt = `{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931541420}}`
		step   = `{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"time":{"created":1791931541430},"content":[{"type":"text","text":"hi from the child"}]}`
		ended  = `{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi from the child"}]}`
		before = int64(1791931541000)
		after  = int64(1791931600000)
	)
	idle := func(outcome string) string {
		return `{"id":"msg_c3","type":"idle","outcome":"` + outcome + `","time":{"created":1791931541450}}`
	}
	for _, tc := range []struct {
		name   string
		child  []string
		writer int64
		open   bool
	}{
		{"a step being written", []string{prompt, step}, before, true},
		{"between two steps", []string{prompt, ended}, before, true},
		{"the prompt alone", []string{prompt}, before, true},
		{"succeeded", []string{prompt, ended, idle("succeeded")}, before, false},
		{"failed", []string{prompt, ended, idle("failed")}, before, false},
		{"interrupted", []string{prompt, step, idle("interrupted")}, before, false},
		{"left behind by a server that is gone", []string{prompt, step}, after, false},
		{"nothing is running", []string{prompt, step}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			_, m, parent, child := subagentConversation(t, tc.child)
			storeSubagentConversation(t, parent, child, tc.child)
			useTarget(t, deadDaemon(t))
			writer := tc.writer
			writerSince(t, &writer)
			got, _ := readTranscript(m)
			var sides, open int
			for i, tn := range got.Turns {
				if tn.Sidechain {
					sides++
				}
				if tn.Open {
					open++
					if !tn.Sidechain || (i+1 < len(got.Turns) && got.Turns[i+1].Sidechain) {
						t.Errorf("turn %d is open, want only the subagent's newest", i)
					}
				}
			}
			if sides == 0 {
				t.Fatalf("control: no subagent turn read: %+v", got.Turns)
			}
			if want := map[bool]int{true: 1}[tc.open]; open != want {
				t.Errorf("open turns = %d, want %d", open, want)
			}
			// The usage ledger's reading is not held back.
			for _, tn := range usageTurnsV2(v2TargetFor(m), m) {
				if tn.Open {
					t.Errorf("the ledger's reading has an open turn: %q", tn.AnchorID)
				}
			}
		})
	}
}

// The turns of an unchanged conversation are kept between reads, and the writer can go away
// without a row changing: the mark has to go with it.
func TestV2StoreMarkGoesWithTheWriter(t *testing.T) {
	childMsgs := []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931541420}}`,
		`{"id":"msg_c2","type":"assistant","time":{"created":1791931541430},"content":[{"type":"text","text":"hi"}]}`,
	}
	t.Setenv("HOME", t.TempDir())
	_, m, parent, child := subagentConversation(t, childMsgs)
	storeSubagentConversation(t, parent, child, childMsgs)
	useTarget(t, deadDaemon(t))
	writer := int64(1791931541000)
	writerSince(t, &writer)
	open := func() (n int) {
		got, _ := readTranscript(m)
		for _, tn := range got.Turns {
			if tn.Open {
				n++
			}
		}
		return n
	}
	for i, step := range []struct {
		writer int64
		want   int
	}{{1791931541000, 1}, {0, 0}, {1791931541000, 1}} {
		writer = step.writer
		if got := open(); got != step.want {
			t.Fatalf("read %d: open turns = %d, want %d", i, got, step.want)
		}
	}
}

// A daemon that is hung or cut off still holds its port, so it is found as the writer; a port
// nobody listens on has none.
func TestV2StoreWriterOfTheSharedServe(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv(serveAddrEnv, "http://"+l.Addr().String())
	m := session.Meta{Name: "v2writer", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	if pid, ok := storeWriterPID(m); !ok || pid != os.Getpid() {
		t.Fatalf("writer = (%d, %v), want this process", pid, ok)
	}
	if start, ok := storeWriterStart(m); !ok || start.After(time.Now()) {
		t.Fatalf("writer start = (%v, %v)", start, ok)
	}
	l.Close()
	if pid, ok := storeWriterPID(m); ok {
		t.Fatalf("writer = %d with nothing listening", pid)
	}
}
