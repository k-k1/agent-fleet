package muse

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
)

// What a real host does with the input it holds behind a running turn when the session halts
// (reclaimHostQueued). There is no credential here, so each turn ends `authRequired` at once and
// spends nothing; the second start only has to arrive while the first turn is still open.
//
// Measured on 1.4.28: closing stdin alone runs the queued turn during the exit, with no
// turn/started sent; an accepted turn/unqueue keeps it out of the session for good.
func TestLiveUnqueuedInputNeverRuns(t *testing.T) {
	liveGate(t)
	m := liveMeta(t)
	if err := EnsureClamps(); err != nil {
		t.Fatal(err)
	}
	serve := func() (cl *msp.Client, stop func()) {
		cmd := exec.Command(Bin(), serveArgs(false)...)
		cmd.Dir, cmd.Env = m.Dir, childEnv(os.Environ())
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cl = msp.NewClient(in, out, msp.Handler{})
		exited := make(chan struct{})
		go func() { <-cl.Closed(); cmd.Wait(); close(exited) }()
		stop = func() { stopChild(cmd, in, exited); <-exited }
		t.Cleanup(stop)
		if _, err := msp.Handshake(cl, clientVersion, nil); err != nil {
			t.Fatal(err)
		}
		return cl, stop
	}

	cl, stop := serve()
	sid := msp.NewCommandID()
	model, err := SafeDefaultModel(cl) // also waits out the catalogue fetch a turn/start needs
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.CallInto(msp.MethodSessionStart, msp.SessionStartParams{
		CommandID: msp.NewCommandID(), SessionID: &sid, WorkspaceRoot: &m.Dir, ModelID: &model,
	}, callTimeout, nil); err != nil {
		t.Fatal(err)
	}
	start := func(text string) msp.TurnStartResult {
		var res msp.TurnStartResult
		if err := cl.CallInto(msp.MethodTurnStart, msp.TurnStartParams{
			CommandID: msp.NewCommandID(), SessionID: sid,
			Input: []msp.TurnInputPart{{Type: msp.TurnInputPartTypeText, Text: &text}},
		}, callTimeout, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	first, second := start("first"), start("second")
	if second.Disposition != msp.TurnStartDispositionQueued {
		t.Skipf("the first turn ended before the second start: disposition %s", second.Disposition)
	}
	if second.TurnID != second.CommandID {
		t.Errorf("queued turn id %s is not its command id %s", second.TurnID, second.CommandID)
	}
	if err := cl.CallInto(msp.MethodTurnUnqueue, msp.TurnUnqueueParams{
		CommandID: msp.NewCommandID(), SessionID: sid, TurnID: second.CommandID,
	}, reclaimTimeout, nil); err != nil {
		t.Skipf("the host launched the turn before the reclaim: %v", err)
	}
	stop()

	cl, _ = serve()
	var res msp.SessionResumeResult
	if err := cl.CallInto(msp.MethodSessionResume, msp.SessionResumeParams{CommandID: msp.NewCommandID(), SessionID: sid}, callTimeout, &res); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // a restored turn would launch by now
	exclude := false
	var read msp.SessionReadResult
	if err := cl.CallInto(msp.MethodSessionRead, msp.SessionReadParams{SessionID: sid, ExcludeItems: &exclude}, callTimeout, &read); err != nil {
		t.Fatal(err)
	}
	items, _ := historyItems(read.History)
	ran := func(turn string) bool {
		return slices.ContainsFunc(items, func(it msp.Item) bool { return str(it.TurnID) == turn })
	}
	if !ran(first.TurnID) {
		b, _ := json.Marshal(items)
		t.Fatalf("the first turn is missing, so this history proves nothing: %s", b)
	}
	if ran(second.TurnID) {
		t.Fatal("the host ran a turn it had taken out of its queue")
	}
}
